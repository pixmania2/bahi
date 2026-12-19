package store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/testdb"
)

// W1-04 acceptance tests: the tenancy and accounts schema
// (migrations/00002_tenancy_accounts.sql). They run SQL directly, as the
// real bahi_app role with the tenant setting applied, because the Go store
// code arrives in W1-05.

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// PostgreSQL error codes (SQLSTATE) the tests expect.
const (
	checkViolation      = "23514"
	foreignKeyViolation = "23503"
	permissionDenied    = "42501" // insufficient_privilege
)

// execAs runs one statement as bahi_app inside its own transaction, with
// app.tenant_id set for that transaction only (set_config's third argument,
// true, makes it transaction-local, as ADR-0010 requires). It commits on
// success and returns the statement's error otherwise.
//
// Each statement gets its own transaction because, in PostgreSQL, a failed
// statement aborts the transaction it is in.
func execAs(t *testing.T, tenant uuid.UUID, sql string, args ...any) error {
	t.Helper()
	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.App).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Rollback after Commit is a harmless no-op.
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, tenant.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// mustExecAs is execAs for setup steps that must succeed.
func mustExecAs(t *testing.T, tenant uuid.UUID, sql string, args ...any) {
	t.Helper()
	if err := execAs(t, tenant, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// wantCode fails the test unless err is a PostgreSQL error with SQLSTATE code.
func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("error = %v, want SQLSTATE %s", err, code)
	}
	if pgErr.Code != code {
		t.Fatalf("SQLSTATE %s (%s), want %s", pgErr.Code, pgErr.Message, code)
	}
}

func newID(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// fixture is one tenant with a ledger, an INR asset, and one account with
// its balance row.
type fixture struct {
	tenant, ledger, account uuid.UUID
}

// newFixture builds a fixture. limitDebits sets the balance row's copy of
// flag 1 (DEBITS_MUST_NOT_EXCEED_CREDITS) and the flag itself.
func newFixture(t *testing.T, limitDebits bool) fixture {
	t.Helper()
	f := fixture{tenant: testdb.NewTenant(t), ledger: newID(t), account: newID(t)}
	flags := 0
	if limitDebits {
		flags = 1
	}
	mustExecAs(t, f.tenant, `insert into ledgers (id, tenant_id, name) values ($1, $2, 'main')`, f.ledger, f.tenant)
	mustExecAs(t, f.tenant, `insert into assets (tenant_id, code, kind, scale) values ($1, 'INR', 'currency', 2)`, f.tenant)
	mustExecAs(t, f.tenant,
		`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type, flags)
		 values ($1, $2, $3, '1100', 'Bank', 'INR', 'asset', $4)`,
		f.account, f.tenant, f.ledger, flags)
	mustExecAs(t, f.tenant,
		`insert into account_balances (account_id, tenant_id, limit_debits, limit_credits)
		 values ($1, $2, $3, false)`,
		f.account, f.tenant, limitDebits)
	return f
}

// Acceptance: a ledger, an INR asset, an account and its balance row can be
// inserted, and the application can read them back.
func TestInsertLedgerAssetAccountBalance(t *testing.T) {
	f := newFixture(t, false)

	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.App).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, f.tenant.String()); err != nil {
		t.Fatal(err)
	}
	var code, asset string
	var debits int64
	err = tx.QueryRow(ctx,
		`select a.code, a.asset_code, b.debits_posted
		   from accounts a join account_balances b on b.account_id = a.id
		  where a.id = $1`, f.account).Scan(&code, &asset, &debits)
	if err != nil {
		t.Fatal(err)
	}
	if code != "1100" || asset != "INR" || debits != 0 {
		t.Errorf("got (%s, %s, %d), want (1100, INR, 0)", code, asset, debits)
	}
}

// Acceptance: the CHECK constraints on assets and accounts.
func TestAssetAndAccountChecks(t *testing.T) {
	f := newFixture(t, false)

	t.Run("asset scale 9", func(t *testing.T) {
		err := execAs(t, f.tenant,
			`insert into assets (tenant_id, code, kind, scale) values ($1, 'XAU', 'security', 9)`, f.tenant)
		wantCode(t, err, checkViolation)
	})
	t.Run("account type foo", func(t *testing.T) {
		err := execAs(t, f.tenant,
			`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type)
			 values ($1, $2, $3, '9999', 'Bad', 'INR', 'foo')`,
			newID(t), f.tenant, f.ledger)
		wantCode(t, err, checkViolation)
	})
}

// Acceptance: limit_debits means debits, posted plus pending, may not exceed
// posted credits.
func TestLimitDebitsCheck(t *testing.T) {
	f := newFixture(t, true)
	update := `update account_balances
	              set debits_posted = $2, credits_posted = $3, debits_pending = $4
	            where account_id = $1`

	cases := []struct {
		name                     string
		debits, credits, pending int64
		wantErr                  bool
	}{
		{"posted debit without credit", 1, 0, 0, true},
		{"pending debit without credit", 0, 0, 1, true},
		{"debits plus pending equal credits", 3, 5, 2, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := execAs(t, f.tenant, update, f.account, c.debits, c.credits, c.pending)
			if c.wantErr {
				wantCode(t, err, checkViolation)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Acceptance: the application role cannot change static data or delete
// anything. The privilege check runs before row-level security, so these
// fail even for rows the tenant can see.
func TestAppPrivileges(t *testing.T) {
	f := newFixture(t, false)

	cases := map[string]string{
		"update accounts":           `update accounts set name = 'Renamed' where id = '` + f.account.String() + `'`,
		"update assets":             `update assets set scale = 3 where code = 'INR'`,
		"delete from accounts":      `delete from accounts`,
		"truncate account_balances": `truncate account_balances`,
	}
	for name, sql := range cases {
		t.Run(name, func(t *testing.T) {
			wantCode(t, execAs(t, f.tenant, sql), permissionDenied)
		})
	}
}

// Acceptance: an account cannot point at another tenant's ledger, even with
// the correct ledger id and its own tenant_id. The composite foreign key
// (tenant_id, ledger_id) finds no ledger with that pair.
func TestCrossTenantLedgerReference(t *testing.T) {
	a := newFixture(t, false)
	b := newFixture(t, false)

	err := execAs(t, b.tenant,
		`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type)
		 values ($1, $2, $3, '2000', 'Stolen', 'INR', 'liability')`,
		newID(t), b.tenant, a.ledger)
	wantCode(t, err, foreignKeyViolation)
}

// account_balances is created with fillfactor 70 (ADR-0002).
func TestBalancesFillfactor(t *testing.T) {
	var opts []string
	err := testdb.Pool(t, testdb.Owner).QueryRow(context.Background(),
		`select coalesce(reloptions, '{}') from pg_class where oid = 'account_balances'::regclass`).Scan(&opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts) != 1 || opts[0] != "fillfactor=70" {
		t.Errorf("reloptions = %v, want [fillfactor=70]", opts)
	}
}
