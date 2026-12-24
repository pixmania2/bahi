// Package testdb is the database test harness. It starts one real
// PostgreSQL 16 container per test package (Testcontainers, never a mock),
// runs deploy/bootstrap.sql and every migration, and hands out connection
// pools that log in as the real Bahi roles, so privilege and row-level
// security rules are part of what each test exercises.
//
// Use it from a package's TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }
//
//	func TestSomething(t *testing.T) {
//		pool := testdb.Pool(t, testdb.App)
//		...
//	}
//
// When the tests are done, Start checks every event in the outbox against the
// contract's schemas, so each event a test makes Bahi write is checked. A test
// that writes an outbox row by hand must write a valid event too. Databases
// from NewDatabase are not checked.
//
// Tests share one database. They stay independent by each creating its own
// tenant (NewTenant), not by getting a fresh database.
//
// With `go test -short` no container starts and every test that asks for a
// pool is skipped, so unit tests still run on a machine without Docker.
package testdb

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/pixmania2/bahi/deploy"
	"github.com/pixmania2/bahi/internal/dbmigrate"
)

// Image is the PostgreSQL image every test package runs against. Keep the
// major version in step with the platform docker-compose.yml.
const Image = "postgres:16"

// Role is a Bahi database role (design §11).
type Role string

// The five roles that deploy/bootstrap.sql creates.
const (
	Owner  Role = "bahi_owner"  // runs migrations, owns every object
	App    Role = "bahi_app"    // what `bahi serve` connects as; subject to RLS
	Relay  Role = "bahi_relay"  // outbox relay
	Maint  Role = "bahi_maint"  // idempotency-key purge; BYPASSRLS
	Verify Role = "bahi_verify" // `bahi verify`, read-only; BYPASSRLS
)

// Superuser is the container's own superuser. No Bahi process connects as it.
// It is for tests that damage data on purpose, which every Bahi role is
// prevented from doing. It is not in Roles.
const Superuser Role = superuser

// Roles lists every role, in the order above.
var Roles = []Role{Owner, App, Relay, Maint, Verify}

// MaxConnections is the container's max_connections.
const MaxConnections = 400

const (
	dbName        = "bahi"
	superuser     = "postgres"
	bootstrapPath = "/tmp/bahi-bootstrap.sql"
	startTimeout  = 2 * time.Minute
)

// Package state. Start sets it before m.Run and nothing writes it while tests
// run, except the pool cache, which mu guards.
var (
	container *postgres.PostgresContainer
	roleURLs  map[Role]string

	mu    sync.Mutex
	pools = map[Role]*pgxpool.Pool{}
)

// Start starts the container, bootstraps and migrates the database, runs the
// package's tests and then removes the container. It returns the exit code
// for os.Exit. If setup fails it prints why and returns 1 without running any
// test. It also returns 1 if the tests passed but left an event in the outbox
// that does not fit the contract.
func Start(m *testing.M) int {
	// testing.Short reads the -short flag, which is only parsed inside m.Run
	// unless we parse it ourselves first.
	flag.Parse()
	if testing.Short() {
		return m.Run()
	}

	if err := setUp(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "testdb: %v\n", err)
		tearDown()
		return 1
	}
	code := m.Run()
	if err := checkEvents(context.Background(), roleURLs[Verify]); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "testdb: %v\n", err)
		code = max(code, 1)
	}
	tearDown()
	return code
}

// setUp starts PostgreSQL and brings the schema up to date.
func setUp() error {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()

	// The module waits until PostgreSQL accepts connections. Testcontainers
	// also starts its "Ryuk" reaper, which removes the container if this
	// process dies before tearDown runs, so no container is left behind.
	var err error
	container, err = postgres.Run(ctx, Image,
		postgres.WithDatabase(dbName),
		postgres.WithUsername(superuser),
		postgres.WithPassword(superuser),
		postgres.BasicWaitStrategies(),
		// The default of 100 connections is too few for the nightly
		// concurrency run: 256 workers, one connection each (spec W5-01, R2).
		testcontainers.WithCmdArgs("-c", "max_connections="+strconv.Itoa(MaxConnections)),
	)
	if err != nil {
		return fmt.Errorf("start %s: %w", Image, err)
	}

	superURL, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return fmt.Errorf("connection string: %w", err)
	}
	roleURLs = make(map[Role]string, len(Roles))
	for _, r := range Roles {
		u, err := url.Parse(superURL)
		if err != nil {
			return fmt.Errorf("parse connection string: %w", err)
		}
		u.User = url.UserPassword(string(r), password(r))
		roleURLs[r] = u.String()
	}
	roleURLs[Superuser] = superURL

	if err := runBootstrap(ctx, dbName); err != nil {
		return err
	}
	if _, err := dbmigrate.Up(ctx, roleURLs[Owner]); err != nil {
		return err
	}
	return nil
}

