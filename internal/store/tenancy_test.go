package store

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/store/db"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W1-05: the cross-tenant attack suite (ADR-0010, proposed invariant 10,
// threat T1). Every case connects as bahi_app, the role `bahi serve` uses,
// and goes through InTenantTx unless the case is about bypassing it.
//
// W5-03 adds the journal: references to another tenant's entries and accounts
// are TestAttackJournalReferences (journal_schema_test.go), and what a client
// sees over HTTP is TestAttackJournal (internal/api/tenancy_test.go).

// More SQLSTATE codes (the first ones are in schema_test.go).
const (
	uniqueViolation  = "23505"
	lockNotAvailable = "55P03" // lock_timeout
	queryCanceled    = "57014" // statement_timeout
	// A row that fails a policy's WITH CHECK is reported as
	// insufficient_privilege, the same code as a missing grant.
	rlsPolicyViolation = permissionDenied
)

// rlsExempt lists the tables that have a tenant_id column but, by design,
// no row-level security (ADR-0010, "Cross-tenant workers"; api_keys is read
// before the tenant is known, W2-01).
var rlsExempt = []string{"outbox", "api_keys"}

// newStore returns a Store over the shared bahi_app pool.
func newStore(t *testing.T, cfg Config) *Store {
	t.Helper()
	if cfg.Strategy == "" {
		// CI runs this package once for each strategy.
		cfg.Strategy = Strategy(os.Getenv("BAHI_CONCURRENCY_STRATEGY"))
	}
	s, err := New(testdb.Pool(t, testdb.App), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// tenantData is one tenant with a ledger, an INR asset and one account
// (with its balance row), all created through the sqlc queries, plus one
// row in each journal table (an entry has two lines).
type tenantData struct {
	tenant, ledger, account, entry uuid.UUID
}

// seededRows is how many rows of table seedTenant creates.
func seededRows(table string) int {
	if table == "entry_lines" {
		return 2
	}
	return 1
}

func seedTenant(t *testing.T, s *Store) tenantData {
	t.Helper()
	d := tenantData{tenant: testdb.NewTenant(t), ledger: newID(t), account: newID(t), entry: newID(t)}
	err := s.InTenantTx(context.Background(), d.tenant, func(tx pgx.Tx) error {
		ctx := context.Background()
		q := db.New(tx)
		if _, err := q.InsertLedger(ctx, db.InsertLedgerParams{ID: d.ledger, Name: "main"}); err != nil {
			return err
		}
		if _, err := q.InsertAsset(ctx, db.InsertAssetParams{Code: "INR", Kind: "currency", Scale: 2}); err != nil {
			return err
		}
		_, err := q.InsertAccount(ctx, db.InsertAccountParams{
			ID: d.account, LedgerID: d.ledger, Code: "1100", Name: "Bank",
			AssetCode: "INR", Type: "asset", Flags: 1,
		})
		if err != nil {
			return err
		}
		// Balance totals are not touched: these rows only need to exist.
		if err := insertEntry(ctx, tx, d.tenant, testEntry{id: d.entry, ledger: d.ledger, kind: "post"}); err != nil {
			return err
		}
		for i, direction := range []string{"D", "C"} {
			if err := insertLine(ctx, tx, d.tenant, d.entry, i+1, testLine{d.account, "INR", direction, 100, "P"}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, insertClose, d.tenant, d.ledger); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, insertClaim, d.tenant, newID(t))
		return err
	})
	if err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	return d
}

// Raw inserts of one close and one claimed idempotency key.
const (
	insertClose = `insert into period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
		values ($1, $2, '2026-02-28', clock_timestamp(), 'test')`
	insertClaim = `insert into idempotency_keys (tenant_id, key, request_hash, status, lease_token, lease_until)
		values ($1, 'seed-key', sha256('r'), 'in_progress', $2, now())`
)

// asTenant runs fn in InTenantTx for tenant and returns fn's error.
func asTenant(t *testing.T, s *Store, tenant uuid.UUID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	ctx := context.Background()
	return s.InTenantTx(ctx, tenant, func(tx pgx.Tx) error { return fn(ctx, tx) })
}

// tenantTables lists, from the catalog, every table in the public schema
// that has a tenant_id column and is not RLS-exempt.
func tenantTables(t *testing.T) []string {
	t.Helper()
	rows, err := testdb.Pool(t, testdb.Owner).Query(context.Background(),
		`select c.relname
		   from pg_class c
		   join pg_namespace n on n.oid = c.relnamespace
		   join pg_attribute a on a.attrelid = c.oid
		  where n.nspname = 'public' and c.relkind in ('r', 'p')
		    and a.attname = 'tenant_id' and not a.attisdropped
		  order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(rlsExempt, n) })
	if len(names) == 0 {
		t.Fatal("no tenant tables found; the catalog query is wrong")
	}
	return names
}

// countVisible returns how many rows of each table q can see.
func countVisible(t *testing.T, q db.DBTX, tables []string) map[string]int {
	t.Helper()
	got := make(map[string]int, len(tables))
	for _, table := range tables {
		var n int
		// The table name comes from the catalog, not from input; quote it as
		// an identifier anyway.
		sql := `select count(*) from ` + pgx.Identifier{table}.Sanitize()
		if err := q.QueryRow(context.Background(), sql).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		got[table] = n
	}
	return got
}

func wantNoRows(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("%s: err = %v, want no rows", what, err)
	}
}

// Case 1: A selects B's ledgers, accounts, balances (and assets) by id and
// gets zero rows, exactly as if the ids did not exist.
func TestAttackReadOtherTenant(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)

	err := asTenant(t, s, a.tenant, func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		_, err := q.GetLedger(ctx, b.ledger)
		wantNoRows(t, "GetLedger(B)", err)
		_, err = q.GetAccount(ctx, b.account)
		wantNoRows(t, "GetAccount(B)", err)
		_, err = q.GetBalance(ctx, b.account)
		wantNoRows(t, "GetBalance(B)", err)

		// A's own INR is visible; B's INR is not, even by its full key.
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from assets where tenant_id = $1`, b.tenant).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("A sees %d of B's assets, want 0", n)
		}

		// A filter that matches nothing must not be what hides B: a scan
		// with no filter at all sees only A's rows.
		for table, n := range countVisible(t, tx, tenantTables(t)) {
			if want := seededRows(table); n != want {
				t.Errorf("A sees %d rows in %s, want %d (its own)", n, table, want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Control: B can read its own rows, so the ids above were real.
	err = asTenant(t, s, b.tenant, func(ctx context.Context, tx pgx.Tx) error {
		_, err := db.New(tx).GetBalance(ctx, b.account)
		return err
	})
	if err != nil {
		t.Fatalf("B reads its own balance: %v", err)
	}
}

// Case 2: A inserts a row carrying B's tenant_id into every tenant table and
// each insert fails the policy's WITH CHECK.
func TestAttackInsertWithOtherTenantID(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)

	cases := map[string]struct {
		sql  string
		args []any
	}{
		"ledgers": {
			`insert into ledgers (id, tenant_id, name) values ($1, $2, 'planted')`,
			[]any{newID(t), b.tenant},
		},
		"assets": {
			`insert into assets (tenant_id, code, kind, scale) values ($1, 'USD', 'currency', 2)`,
			[]any{b.tenant},
		},
		"accounts": {
			`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type)
			 values ($1, $2, $3, '9000', 'Planted', 'INR', 'asset')`,
			[]any{newID(t), b.tenant, b.ledger},
		},
		"account_balances": {
			`insert into account_balances (account_id, tenant_id, limit_debits, limit_credits)
			 values ($1, $2, false, false)`,
			[]any{b.account, b.tenant},
		},
		"entries": {
			`insert into entries (id, tenant_id, ledger_id, kind, effective_date, content_hash, created_at, created_by)
			 values ($1, $2, $3, 'post', '2026-03-15', sha256('x'), now(), 'planted')`,
			[]any{newID(t), b.tenant, b.ledger},
		},
		"entry_lines": {
			`insert into entry_lines (tenant_id, entry_id, line_no, account_id, asset_code,
			                          direction, amount_minor, book, effective_date)
			 values ($1, $2, 3, $3, 'INR', 'D', 1, 'P', '2026-03-15')`,
			[]any{b.tenant, b.entry, b.account},
		},
		"period_closes":    {insertClose, []any{b.tenant, b.ledger}},
		"idempotency_keys": {insertClaim, []any{b.tenant, newID(t)}},
	}
	// Every tenant table must have a case here.
	for _, table := range tenantTables(t) {
		if _, ok := cases[table]; !ok {
			t.Errorf("no insert attack for tenant table %s; add one", table)
		}
	}
	for table, c := range cases {
		t.Run(table, func(t *testing.T) {
			err := asTenant(t, s, a.tenant, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, c.sql, c.args...)
				return err
			})
			wantCode(t, err, rlsPolicyViolation)
		})
	}
}

// Case 3: A, as itself, inserts an account that points at B's ledger id.
// The composite foreign key (tenant_id, ledger_id) finds no such pair,
// because tenant_id is A's.
func TestAttackReferenceOtherTenant(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)

	err := asTenant(t, s, a.tenant, func(ctx context.Context, tx pgx.Tx) error {
		_, err := db.New(tx).InsertAccount(ctx, db.InsertAccountParams{
			ID: newID(t), LedgerID: b.ledger, Code: "2000", Name: "Stolen",
			AssetCode: "INR", Type: "liability",
		})
		return err
	})
	wantCode(t, err, foreignKeyViolation)
}

