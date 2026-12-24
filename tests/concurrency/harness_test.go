package concurrency

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/api"
	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/telemetry"
	"github.com/pixmania2/bahi/internal/testdb"
	"github.com/pixmania2/bahi/internal/verify"
)

// The budgets of spec W5-01, R1. Every push runs the defaults; the nightly
// workflow passes -concurrency.workers=256 -concurrency.duration=2m.
var (
	workers  = flag.Int("concurrency.workers", 64, "workers per scenario")
	duration = flag.Duration("concurrency.duration", 5*time.Second, "how long a scenario runs")
	seedFlag = flag.Uint64("concurrency.seed", 0, "seed of the workers' random sources; 0 picks one")
)

// maxRetries is how often a worker sends a request again after 503
// retry-exhausted, with the same key (owner decision Q1, rule R9).
const maxRetries = 5

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// seed returns the seed of this run: the flag, or a random one.
var seed = sync.OnceValue(func() uint64 {
	if *seedFlag != 0 {
		return *seedFlag
	}
	return rand.Uint64() // #nosec G404 -- a test seed
})

// tenantAuth trusts the tenant id in "Bearer <tenant id>". Authentication has
// its own tests.
type tenantAuth struct{}

func (tenantAuth) Authenticate(_ context.Context, r *http.Request) (auth.Principal, error) {
	return auth.Principal{
		TenantID: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
		Subject:  "apikey:concurrency",
		Scopes:   []string{"ledger:read", "ledger:write", "ledger:close"},
	}, nil
}

// answer is one HTTP response as the workers see it.
type answer struct {
	status   int
	problem  string // the problem type without "urn:bahi:problem:", or ""
	replayed bool
	body     map[string]any
	// retryAfter is how long the service asks the client to wait before it
	// sends the request again (the Retry-After header), or 0.
	retryAfter time.Duration
}

// String is how an answer appears in the report and in failures, for example
// "409 limit-exceeded".
func (a answer) String() string {
	if a.problem == "" {
		return fmt.Sprint(a.status)
	}
	return fmt.Sprint(a.status, " ", a.problem)
}

// id is the "id" member of the body: the entry's id after a 201.
func (a answer) id() string { s, _ := a.body["id"].(string); return s }

// env is one scenario: a tenant with a ledger, the real HTTP handler, store
// and PostgreSQL, and a record of every answer.
type env struct {
	t             *testing.T
	urls          map[testdb.Role]string // the database's connection strings
	stopTelemetry func()
	pool          *pgxpool.Pool // bahi_app, one connection per worker (R2)
	store         *store.Store
	srv           *httptest.Server
	client        *http.Client
	tenant        uuid.UUID
	ledger        string
	inr           string // the asset code

	// lenient is true for the controls: unexpected answers are counted, not
	// failures, because the store under test is wrong on purpose.
	lenient bool

	mu      sync.Mutex
	tally   map[string]int  // "post 201" -> count, for the report
	created map[string]bool // ids of entries answered 201, not replayed (R7)
	closes  int             // closes answered 201, not replayed (R7)
	retries atomic.Int64    // 503s that were sent again (R9)
	errors  atomic.Int64    // reported unexpected answers, to cap the log

	deadlocksBefore int64
}

// newEnv starts a scenario in the shared database, with the strategy that
// BAHI_CONCURRENCY_STRATEGY names (lock if it is not set).
func newEnv(t *testing.T, conns int) *env {
	t.Helper()
	return newEnvWith(t, conns, store.Strategy(os.Getenv("BAHI_CONCURRENCY_STRATEGY")))
}

func newEnvWith(t *testing.T, conns int, strategy store.Strategy) *env {
	t.Helper()
	urls := map[testdb.Role]string{}
	for _, r := range append(slices.Clone(testdb.Roles), testdb.Superuser) {
		urls[r] = testdb.URL(t, r)
	}
	return newEnvIn(t, urls, conns, strategy)
}

