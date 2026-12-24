package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/store/db"
	"github.com/pixmania2/bahi/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// books is a tenant with one ledger, written through the real store, that
// has at least one row of everything the checks look at.
type books struct {
	t              *testing.T
	s              *store.Store
	tenant, ledger uuid.UUID
	accounts       map[string]uuid.UUID // by code
	keys           int

	// Entries, by what they are.
	sale, reversed, reversal, open, held, commit, dropped, void, trade uuid.UUID
}

func newBooks(t *testing.T) *books {
	t.Helper()
	ctx := context.Background()
	s, err := store.New(testdb.Pool(t, testdb.App), store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	b := &books{t: t, s: s, tenant: testdb.NewTenant(t), accounts: map[string]uuid.UUID{}}
	for _, a := range []money.Asset{{Code: "INR", Kind: "currency", Scale: 2}, {Code: "SHARE", Kind: "security"}} {
		if _, err := s.CreateAsset(ctx, b.setupKey(a.Code), a, into(new(db.Asset))); err != nil {
			t.Fatal(err)
		}
	}
	b.ledger = b.newLedger("Books")

	b.sale = b.post(ledger.KindPost, "2026-03-10", inr("1000", "2000", 1000)...)
	b.reversed = b.post(ledger.KindPost, "2026-03-11", inr("1000", "2000", 50)...)
	b.reversal = b.reverse(b.reversed, "2026-03-12")
	b.held = b.post(ledger.KindPending, "2026-03-13", inr("2000", "1000", 300)...)
	b.commit = b.resolve(b.held, true, "2026-03-14")
	b.dropped = b.post(ledger.KindPending, "2026-03-13", inr("2000", "1000", 200)...)
	b.close(b.ledger, "2026-03-31")
	b.void = b.resolve(b.dropped, false, "") // dated in the closed period, which is allowed
	b.open = b.post(ledger.KindPending, "2026-04-01", inr("2000", "1000", 100)...)
	b.trade = b.post(ledger.KindPost, "2026-04-02", append(inr("4000", "1000", 70),
		leg("5000", ledger.Debit, 7), leg("5100", ledger.Credit, 7))...)
	return b
}

// newLedger creates a ledger with the accounts 1000, 4000 and 2000 in INR,
// of which 2000 has limited debits, and 5000 and 5100 in SHARE.
func (b *books) newLedger(name string) uuid.UUID {
	b.t.Helper()
	var (
		l        store.NewLedger
		accounts []store.Account
	)
	if _, err := b.s.CreateLedger(context.Background(), b.setupKey(name), name, nil, into(&l)); err != nil {
		b.t.Fatal(err)
	}
	_, err := b.s.CreateAccounts(context.Background(), b.setupKey(name+" accounts"), l.ID, []ledger.AccountSpec{
		{Code: "1000", Name: "Bank", Type: "asset", Asset: "INR"},
		{Code: "2000", Name: "Wallet", Type: "liability", Asset: "INR", Flags: ledger.DebitsMustNotExceedCredits},
		{Code: "4000", Name: "Cost", Type: "expense", Asset: "INR"},
		{Code: "5000", Name: "Holding", Type: "asset", Asset: "SHARE"},
		{Code: "5100", Name: "Depository", Type: "liability", Asset: "SHARE"},
	}, into(&accounts))
	if err != nil {
		b.t.Fatal(err)
	}
	if name == "Books" {
		for _, a := range accounts {
			b.accounts[a.Code] = a.ID
		}
	}
	return l.ID
}

// into returns a renderer that keeps what was created in dst.
func into[T any](dst *T) store.Renderer[T] {
	return store.Renderer[T]{
		Created: func(created T) (store.Response, error) {
			*dst = created
			return store.Response{Status: 201, Body: []byte(`{}`)}, nil
		},
		Failure: func(error) (store.Response, bool) { return store.Response{}, false },
	}
}

func leg(code string, d ledger.Direction, amount int64) ledger.LineInput {
	return ledger.LineInput{AccountCode: code, Direction: d, AmountMinor: amount}
}

func inr(debit, credit string, amount int64) []ledger.LineInput {
	return []ledger.LineInput{leg(debit, ledger.Debit, amount), leg(credit, ledger.Credit, amount)}
}

func date(s string) ledger.Date {
	d, _ := ledger.ParseDate(s)
	return d
}

func (b *books) key() store.Idempotency {
	b.keys++
	return store.Idempotency{Tenant: b.tenant, Key: fmt.Sprintf("key-%d", b.keys)}
}

// setupKey is the key for creating what name says. It is apart from key, so
// that key-1 belongs to the first entry.
func (b *books) setupKey(name string) store.Idempotency {
	return store.Idempotency{Tenant: b.tenant, Key: "setup " + name}
}

// id runs a mutation and returns the id of the entry it created.
func (b *books) id(do func(store.Idempotency, store.EntryRenderer) (store.Response, error)) uuid.UUID {
	b.t.Helper()
	var id uuid.UUID
	_, err := do(b.key(), store.EntryRenderer{
		Created: func(e store.Entry) (store.Response, error) {
			id = uuid.UUID(e.ID)
			return store.Response{Status: 201, Body: []byte(`{}`)}, nil
		},
		Failure: func(error) (store.Response, bool) { return store.Response{}, false },
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return id
}

func (b *books) post(kind ledger.Kind, on string, lines ...ledger.LineInput) uuid.UUID {
	b.t.Helper()
	return b.id(func(m store.Idempotency, r store.EntryRenderer) (store.Response, error) {
		return b.s.PostEntry(context.Background(), m, store.PostInput{CreatedBy: "test", Entry: ledger.EntryInput{
			LedgerID: ledger.LedgerID(b.ledger), Kind: kind, EffectiveDate: date(on), Description: "Test", Lines: lines,
		}}, r)
	})
}

func (b *books) resolve(pending uuid.UUID, commit bool, on string) uuid.UUID {
	b.t.Helper()
	return b.id(func(m store.Idempotency, r store.EntryRenderer) (store.Response, error) {
		in := store.ResolveInput{Pending: pending, EffectiveDate: date(on), CreatedBy: "test"}
		if commit {
			return b.s.CommitEntry(context.Background(), m, in, r)
		}
		return b.s.VoidEntry(context.Background(), m, in, r)
	})
}

func (b *books) reverse(original uuid.UUID, on string) uuid.UUID {
	b.t.Helper()
	return b.id(func(m store.Idempotency, r store.EntryRenderer) (store.Response, error) {
		return b.s.ReverseEntry(context.Background(), m,
			store.ReverseInput{Original: original, EffectiveDate: date(on), CreatedBy: "test"}, r)
	})
}

func (b *books) close(ledgerID uuid.UUID, through string) {
	b.t.Helper()
	_, err := b.s.ClosePeriod(context.Background(), b.key(),
		store.CloseInput{LedgerID: ledgerID, ClosedThrough: date(through), ClosedBy: "test"},
		store.CloseRenderer{
			Closed: func(store.PeriodClose) (store.Response, error) {
				return store.Response{Status: 201, Body: []byte(`{}`)}, nil
			},
			Failure: func(error) (store.Response, bool) { return store.Response{}, false },
		})
	if err != nil {
		b.t.Fatal(err)
	}
}

func TestCleanLedger(t *testing.T) {
	b := newBooks(t)
	r, err := Run(context.Background(), testdb.Pool(t, testdb.Verify), b.tenant)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Clean || r.Entries != 9 || len(r.Checks) != len(checks) {
		t.Errorf("report = %+v", r)
	}
}

// Purging the idempotency keys (`bahi purge`) breaks no invariant.
func TestCleanAfterPurge(t *testing.T) {
	b := newBooks(t)
	ctx := context.Background()
	aged, err := testdb.Pool(t, testdb.Superuser).Exec(ctx, `update idempotency_keys
		set created_at = created_at - interval '8 days', lease_until = lease_until - interval '8 days'
		where tenant_id = $1`, b.tenant)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, testdb.URL(t, testdb.Maint))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if n, err := store.PurgeKeys(ctx, conn); err != nil || n == 0 || n != aged.RowsAffected() {
		t.Fatalf("purged %d keys, %v; want %d", n, err, aged.RowsAffected())
	}
	r, err := Run(ctx, testdb.Pool(t, testdb.Verify), b.tenant)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Clean || r.Entries != 9 {
		t.Errorf("report = %+v", r)
	}
}

// Each case damages the ledger in one way and names every check that must
// report it. No other check may fail.
//
// The damage is done as the superuser, with triggers and foreign keys off
// (session_replication_role = replica) and, where needed, a constraint
// dropped. It is all in one transaction that is rolled back, so the next
// case starts from the undamaged ledger.
func TestDetectsDamage(t *testing.T) {
	b := newBooks(t)
	other := b.newLedger("Other")
	otherBank := func(tx pgx.Tx) (id uuid.UUID) {
		if err := tx.QueryRow(context.Background(), `select id from accounts where ledger_id = $1 and code = '1000'`, other).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	entry := func(id uuid.UUID) string { return "entry " + id.String() }
	account := func(code string) string { return "account " + b.accounts[code].String() }
	books := "ledger " + b.ledger.String()

	// copyEntry adds an entry like original, with other values in some of
	// its columns, and an event, but no lines.
	copyEntry := `with e as (
		insert into entries (id, tenant_id, ledger_id, kind, effective_date, resolves_entry_id, reverses_entry_id, content_hash, created_at, created_by)
		select gen_random_uuid(), tenant_id, ledger_id, kind, effective_date, resolves_entry_id, reverses_entry_id, content_hash, clock_timestamp(), created_by
		  from entries where id = $1 returning *)
		insert into outbox (event_id, tenant_id, topic, partition_key, type, subject, payload)
		select gen_random_uuid(), e.tenant_id, o.topic, o.partition_key, o.type, e.id::text, o.payload
		  from e join outbox o on o.subject = $1::text`

	type stmt struct {
		sql  string
		args []any
	}
	q := func(sql string, args ...any) stmt { return stmt{sql, args} }
	tests := []struct {
		name    string
		damage  []stmt
		subject string // reported by the first check in want
		want    []int
	}{
		{"line amount changed", []stmt{
			q(`update entry_lines set amount_minor = 999 where entry_id = $1 and line_no = 1`, b.sale)},
			entry(b.sale), []int{1, 3, 8}},
		{"entry balances only across assets", []stmt{
			q(`update entry_lines set asset_code = 'SHARE' where entry_id = $1 and line_no = 1`, b.sale)},
			entry(b.sale), []int{1, 8}},
		{"lines deleted", []stmt{
			q(`delete from entry_lines where entry_id = $1`, b.sale)},
			entry(b.sale), []int{1, 3, 8}},
		{"void with lines", []stmt{
			q(`insert into entry_lines select tenant_id, $1, line_no, account_id, asset_code, direction, amount_minor, 'P', '2026-03-13'
			     from entry_lines where entry_id = $2`, b.void, b.dropped)},
			entry(b.void), []int{1, 8}},
		{"account of another ledger", []stmt{
			q(`update entry_lines set account_id = $2 where entry_id = $1 and line_no = 1`, b.sale, otherBank)},
			entry(b.sale), []int{1, 3, 8}},
		{"account deleted", []stmt{
			q(`delete from account_balances where account_id = $1`, b.accounts["5000"]),
			q(`delete from accounts where id = $1`, b.accounts["5000"])},
			entry(b.trade), []int{1, 2}},
		{"one posted total", []stmt{
			q(`update account_balances set debits_posted = debits_posted + 1 where account_id = $1`, b.accounts["1000"])},
			books, []int{2, 3}},
		{"one pending total", []stmt{
			q(`update account_balances set credits_pending = credits_pending - 1 where account_id = $1`, b.accounts["1000"])},
			books, []int{2, 3}},
		{"two totals that still balance", []stmt{
			q(`update account_balances set debits_posted = debits_posted + 1 where account_id = $1`, b.accounts["1000"]),
			q(`update account_balances set credits_posted = credits_posted + 1 where account_id = $1`, b.accounts["4000"])},
			account("1000"), []int{3}},
		{"balance row missing", []stmt{
			q(`delete from account_balances where account_id = any($1)`, []uuid.UUID{b.accounts["5000"], b.accounts["5100"]})},
			account("5000"), []int{3}},
		{"debit limit exceeded", []stmt{
			q(`alter table account_balances drop constraint account_balances_limit_debits`),
			q(`update account_balances set debits_pending = debits_pending + 9223372036854775000 where account_id = $1`, b.accounts["2000"])},
			account("2000"), []int{4, 2, 3}},
		{"credit limit exceeded", []stmt{
			q(`update accounts set flags = 2 where id = $1`, b.accounts["5100"]),
			q(`alter table account_balances drop constraint account_balances_limit_credits`),
			q(`update account_balances set limit_credits = true where account_id = $1`, b.accounts["5100"])},
			account("5100"), []int{4}},
		{"limit switched off on the balance row", []stmt{
			q(`update account_balances set limit_debits = false where account_id = $1`, b.accounts["2000"])},
			account("2000"), []int{4}},
		{"resolved twice", []stmt{
			q(`drop index entries_resolved_once`),
			q(copyEntry, b.void)},
			entry(b.dropped), []int{5, 8}},
		{"void moved to another date", []stmt{
			q(`update entries set effective_date = '2026-04-05' where id = $1`, b.void)},
			entry(b.void), []int{5, 8}},
		{"commit resolves a post", []stmt{
			q(`update entries set resolves_entry_id = $2 where id = $1`, b.commit, b.sale)},
			entry(b.commit), []int{5, 3, 8}},
		{"pending entry deleted", []stmt{
			q(`delete from entry_lines where entry_id = $1`, b.held),
			q(`delete from entries where id = $1`, b.held)},
			entry(b.commit), []int{5, 6, 12}},
		{"commit with other amounts", []stmt{
			q(`update entry_lines set amount_minor = 250 where entry_id = $1`, b.commit)},
			entry(b.commit), []int{5, 3, 8}},
		{"commit without one of the lines", []stmt{
			q(`delete from entry_lines where entry_id = $1 and line_no = 2`, b.commit)},
			entry(b.commit), []int{5, 1, 3, 8}},
		{"key names a missing entry", []stmt{
			q(`update idempotency_keys set entry_id = gen_random_uuid() where tenant_id = $1 and entry_id = $2`, b.tenant, b.sale)},
			"idempotency key 'key-1'", []int{6}},
		{"one entry under two keys", []stmt{
			q(`update idempotency_keys set entry_id = $2 where tenant_id = $1 and entry_id = $3`, b.tenant, b.sale, b.open)},
			entry(b.sale), []int{6}},
		{"posted into a closed period", []stmt{
			q(`update entries set created_at = clock_timestamp() where id = $1`, b.sale)},
			entry(b.sale), []int{7}},
		{"reserved into a closed period", []stmt{
			q(`update entries set created_at = clock_timestamp() where id = $1`, b.held)},
			entry(b.held), []int{7}},
		{"description changed", []stmt{
			q(`update entries set description = 'Other' where id = $1`, b.sale)},
			entry(b.sale), []int{8}},
		{"line in the wrong book", []stmt{
			q(`update entry_lines set book = 'N' where entry_id = $1 and line_no = 1`, b.sale)},
			entry(b.sale), []int{8}},
		{"line with another date", []stmt{
			q(`update entry_lines set effective_date = '2026-01-01' where entry_id = $1 and line_no = 1`, b.sale)},
			entry(b.sale), []int{8}},
		{"date that Go cannot read", []stmt{
			q(`update entries set effective_date = 'infinity' where id = $1`, b.open),
			q(`update entry_lines set effective_date = 'infinity' where entry_id = $1`, b.open)},
			entry(b.open), []int{8}},
		{"negative total", []stmt{
			q(`alter table account_balances drop constraint account_balances_debits_posted_check`),
			q(`update account_balances set debits_posted = -1 where account_id = $1`, b.accounts["5100"])},
			account("5100"), []int{11, 2, 3}},
		{"entry deleted", []stmt{
			q(`delete from idempotency_keys where entry_id = $1`, b.open),
			q(`delete from entry_lines where entry_id = $1`, b.open),
			q(`delete from entries where id = $1`, b.open)},
			entry(b.open), []int{12, 3}},
		{"event missing", []stmt{
			q(`delete from outbox where subject = $1`, b.sale.String())},
			entry(b.sale), []int{12}},
		{"event twice", []stmt{
			q(`insert into outbox (event_id, tenant_id, topic, partition_key, type, subject, payload)
			   select gen_random_uuid(), tenant_id, topic, partition_key, type, subject, payload from outbox where subject = $1`, b.sale.String())},
			entry(b.sale), []int{12}},
		{"event of the wrong type", []stmt{
			q(`update outbox set type = 'ledger.entry.voided.v1' where subject = $1`, b.sale.String())},
			entry(b.sale), []int{12}},
		{"event of an unknown type", []stmt{
			q(`update outbox set type = 'ledger.other.v1' where subject = $1`, b.sale.String())},
			entry(b.sale), []int{12}},
		{"close without event", []stmt{
			q(`delete from outbox where subject = $1`, b.ledger.String())},
			books, []int{12}},
		{"close deleted", []stmt{
			q(`delete from period_closes where ledger_id = $1`, b.ledger)},
			books, []int{12}},
		{"reversed twice", []stmt{
			q(`drop index entries_reversed_once`),
			q(copyEntry, b.reversal)},
			entry(b.reversed), []int{14, 1, 7, 8}},
		{"reversal of a reversal", []stmt{
			q(`update entries set reverses_entry_id = $2 where id = $1`, b.trade, b.reversal)},
			entry(b.trade), []int{14, 8}},
		{"reversal of a pending entry", []stmt{
			q(`update entries set reverses_entry_id = $2 where id = $1`, b.reversal, b.open)},
			entry(b.reversal), []int{14, 8}},
		{"reversal with directions not flipped", []stmt{
			q(`update entry_lines set direction = case direction when 'D' then 'C' else 'D' end where entry_id = $1`, b.reversal)},
			entry(b.reversal), []int{14, 3, 8}},
		{"reversal in another ledger", []stmt{
			q(`update entries set ledger_id = $2 where id = $1`, b.reversal, other)},
			entry(b.reversal), []int{14, 1, 8}},
	}

	covered := map[int]bool{}
	for _, tt := range tests {
		covered[tt.want[0]] = true
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			tx, err := testdb.Pool(t, testdb.Superuser).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				t.Fatal(err)
			}
			for _, d := range tt.damage {
				for i, a := range d.args {
					if lookup, ok := a.(func(pgx.Tx) uuid.UUID); ok {
						d.args[i] = lookup(tx)
					}
				}
				tag, err := tx.Exec(ctx, d.sql, d.args...)
				if err != nil {
					t.Fatalf("%s: %v", d.sql, err)
				}
				if !strings.HasPrefix(d.sql, "alter") && !strings.HasPrefix(d.sql, "drop") && tag.RowsAffected() == 0 {
					t.Fatalf("%s: changed nothing", d.sql)
				}
			}

			r, err := run(ctx, tx, b.tenant)
			if err != nil {
				t.Fatal(err)
			}
			var failed []int
			for _, c := range r.Checks {
				if c.Violations == 0 {
					continue
				}
				failed = append(failed, c.Invariant)
				if c.Invariant == tt.want[0] && !slices.ContainsFunc(c.Rows, func(v Violation) bool {
					return v.Subject == tt.subject && v.Tenant == b.tenant && v.Detail != ""
				}) {
					t.Errorf("check %d does not name %s: %+v", c.Invariant, tt.subject, c.Rows)
				}
			}
			want := slices.Sorted(slices.Values(tt.want))
			if r.Clean || !slices.Equal(failed, want) {
				t.Errorf("clean %v, failed checks %v, want %v: %+v", r.Clean, failed, want, r.Checks)
			}
		})
	}
	for _, c := range checks {
		if !covered[c.invariant] {
			t.Errorf("no case is aimed at check %d", c.invariant)
		}
	}
}