// runBootstrap copies deploy/bootstrap.sql into the container and runs it
// in database db with the container's own psql as the superuser, exactly as
// an operator would. Running it again must succeed (it is idempotent).
func runBootstrap(ctx context.Context, db string) error {
	if err := container.CopyToContainer(ctx, deploy.Bootstrap, bootstrapPath, 0o644); err != nil {
		return fmt.Errorf("copy bootstrap.sql: %w", err)
	}
	cmd := []string{
		"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1",
		"-U", superuser, "-d", db,
		"-v", "owner_password=" + password(Owner),
		"-v", "app_password=" + password(App),
		"-v", "relay_password=" + password(Relay),
		"-v", "maint_password=" + password(Maint),
		"-v", "verify_password=" + password(Verify),
		"-f", bootstrapPath,
	}
	// Multiplexed merges stdout and stderr into one readable stream.
	code, out, err := container.Exec(ctx, cmd, tcexec.Multiplexed())
	if err != nil {
		return fmt.Errorf("run bootstrap.sql: %w", err)
	}
	if code != 0 {
		msg, _ := io.ReadAll(out)
		return fmt.Errorf("bootstrap.sql exited %d: %s", code, msg)
	}
	return nil
}

// password is the synthetic test password for a role. The container is
// private to one test run, so fixed values are fine.
func password(r Role) string { return "test-" + string(r) }

// tearDown closes the pools and removes the container.
func tearDown() {
	mu.Lock()
	for r, p := range pools {
		p.Close()
		delete(pools, r)
	}
	mu.Unlock()

	if container != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := testcontainers.TerminateContainer(container, testcontainers.StopContext(ctx)); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "testdb: terminate container: %v\n", err)
		}
		container = nil
	}
}

// Pool returns a connection pool that logs in as role. Pools are created on
// first use and shared by every test in the package; do not close them.
//
// In -short mode Pool skips the calling test.
func Pool(tb testing.TB, role Role) *pgxpool.Pool {
	tb.Helper()
	if testing.Short() {
		tb.Skip("testdb: database tests are skipped in -short mode")
	}
	if roleURLs == nil {
		tb.Fatal("testdb: Start was not called; add `func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }`")
	}
	dsn, ok := roleURLs[role]
	if !ok {
		tb.Fatalf("testdb: unknown role %q", role)
	}

	mu.Lock()
	defer mu.Unlock()
	if p, ok := pools[role]; ok {
		return p
	}
	p, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		tb.Fatalf("testdb: pool for %s: %v", role, err)
	}
	pools[role] = p
	return p
}

// PoolConfig returns a fresh pool configuration that logs in as role, for a
// test that needs its own pool settings (for example MaxConns = 1 to get the
// same physical connection every time). The caller creates the pool with
// pgxpool.NewWithConfig and must close it.
//
// In -short mode PoolConfig skips the calling test.
func PoolConfig(tb testing.TB, role Role) *pgxpool.Config {
	tb.Helper()
	if testing.Short() {
		tb.Skip("testdb: database tests are skipped in -short mode")
	}
	if roleURLs == nil {
		tb.Fatal("testdb: Start was not called; add `func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }`")
	}
	dsn, ok := roleURLs[role]
	if !ok {
		tb.Fatalf("testdb: unknown role %q", role)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		tb.Fatalf("testdb: parse config for %s: %v", role, err)
	}
	return cfg
}

// URL returns a connection string that logs in as role, for code under test
// that opens its own connection (for example `bahi admin`).
//
// In -short mode URL skips the calling test.
func URL(tb testing.TB, role Role) string {
	tb.Helper()
	if testing.Short() {
		tb.Skip("testdb: database tests are skipped in -short mode")
	}
	if roleURLs == nil {
		tb.Fatal("testdb: Start was not called; add `func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }`")
	}
	dsn, ok := roleURLs[role]
	if !ok {
		tb.Fatalf("testdb: unknown role %q", role)
	}
	return dsn
}

// NewDatabase creates another database in the same container, runs
// deploy/bootstrap.sql and every migration in it, and returns the connection
// string of each role for it. It is for a test that changes the schema, for
// example by dropping a constraint, which must never happen in the shared
// database. The roles are the same as in the shared one: roles belong to the
// whole server. Each name may be used once per container.
//
// In -short mode NewDatabase skips the calling test.
func NewDatabase(tb testing.TB, name string) map[Role]string {
	tb.Helper()
	superURL := URL(tb, Superuser) // skips in -short mode, fails without Start
	ctx := context.Background()
	super, err := pgxpool.New(ctx, superURL)
	if err != nil {
		tb.Fatalf("testdb: connect: %v", err)
	}
	defer super.Close()
	// CREATE DATABASE takes no parameters; pgx.Identifier quotes the name.
	if _, err := super.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()); err != nil {
		tb.Fatalf("testdb: create database %s: %v", name, err)
	}
	if err := runBootstrap(ctx, name); err != nil {
		tb.Fatalf("testdb: %v", err)
	}
	urls := make(map[Role]string, len(roleURLs))
	for r, s := range roleURLs {
		u, err := url.Parse(s)
		if err != nil {
			tb.Fatalf("testdb: parse connection string: %v", err)
		}
		u.Path = "/" + name
		urls[r] = u.String()
	}
	if _, err := dbmigrate.Up(ctx, urls[Owner]); err != nil {
		tb.Fatalf("testdb: migrate %s: %v", name, err)
	}
	return urls
}