// newEnvIn starts a scenario in the database of urls, with a pool of conns
// connections to it, and the given strategy.
func newEnvIn(t *testing.T, urls map[testdb.Role]string, conns int, strategy store.Strategy) *env {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("seed %d; replay with -concurrency.seed=%d (same requests, not the same timing: R3)", seed(), seed())
		}
	})
	cfg, err := pgxpool.ParseConfig(urls[testdb.App])
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = int32(max(conns, 4)) // #nosec G115 -- a small worker count
	log := slog.New(slog.DiscardHandler)
	// Off unless the variable is set. Set it to watch a run on the dashboard
	// or to measure what telemetry costs (W6-02).
	tel, stopTelemetry, err := telemetry.Start(context.Background(), os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "concurrency", log)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := store.NewPool(context.Background(), cfg, tel)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(pool, store.Config{Strategy: strategy, Telemetry: tel})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.NewHandler(api.Config{
		Logger: log, Auth: tenantAuth{}, Telemetry: tel,
		Ready:  func(context.Context) error { return nil },
		Routes: api.Routes(st, log),
	}))
	e := &env{
		t: t, urls: urls, stopTelemetry: sync.OnceFunc(func() { _ = stopTelemetry(context.Background()) }), pool: pool, store: st, srv: srv, inr: "INR",
		client: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: conns + 4}},
		tally:  map[string]int{}, created: map[string]bool{},
	}
	t.Cleanup(e.stop)
	e.tenant = newTenant(t, urls[testdb.Owner])
	e.must("setup", e.send("POST", "/v1/assets", "asset", map[string]any{"code": e.inr, "kind": "currency", "scale": 2}), "201")
	l := e.send("POST", "/v1/ledgers", "ledger", map[string]any{"name": "concurrency"})
	e.must("setup", l, "201")
	e.ledger, _ = l.body["ledger"].(map[string]any)["id"].(string)
	e.deadlocksBefore = e.deadlocks()
	return e
}

// newTenant inserts a tenant through the owner's connection string, like
// testdb.NewTenant, but in any database.
func newTenant(t *testing.T, ownerURL string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	conn, err := pgxpool.New(context.Background(), ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(context.Background(), `insert into tenants (id, name) values ($1, $2)`, id, "concurrency-"+id.String()); err != nil {
		t.Fatal(err)
	}
	return id
}

// stop shuts the server and the pool down. It may run twice.
func (e *env) stop() {
	e.srv.Close()
	e.stopTelemetry()
	e.pool.Close()
}

// send sends one request and records its answer. After 503 retry-exhausted it
// waits as long as Retry-After says and sends the same request again with the
// same key, up to maxRetries times; a sixth 503 is returned as it is and fails
// the scenario (R9).
//
// The wait matters under the serializable strategy. A worker that sends again
// at once goes straight back into the conflict that used up its attempts, and
// on a slow machine it can lose six times in a row.
func (e *env) send(method, path, key string, body any) answer {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			e.t.Fatal(err)
		}
	}
	var a answer
	for try := 0; ; try++ {
		a = e.once(method, path, key, payload)
		if a.status != http.StatusServiceUnavailable || try == maxRetries {
			break
		}
		e.retries.Add(1)
		time.Sleep(a.retryAfter)
	}
	if a.status == http.StatusCreated && !a.replayed {
		e.mu.Lock()
		if strings.HasSuffix(path, "/close") {
			e.closes++
		} else if strings.HasPrefix(path, "/v1/entries") {
			e.created[a.id()] = true
		}
		e.mu.Unlock()
	}
	return a
}

func (e *env) once(method, path, key string, payload []byte) answer {
	req, err := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(payload))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.tenant.String())
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := e.client.Do(req)
	if err != nil {
		// Status 0: never an allowed answer.
		return answer{problem: "transport error: " + err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return answer{problem: "read error: " + err.Error()}
	}
	a := answer{status: res.StatusCode, replayed: res.Header.Get("Idempotent-Replayed") == "true", body: map[string]any{}}
	if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil {
		a.retryAfter = time.Duration(s) * time.Second
	}
	_ = json.Unmarshal(raw, &a.body) // a body that is not JSON shows up as an unexpected answer
	if typ, ok := a.body["type"].(string); ok && res.StatusCode >= 400 {
		a.problem = strings.TrimPrefix(typ, "urn:bahi:problem:")
	}
	return a
}

// expect records a under op and reports it unless it is one of allowed,
// written like "201" or "409 limit-exceeded" (R4). A limit refusal must name
// the account (R6). It reports whether a was allowed.
func (e *env) expect(op string, a answer, allowed ...string) bool {
	e.mu.Lock()
	e.tally[op+" "+a.String()]++
	e.mu.Unlock()
	ok := slices.Contains(allowed, a.String())
	if ok && a.problem == "limit-exceeded" && a.body["account_id"] == nil {
		e.fail("%s: %s without account_id: the database CHECK refused it, so the check under the lock was wrong (R6)", op, a)
		return false
	}
	if !ok {
		e.fail("%s: unexpected answer %s, want one of %q: %v", op, a, allowed, a.body)
	}
	return ok
}