// A report counts every violation and lists the first MaxRows.
func TestLimitsRows(t *testing.T) {
	b := newBooks(t)
	for range MaxRows {
		b.post(ledger.KindPost, "2026-04-02", inr("1000", "4000", 1)...)
	}
	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.Superuser).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`update entries set description = 'Other' where tenant_id = $1`, // found in Go
		`delete from outbox where tenant_id = $1`,                       // found in SQL
	} {
		if _, err := tx.Exec(ctx, sql, b.tenant); err != nil {
			t.Fatal(err)
		}
	}
	r, err := run(ctx, tx, b.tenant)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range r.Checks {
		want := map[int]int{8: MaxRows + 9, 12: MaxRows + 9 + 1}[c.Invariant] // the close has an event too
		if c.Violations != want || len(c.Rows) != min(want, MaxRows) {
			t.Errorf("check %d: %d violations, %d rows; want %d", c.Invariant, c.Violations, len(c.Rows), want)
		}
	}
}

// Damage in one tenant is found in a run over all tenants and does not show
// up in a run for another tenant.
func TestTenantFilter(t *testing.T) {
	damaged, healthy := newBooks(t), newBooks(t)
	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.Superuser).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `update account_balances set debits_posted = debits_posted + 1 where account_id = $1`,
		damaged.accounts["1000"]); err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[uuid.UUID]bool{healthy.tenant: true, damaged.tenant: false, uuid.Nil: false} {
		if r, err := run(ctx, tx, tenant); err != nil || r.Clean != want {
			t.Errorf("tenant %s: clean %v, %v; want %v", tenant, r.Clean, err, want)
		}
	}
}

