package testdb

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/dbmigrate"
)

// newDatabase creates an empty database with the roles' grants, and returns
// the URL that bahi_owner uses to migrate it. Tests that roll migrations back
// use one of their own, so the shared test database never changes under other
// tests.
func newDatabase(t *testing.T, name string) (ownerURL string) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs the database")
	}
	ctx := context.Background()

	// CREATE DATABASE needs a role with CREATEDB; only the superuser has it.
	superURL, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	super, err := pgx.Connect(ctx, superURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	if _, err := super.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	if err := runBootstrap(ctx, name); err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(roleURLs[Owner])
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// Every migration applies to an empty database, `goose down` reverses all
// of them, and they apply again afterwards.
func TestMigrationsRoundTrip(t *testing.T) {
	ownerURL := newDatabase(t, "bahi_roundtrip")
	ctx := context.Background()

	if _, err := dbmigrate.Up(ctx, ownerURL); err != nil {
		t.Fatalf("up on an empty database: %v", err)
	}
	if n := countTables(t, ownerURL); n == 0 {
		t.Fatal("no tables after up")
	}
	if err := dbmigrate.DownTo(ctx, ownerURL, 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := countTables(t, ownerURL); n != 0 {
		t.Errorf("%d tables left after down, want 0", n)
	}
	if _, err := dbmigrate.Up(ctx, ownerURL); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}

// Migration 00006 must notice wrong limit copies that already exist. Row-level
// security hides rows from its owner, so a plain ADD FOREIGN KEY would accept
// them. Once the copy is corrected, the migration applies and leaves row-level
// security forced.
func TestFlagChecksMigrationFindsWrongCopies(t *testing.T) {
	ownerURL := newDatabase(t, "bahi_flag_checks")
	ctx := context.Background()
	if _, err := dbmigrate.Up(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	if err := dbmigrate.DownTo(ctx, ownerURL, 5); err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	const id = "00000000-0000-7000-8000-000000000001" // tenant, ledger and account
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`select set_config('app.tenant_id', '` + id + `', false)`)
	exec(`insert into tenants (id, name) values ('` + id + `', 't')`)
	exec(`insert into ledgers (id, tenant_id, name) values ('` + id + `', '` + id + `', 'l')`)
	exec(`insert into assets (tenant_id, code, kind, scale) values ('` + id + `', 'INR', 'currency', 2)`)
	exec(`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type, flags)
		values ('` + id + `', '` + id + `', '` + id + `', '2000', 'Wallet', 'INR', 'liability', 1)`)
	exec(`insert into account_balances (account_id, tenant_id, limit_debits, limit_credits)
		values ('` + id + `', '` + id + `', false, false)`)

	_, err = dbmigrate.Up(ctx, ownerURL)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "account_balances_limits_match_flags" {
		t.Fatalf("up with a wrong copy: %v, want a violation of account_balances_limits_match_flags", err)
	}

	exec(`update account_balances set limit_debits = true`)
	if _, err := dbmigrate.Up(ctx, ownerURL); err != nil {
		t.Fatalf("up with the copy corrected: %v", err)
	}
	var forced int
	err = conn.QueryRow(ctx, `select count(*) from pg_class
		where relname in ('accounts', 'account_balances') and relrowsecurity and relforcerowsecurity`).Scan(&forced)
	if err != nil {
		t.Fatal(err)
	}
	if forced != 2 {
		t.Errorf("row-level security is forced on %d of 2 tables", forced)
	}
}

// countTables counts the tables in schema public other than goose's own
// version table.
func countTables(t *testing.T, dsn string) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var n int
	err = conn.QueryRow(ctx,
		`select count(*) from pg_tables where schemaname = 'public' and tablename <> 'goose_db_version'`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