// must is expect for a request that has to succeed before anything else
// makes sense: it stops the test.
func (e *env) must(op string, a answer, allowed ...string) answer {
	e.t.Helper()
	if !slices.Contains(allowed, a.String()) {
		e.t.Fatalf("%s: %s, want one of %q: %v", op, a, allowed, a.body)
	}
	return a
}

// fail reports an error, at most 20 per scenario, so that a broken run stays
// readable. Every call still counts.
func (e *env) fail(format string, args ...any) {
	if e.lenient {
		return
	}
	if e.errors.Add(1) <= 20 {
		e.t.Errorf(format, args...)
	} else {
		e.t.Fail()
	}
}

// run starts n workers and waits for them. Each has its own random source,
// made from the seed and its number (R3).
func (e *env) run(n int, work func(w int, r *rand.Rand)) {
	var wg sync.WaitGroup
	for w := range n {
		wg.Go(func() { work(w, rand.New(rand.NewPCG(seed(), uint64(w)))) }) // #nosec G404 G115 -- test data
	}
	wg.Wait()
}

// together runs the functions at the same moment, as far as goroutines can,
// and waits for them.
func together(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Go(func() { <-start; fn() })
	}
	close(start)
	wg.Wait()
}

// account is one account the scenario created.
type account struct{ id, code string }

// accounts creates accounts in the ledger, in batches of up to 1,000 (the
// contract's limit). Codes get the prefix; flags are the same for all.
func (e *env) accounts(prefix string, n int, flags ...string) []account {
	e.t.Helper()
	if flags == nil {
		flags = []string{}
	}
	var out []account
	for start := 0; start < n; start += 1000 {
		var batch []map[string]any
		for i := start; i < min(start+1000, n); i++ {
			batch = append(batch, map[string]any{
				"code": fmt.Sprintf("%s-%d", prefix, i), "name": prefix, "type": "liability", "asset": e.inr, "flags": flags,
			})
		}
		a := e.must("create accounts", e.send("POST", "/v1/accounts", fmt.Sprintf("accounts-%s-%d", prefix, start),
			map[string]any{"ledger_id": e.ledger, "accounts": batch}), "201")
		for _, acc := range a.body["accounts"].([]any) {
			m := acc.(map[string]any)
			out = append(out, account{id: m["id"].(string), code: m["code"].(string)})
		}
	}
	return out
}

// entryBody is a two-line entry: debit from, credit to.
func (e *env) entryBody(mode, date string, from, to account, amount int64) map[string]any {
	return map[string]any{
		"ledger_id": e.ledger, "mode": mode, "effective_date": date,
		"lines": []map[string]any{
			{"account_id": from.id, "direction": "debit", "amount_minor": fmt.Sprint(amount)},
			{"account_id": to.id, "direction": "credit", "amount_minor": fmt.Sprint(amount)},
		},
	}
}

// available reads an account's available balance through the API.
func (e *env) available(a account) string {
	e.t.Helper()
	b := e.must("balance", e.send("GET", "/v1/accounts/"+a.id+"/balance", "", nil), "200")
	s, _ := b.body["available_minor"].(string)
	return s
}

// query runs one statement as the superuser in the scenario's database and
// returns the single value it selects.
func query[T any](e *env, sql string, args ...any) T {
	e.t.Helper()
	conn, err := pgxpool.New(context.Background(), e.urls[testdb.Superuser])
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close()
	var v T
	if err := conn.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return v
}

// deadlocks reads PostgreSQL's deadlock counter for the scenario's database.
// The counter covers the whole database, which is why scenarios never run in
// parallel.
func (e *env) deadlocks() int64 {
	return query[int64](e, `select deadlocks from pg_stat_database where datname = current_database()`)
}

// waitForAppSessions waits until every bahi_app session of the database has
// ended after stop. A session reports its statistics, the deadlock count
// among them, at the latest when it ends.
func (e *env) waitForAppSessions() {
	e.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if query[int64](e, `select count(*) from pg_stat_activity where datname = current_database() and usename = 'bahi_app'`) == 0 {
			return
		}
	}
	e.t.Fatal("bahi_app sessions did not end")
}