// With one tenant given, every table that has a usable index is read through
// it, and no join is a nested loop. The outbox has no such index and is read in
// full (see oneTenant).
//
// The test looks at the query plans. The tables are small here, and
// PostgreSQL would rather read a small table in full, so that is switched off.
func TestReadsOneTenant(t *testing.T) {
	b := newBooks(t)
	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.Verify).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// This run is here for the settings it leaves in the transaction.
	if _, err := run(ctx, tx, b.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}

	type node struct {
		Type        string `json:"Node Type"`
		Relation    string `json:"Relation Name"`
		IndexCond   string `json:"Index Cond"`
		RecheckCond string `json:"Recheck Cond"` // of a bitmap scan
		Filter      string
		Plans       []node
	}
	with, args := scope(b.tenant)
	for _, c := range checks {
		sql, err := queries.ReadFile(fmt.Sprintf("queries/%02d.sql", c.invariant))
		if err != nil {
			t.Fatal(err)
		}
		statements := []string{string(sql)}
		if c.invariant == 8 {
			statements = append(statements, hashRows)
		}
		for _, sql := range statements {
			var plan []struct{ Plan node }
			if err := tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+with+"SELECT * FROM ("+sql+") AS q", args...).Scan(&plan); err != nil {
				t.Fatalf("check %d: %v", c.invariant, err)
			}
			scans := 0
			var walk func(node)
			walk = func(n node) {
				for _, child := range n.Plans {
					walk(child)
				}
				if n.Type == "Nested Loop" {
					t.Errorf("check %d joins with a nested loop", c.invariant)
				}
				if n.Relation == "" {
					return
				}
				scans++
				ok := n.IndexCond != "" || n.RecheckCond != ""
				if n.Relation == "outbox" || n.Relation == "period_closes" { // one row per close
					ok = ok || strings.Contains(n.Filter, "tenant_id")
				}
				if !ok {
					t.Errorf("check %d reads %s of every tenant: %+v", c.invariant, n.Relation, n)
				}
			}
			walk(plan[0].Plan)
			if scans == 0 {
				t.Errorf("check %d: no table in the plan", c.invariant)
			}
		}
	}
}