// Found while writing case 3, raised as a question in the W1-05 pull
// request: the primary keys of ledgers, accounts and account_balances are
// the id alone, so they are unique across all tenants. If A inserts a row
// with an id that B already uses, the insert fails with a unique violation,
// not a policy or foreign-key error, which tells A that the id exists. Ids
// are UUIDv7 values generated by the service, so A cannot pick them through
// the API; the channel is only open to code that runs SQL as bahi_app.
//
// This test pins today's behaviour (the insert is rejected and B's data is
// untouched). If the owner decides to close the channel, the expected code
// changes here.
func TestKnownChannelIDCollision(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)

	cases := map[string]func(ctx context.Context, q *db.Queries) error{
		"ledger with B's ledger id": func(ctx context.Context, q *db.Queries) error {
			_, err := q.InsertLedger(ctx, db.InsertLedgerParams{ID: b.ledger, Name: "probe"})
			return err
		},
		"account with B's account id": func(ctx context.Context, q *db.Queries) error {
			_, err := q.InsertAccount(ctx, db.InsertAccountParams{
				ID: b.account, LedgerID: a.ledger, Code: "probe", Name: "probe",
				AssetCode: "INR", Type: "asset",
			})
			return err
		},
	}
	for name, insert := range cases {
		t.Run(name, func(t *testing.T) {
			err := asTenant(t, s, a.tenant, func(ctx context.Context, tx pgx.Tx) error {
				return insert(ctx, db.New(tx))
			})
			wantCode(t, err, uniqueViolation)
		})
	}
}