// newDeadlocks stops the service and returns how many deadlocks PostgreSQL
// counted since the scenario began.
func (e *env) newDeadlocks() int64 {
	e.t.Helper()
	e.stop()
	e.waitForAppSessions()
	// The statistics are written as each session ends; give the last one a
	// moment if the count has not moved yet.
	n := e.deadlocks() - e.deadlocksBefore
	for i := 0; n == 0 && i < 10; i++ {
		time.Sleep(50 * time.Millisecond)
		n = e.deadlocks() - e.deadlocksBefore
	}
	return n
}

// verify runs `bahi verify` in-process on the scenario's tenant.
func (e *env) verify() verify.Report {
	e.t.Helper()
	conn, err := pgxpool.New(context.Background(), e.urls[testdb.Verify])
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	r, err := verify.Run(context.Background(), conn, e.tenant)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Logf("verify took %v", time.Since(start).Round(time.Millisecond))
	return r
}

// violations lists verify's findings in one line each.
func violations(r verify.Report) []string {
	var out []string
	for _, c := range r.Checks {
		for _, v := range c.Rows {
			out = append(out, fmt.Sprintf("invariant %d (%s): %s: %s", c.Invariant, c.Name, v.Subject, v.Detail))
		}
	}
	return out
}

// finish ends a scenario with the checks every scenario shares: no deadlock
// (R5), answers that match the journal (R7) and a clean verify (R8). It
// logs the answers it saw.
func (e *env) finish() {
	e.t.Helper()
	if n := e.newDeadlocks(); n != 0 {
		e.t.Errorf("PostgreSQL counted %d deadlocks (R5)", n)
	}
	e.checkJournal()
	if r := e.verify(); !r.Clean {
		e.t.Errorf("verify found violations (R8):\n%s", strings.Join(violations(r), "\n"))
	}
	e.report()
}

// checkJournal compares the 201 answers with the journal (R7).
func (e *env) checkJournal() {
	e.t.Helper()
	ids := query[[]string](e, `select coalesce(array_agg(id::text), '{}') from entries where tenant_id = $1`, e.tenant)
	stored := map[string]bool{}
	for _, id := range ids {
		stored[id] = true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for id := range e.created {
		if !stored[id] {
			e.t.Errorf("entry %s was answered 201 but is not in the journal (R7)", id)
		}
	}
	for id := range stored {
		if !e.created[id] {
			e.t.Errorf("entry %s is in the journal but no request was answered 201 for it (R7)", id)
		}
	}
	if n := query[int](e, `select count(*)::int from period_closes where tenant_id = $1`, e.tenant); n != e.closes {
		e.t.Errorf("%d closes in the journal, %d answered 201 (R7)", n, e.closes)
	}
}

// report logs every answer by operation, and the retries.
func (e *env) report() {
	e.mu.Lock()
	defer e.mu.Unlock()
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(e.tally)) {
		lines = append(lines, fmt.Sprintf("  %-50s %d", k, e.tally[k]))
	}
	e.t.Logf("seed %d, %d entries, %d closes, %d retries after 503, %+v\n%s",
		seed(), len(e.created), e.closes, e.retries.Load(), e.store.Stats(), strings.Join(lines, "\n"))
}

// book is what the workers expect the posted totals to be, from the entries
// they were told were accepted.
type book struct {
	mu              sync.Mutex
	debits, credits map[string]int64 // by account id
}

func newBook() *book { return &book{debits: map[string]int64{}, credits: map[string]int64{}} }

// add books an accepted two-line entry that debits from and credits to.
func (b *book) add(from, to account, amount int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.debits[from.id] += amount
	b.credits[to.id] += amount
}

// check compares the posted totals of every account with the book, and
// requires every pending total to be 0 if pendingZero is set.
func (e *env) checkBook(b *book, accounts []account, pendingZero bool) {
	e.t.Helper()
	conn, err := pgxpool.New(context.Background(), e.urls[testdb.Superuser])
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close()
	for _, a := range accounts {
		var dp, cp, dn, cn int64
		err := conn.QueryRow(context.Background(), `select debits_posted, credits_posted, debits_pending, credits_pending
			from account_balances where account_id = $1`, a.id).Scan(&dp, &cp, &dn, &cn)
		if err != nil {
			e.t.Fatal(err)
		}
		if dp != b.debits[a.id] || cp != b.credits[a.id] {
			e.t.Errorf("%s: posted %d/%d, the accepted entries add up to %d/%d", a.code, dp, cp, b.debits[a.id], b.credits[a.id])
		}
		if pendingZero && (dn != 0 || cn != 0) {
			e.t.Errorf("%s: pending %d/%d, want 0/0", a.code, dn, cn)
		}
	}
}