// A run that could not see the data must not report a clean ledger.
func TestRefusesToRunBlind(t *testing.T) {
	ctx := context.Background()
	if _, err := Run(ctx, testdb.Pool(t, testdb.Verify), uuid.New()); !errors.Is(err, ErrUnknownTenant) {
		t.Errorf("unknown tenant: %v", err)
	}
	if _, err := Run(ctx, testdb.Pool(t, testdb.App), uuid.Nil); !errors.Is(err, ErrRowSecurity) {
		t.Errorf("as bahi_app: %v", err)
	}
}

// Run sees one snapshot, so postings that commit while it runs do not look
// like violations.
func TestWhilePosting(t *testing.T) {
	b := newBooks(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				m := store.Idempotency{Tenant: b.tenant, Key: fmt.Sprintf("load-%d-%d", n, i)}
				_, err := b.s.PostEntry(context.Background(), m, store.PostInput{CreatedBy: "test", Entry: ledger.EntryInput{
					LedgerID: ledger.LedgerID(b.ledger), Kind: ledger.KindPost, EffectiveDate: date("2026-04-02"),
					Lines: inr("1000", "4000", 1),
				}}, store.EntryRenderer{
					Created: func(store.Entry) (store.Response, error) { return store.Response{Status: 201, Body: []byte(`{}`)}, nil },
					Failure: func(error) (store.Response, bool) { return store.Response{}, false },
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	first, last := 0, 0
	for i := range 15 {
		r, err := Run(context.Background(), testdb.Pool(t, testdb.Verify), b.tenant)
		if err != nil || !r.Clean {
			t.Errorf("run %d: %v, %+v", i, err, r)
			break
		}
		if i == 0 {
			first = r.Entries
		}
		last = r.Entries
	}
	close(stop)
	wg.Wait()
	if last <= first {
		t.Errorf("no entry was posted between the runs (%d, %d)", first, last)
	}
}

// The first line of each query states its invariant in the owner's words.
// This test fails when design §9 is reworded and the query is not.
func TestQueriesStateTheInvariant(t *testing.T) {
	design, err := os.ReadFile("../../docs/design.md")
	if err != nil {
		t.Fatal(err)
	}
	files, err := queries.ReadDir("queries")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(checks) {
		t.Errorf("%d query files for %d checks", len(files), len(checks))
	}
	for _, c := range checks {
		sql, err := queries.ReadFile(fmt.Sprintf("queries/%02d.sql", c.invariant))
		if err != nil {
			t.Error(err)
			continue
		}
		comment, _, _ := strings.Cut(string(sql), "\n")
		wording, ok := strings.CutPrefix(comment, fmt.Sprintf("-- %d. %s. ", c.invariant, c.name))
		if !ok || !strings.Contains(string(design), fmt.Sprintf("| %d | **%s.** %s |", c.invariant, c.name, wording)) {
			t.Errorf("queries/%02d.sql does not start with the wording of design §9: %s", c.invariant, comment)
		}
	}
}