// Case 4: A updates B's balance row by id: zero rows affected, and B's row
// is unchanged.
func TestAttackUpdateOtherTenantBalance(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)

	err := asTenant(t, s, a.tenant, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`update account_balances set credits_posted = 1000000 where account_id = $1`, b.account)
		if err != nil {
			return err
		}
		if n := tag.RowsAffected(); n != 0 {
			t.Errorf("rows affected = %d, want 0", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	err = asTenant(t, s, b.tenant, func(ctx context.Context, tx pgx.Tx) error {
		bal, err := db.New(tx).GetBalance(ctx, b.account)
		if err != nil {
			return err
		}
		if bal.CreditsPosted != 0 || bal.Version != 0 {
			t.Errorf("B's balance changed: credits_posted %d, version %d", bal.CreditsPosted, bal.Version)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Case 5: A creates a ledger with the same name as B's. Unique constraints
// are tenant-scoped, so this succeeds and reveals nothing about B. Within
// one tenant the name is still unique.
func TestAttackSameNameAsOtherTenant(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)
	insert := func(tenant uuid.UUID) error {
		return asTenant(t, s, tenant, func(ctx context.Context, tx pgx.Tx) error {
			_, err := db.New(tx).InsertLedger(ctx, db.InsertLedgerParams{ID: newID(t), Name: "Books"})
			return err
		})
	}

	if err := insert(b.tenant); err != nil {
		t.Fatalf("B creates Books: %v", err)
	}
	if err := insert(a.tenant); err != nil {
		t.Fatalf("A creates Books after B: %v", err)
	}
	wantCode(t, insert(a.tenant), uniqueViolation)
}

// Case 6: a connection with no tenant set sees zero rows in every tenant
// table, and an insert is rejected. "No tenant" covers three shapes: never
// set, set to the empty string, and the zero id passed to InTenantTx.
func TestAttackNoTenant(t *testing.T) {
	s := newStore(t, Config{})
	seedTenant(t, s) // so there is something to (not) see
	victim := seedTenant(t, s)
	tables := tenantTables(t)
	ctx := context.Background()
	pool := testdb.Pool(t, testdb.App)

	t.Run("never set: select", func(t *testing.T) {
		for table, n := range countVisible(t, pool, tables) {
			if n != 0 {
				t.Errorf("%s: %d rows visible, want 0", table, n)
			}
		}
	})
	t.Run("never set: insert with an explicit tenant_id", func(t *testing.T) {
		_, err := pool.Exec(ctx, `insert into ledgers (id, tenant_id, name) values ($1, $2, 'x')`,
			newID(t), victim.tenant)
		wantCode(t, err, rlsPolicyViolation)
	})
	t.Run("never set: sqlc insert", func(t *testing.T) {
		// The query reads the tenant from the setting and gets NULL.
		// PostgreSQL checks the policy's WITH CHECK before NOT NULL, so the
		// row is rejected by the policy.
		_, err := db.New(pool).InsertLedger(ctx, db.InsertLedgerParams{ID: newID(t), Name: "x"})
		wantCode(t, err, rlsPolicyViolation)
	})
	t.Run("empty string", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, ""); err != nil {
			t.Fatal(err)
		}
		for table, n := range countVisible(t, tx, tables) {
			if n != 0 {
				t.Errorf("%s: %d rows visible, want 0", table, n)
			}
		}
	})
	t.Run("zero id", func(t *testing.T) {
		called := false
		err := s.InTenantTx(ctx, uuid.Nil, func(pgx.Tx) error { called = true; return nil })
		if !errors.Is(err, ErrNoTenant) || called {
			t.Errorf("err = %v, fn called = %v; want ErrNoTenant and not called", err, called)
		}
	})
}

// Case 7: after InTenantTx(A) returns, by commit, by error or by panic, the
// same physical connection carries no tenant and no timeouts, and sees zero
// rows. A pool of one connection guarantees "the same connection"; the
// backend pid proves it.
func TestNoSettingLeaksToNextUse(t *testing.T) {
	seed := newStore(t, Config{})
	a := seedTenant(t, seed)
	tables := tenantTables(t)
	ctx := context.Background()

	cfg := testdb.PoolConfig(t, testdb.App)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s, err := New(pool, Config{LockTimeout: 1234 * time.Millisecond, StatementTimeout: 5678 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}

	errBoom := errors.New("boom")
	endings := map[string]func() error{
		"commit":   func() error { return nil },
		"error":    func() error { return errBoom },
		"panic":    func() error { panic(errBoom) },
		"sql fail": nil, // fn runs a failing statement and returns its error
	}
	for name, end := range endings {
		t.Run(name, func(t *testing.T) {
			var pidIn int
			run := func() error {
				return s.InTenantTx(ctx, a.tenant, func(tx pgx.Tx) error {
					var tenant, lockT, stmtT string
					err := tx.QueryRow(ctx,
						`select pg_backend_pid(), current_setting('app.tenant_id'),
						        current_setting('lock_timeout'), current_setting('statement_timeout')`,
					).Scan(&pidIn, &tenant, &lockT, &stmtT)
					if err != nil {
						return err
					}
					if tenant != a.tenant.String() || lockT != "1234ms" || stmtT != "5678ms" {
						t.Errorf("inside: tenant %q, lock_timeout %q, statement_timeout %q", tenant, lockT, stmtT)
					}
					for table, n := range countVisible(t, tx, tables) {
						if want := seededRows(table); n != want {
							t.Errorf("inside: %s shows %d rows, want %d", table, n, want)
						}
					}
					if end == nil {
						_, err := tx.Exec(ctx, `select 1/0`)
						return err
					}
					return end()
				})
			}

			if name == "panic" {
				func() {
					defer func() {
						if r := recover(); r != errBoom {
							t.Errorf("recovered %v, want errBoom", r)
						}
					}()
					_ = run()
				}()
			} else if err := run(); name == "commit" && err != nil {
				t.Fatal(err)
			} else if name == "error" && !errors.Is(err, errBoom) {
				t.Fatalf("err = %v, want errBoom", err)
			}

			var pidAfter int
			var tenant *string
			var lockT, stmtT string
			err := pool.QueryRow(ctx,
				`select pg_backend_pid(), current_setting('app.tenant_id', true),
				        current_setting('lock_timeout'), current_setting('statement_timeout')`,
			).Scan(&pidAfter, &tenant, &lockT, &stmtT)
			if err != nil {
				t.Fatal(err)
			}
			if pidAfter != pidIn {
				t.Fatalf("backend pid %d after, %d inside: not the same connection", pidAfter, pidIn)
			}
			// Once a custom setting has been set on a connection, PostgreSQL
			// reports it as '' (not NULL) after the transaction ends. Both
			// mean "no tenant" to the policies.
			if tenant != nil && *tenant != "" {
				t.Errorf("after: app.tenant_id = %q, want null or empty", *tenant)
			}
			if lockT != "0" || stmtT != "0" {
				t.Errorf("after: lock_timeout %q, statement_timeout %q, want the server defaults 0", lockT, stmtT)
			}
			for table, n := range countVisible(t, pool, tables) {
				if n != 0 {
					t.Errorf("after: %s shows %d rows, want 0", table, n)
				}
			}
		})
	}
}

// unprotected returns the tenant tables (tables in public with a tenant_id
// column, minus rlsExempt) that do not have row-level security enabled,
// forced, and at least one policy. q may be a transaction, so a test can
// check a table it creates and rolls back.
func unprotected(ctx context.Context, q db.DBTX) ([]string, error) {
	rows, err := q.Query(ctx,
		`select c.relname
		   from pg_class c
		   join pg_namespace n on n.oid = c.relnamespace
		  where n.nspname = 'public' and c.relkind in ('r', 'p')
		    and exists (select 1 from pg_attribute a
		                 where a.attrelid = c.oid and a.attname = 'tenant_id' and not a.attisdropped)
		    and not (c.relname = any($1))
		    and not (c.relrowsecurity and c.relforcerowsecurity
		             and exists (select 1 from pg_policy p where p.polrelid = c.oid))
		  order by c.relname`, rlsExempt)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Case 8: every table with a tenant_id column has RLS enabled and forced
// (and a policy), except the allow-list. The subtests show that the check
// catches each way a later migration could get it wrong.
func TestEveryTenantTableHasForcedRLS(t *testing.T) {
	ctx := context.Background()
	owner := testdb.Pool(t, testdb.Owner)

	bad, err := unprotected(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("tenant tables without enabled+forced RLS and a policy: %v", bad)
	}

	// Each mistake is made inside a transaction that is rolled back, so the
	// shared schema is untouched.
	mistakes := map[string][]string{
		"no RLS at all": {
			`create table w105_probe (id uuid primary key, tenant_id uuid not null)`,
		},
		"enabled but not forced": {
			`create table w105_probe (id uuid primary key, tenant_id uuid not null)`,
			`alter table w105_probe enable row level security`,
			`create policy p on w105_probe using (true)`,
		},
		"forced but no policy": {
			`create table w105_probe (id uuid primary key, tenant_id uuid not null)`,
			`alter table w105_probe enable row level security`,
			`alter table w105_probe force row level security`,
		},
	}
	for name, stmts := range mistakes {
		t.Run(name, func(t *testing.T) {
			tx, err := owner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, sql := range stmts {
				if _, err := tx.Exec(ctx, sql); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			bad, err := unprotected(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(bad, []string{"w105_probe"}) {
				t.Errorf("unprotected = %v, want [w105_probe]", bad)
			}
		})
	}
	t.Run("every exemption is still needed", func(t *testing.T) {
		// An allow-listed table that has RLS after all, or no longer exists,
		// should leave the list.
		var n int
		err := owner.QueryRow(ctx,
			`select count(*) from pg_class
			  where relnamespace = 'public'::regnamespace and relname = any($1) and not relrowsecurity`,
			rlsExempt).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		if n != len(rlsExempt) {
			t.Errorf("%d of the exempt tables %v exist without RLS, want all", n, rlsExempt)
		}
	})
}
