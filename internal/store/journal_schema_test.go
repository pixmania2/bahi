package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	contract "github.com/pixmania2/bahi/api"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W2-04 acceptance tests: the journal schema (migrations/00004_journal.sql).
// They run SQL directly as bahi_app, because the Go code that writes entries
// arrives in W3-01.

// restrictViolation is the SQLSTATE of the append-only and seal triggers.
const restrictViolation = "23001"

// testDate is the effective date of test entries unless a test sets another.
const testDate = "2026-03-15"

// testEntry is one entries row. The zero value of an optional field means NULL.
type testEntry struct {
	id, ledger         uuid.UUID
	kind               string
	resolves, reverses uuid.UUID
	extSystem, extID   string
}

// testLine is one entry_lines row; its line number is its position.
type testLine struct {
	account   uuid.UUID
	asset     string
	direction string
	amount    int64
	book      string
}

// nullID turns the zero id into SQL NULL.
func nullID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func insertEntry(ctx context.Context, tx pgx.Tx, tenant uuid.UUID, e testEntry) error {
	_, err := tx.Exec(ctx,
		`insert into entries (id, tenant_id, ledger_id, kind, effective_date, resolves_entry_id,
		                      reverses_entry_id, external_system, external_id,
		                      content_hash, created_at, created_by)
		 values ($1, $2, $3, $4, $5::text::date, $6, $7, nullif($8, ''), nullif($9, ''),
		         sha256('test'), clock_timestamp(), 'test')`,
		e.id, tenant, e.ledger, e.kind, testDate, nullID(e.resolves), nullID(e.reverses), e.extSystem, e.extID)
	return err
}

func insertLine(ctx context.Context, tx pgx.Tx, tenant, entry uuid.UUID, lineNo int, l testLine) error {
	_, err := tx.Exec(ctx,
		`insert into entry_lines (tenant_id, entry_id, line_no, account_id, asset_code,
		                          direction, amount_minor, book, effective_date)
		 values ($1, $2, $3, $4, $5, $6, $7, $8, $9::text::date)`,
		tenant, entry, lineNo, l.account, l.asset, l.direction, l.amount, l.book, testDate)
	return err
}

// writeEntry inserts e and its lines in one transaction as bahi_app. It
// returns the error of the inserts and the error of the commit separately,
// because the point of the balance trigger is that it fires at commit.
func writeEntry(t *testing.T, tenant uuid.UUID, e testEntry, lines ...testLine) (insertErr, commitErr error) {
	t.Helper()
	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.App).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, tenant.String()); err != nil {
		t.Fatal(err)
	}
	if err := insertEntry(ctx, tx, tenant, e); err != nil {
		return err, nil
	}
	for i, l := range lines {
		if err := insertLine(ctx, tx, tenant, e.id, i+1, l); err != nil {
			return err, nil
		}
	}
	return nil, tx.Commit(ctx)
}

// mustWriteEntry is writeEntry for setup steps that must succeed.
func mustWriteEntry(t *testing.T, tenant uuid.UUID, e testEntry, lines ...testLine) {
	t.Helper()
	insertErr, commitErr := writeEntry(t, tenant, e, lines...)
	if err := errors.Join(insertErr, commitErr); err != nil {
		t.Fatalf("write %s entry: %v", e.kind, err)
	}
}

// wantConstraint fails the test unless err is a PostgreSQL error with this
// SQLSTATE and constraint name.
func wantConstraint(t *testing.T, err error, code, constraint string) {
	t.Helper()
	wantCode(t, err, code)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName != constraint {
		t.Errorf("constraint = %q (%s), want %q", pgErr.ConstraintName, pgErr.Message, constraint)
	}
}

// journalFixture is a tenant with one ledger, two INR accounts and two
// accounts in a security.
type journalFixture struct {
	tenant, ledger     uuid.UUID
	bank, sales        uuid.UUID // INR
	holding, custodian uuid.UUID // security SHARE
}

func newJournalFixture(t *testing.T) journalFixture {
	t.Helper()
	base := newFixture(t, false)
	f := journalFixture{
		tenant: base.tenant, ledger: base.ledger, bank: base.account,
		sales: newID(t), holding: newID(t), custodian: newID(t),
	}
	mustExecAs(t, f.tenant,
		`insert into assets (tenant_id, code, kind, scale) values ($1, 'SHARE', 'security', 0)`, f.tenant)
	mustExecAs(t, f.tenant,
		`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type)
		 values ($1, $4, $5, '4000', 'Sales', 'INR', 'income'),
		        ($2, $4, $5, '1500', 'Holding', 'SHARE', 'asset'),
		        ($3, $4, $5, '2500', 'Custodian', 'SHARE', 'liability')`,
		f.sales, f.holding, f.custodian, f.tenant, f.ledger)
	return f
}

// inr returns a balanced pair of INR lines in the given book.
func (f journalFixture) inr(amount int64, book string) []testLine {
	return []testLine{
		{f.bank, "INR", "D", amount, book},
		{f.sales, "INR", "C", amount, book},
	}
}

func (f journalFixture) entry(t *testing.T, kind string) testEntry {
	t.Helper()
	return testEntry{id: newID(t), ledger: f.ledger, kind: kind}
}

// Acceptance: the balance trigger. A nil constraint means the entry commits;
// otherwise every insert succeeds and the COMMIT fails.
func TestEntryLinesCheckedAtCommit(t *testing.T) {
	f := newJournalFixture(t)

	cases := []struct {
		name       string
		kind       string
		lines      []testLine
		constraint string // "" = commits
	}{
		{"balanced post", "post", f.inr(100, "P"), ""},
		{"balanced pending", "pending", f.inr(100, "N"), ""},
		{"two assets, each balanced", "post", append(f.inr(100, "P"),
			testLine{f.holding, "SHARE", "D", 5, "P"}, testLine{f.custodian, "SHARE", "C", 5, "P"}), ""},
		{"three lines", "post", []testLine{
			{f.bank, "INR", "D", 60, "P"}, {f.bank, "INR", "D", 40, "P"}, {f.sales, "INR", "C", 100, "P"},
		}, ""},
		{"sums beyond int64", "post", []testLine{
			{f.bank, "INR", "D", 1<<63 - 1, "P"}, {f.bank, "INR", "D", 1<<63 - 1, "P"},
			{f.sales, "INR", "C", 1<<63 - 1, "P"}, {f.sales, "INR", "C", 1<<63 - 1, "P"},
		}, ""},
		{"debits 100, credits 90", "post", []testLine{
			{f.bank, "INR", "D", 100, "P"}, {f.sales, "INR", "C", 90, "P"},
		}, "entries_balanced"},
		{"unbalanced pending", "pending", []testLine{
			{f.bank, "INR", "D", 100, "N"}, {f.sales, "INR", "C", 90, "N"},
		}, "entries_balanced"},
		{"two debits, no credit", "post", []testLine{
			{f.bank, "INR", "D", 100, "P"}, {f.sales, "INR", "D", 100, "P"},
		}, "entries_balanced"},
		{"INR debit against SHARE credit", "post", []testLine{
			{f.bank, "INR", "D", 100, "P"}, {f.custodian, "SHARE", "C", 100, "P"},
		}, "entries_balanced"},
		{"no lines", "post", nil, "entries_min_lines"},
		{"one line", "post", f.inr(100, "P")[:1], "entries_min_lines"},
		{"pending with posted lines", "pending", f.inr(100, "P"), "entries_line_book"},
		{"post with pending lines", "post", f.inr(100, "N"), "entries_line_book"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			insertErr, commitErr := writeEntry(t, f.tenant, f.entry(t, c.kind), c.lines...)
			if insertErr != nil {
				t.Fatalf("insert failed before commit: %v", insertErr)
			}
			if c.constraint != "" {
				wantConstraint(t, commitErr, checkViolation, c.constraint)
			} else if commitErr != nil {
				t.Fatal(commitErr)
			}
		})
	}
}

// Acceptance: a zero (or negative) amount fails at once, on the line itself.
func TestLineAmountPositive(t *testing.T) {
	f := newJournalFixture(t)
	for _, amount := range []int64{0, -100} {
		insertErr, _ := writeEntry(t, f.tenant, f.entry(t, "post"), f.inr(amount, "P")...)
		wantCode(t, insertErr, checkViolation)
	}
}

// Acceptance: commit and void. Each resolves a pending entry at most once,
// never both ways; a void has no lines and a commit has posted lines.
func TestResolutions(t *testing.T) {
	f := newJournalFixture(t)
	resolve := func(kind string, target uuid.UUID) testEntry {
		e := f.entry(t, kind)
		e.resolves = target
		return e
	}
	newPending := func() uuid.UUID {
		p := f.entry(t, "pending")
		mustWriteEntry(t, f.tenant, p, f.inr(100, "N")...)
		return p.id
	}

	t.Run("void with a line", func(t *testing.T) {
		insertErr, commitErr := writeEntry(t, f.tenant, resolve("void", newPending()), f.inr(100, "P")[:1]...)
		if insertErr != nil {
			t.Fatal(insertErr)
		}
		wantConstraint(t, commitErr, checkViolation, "entries_void_no_lines")
	})
	t.Run("commit with pending lines", func(t *testing.T) {
		insertErr, commitErr := writeEntry(t, f.tenant, resolve("commit", newPending()), f.inr(100, "N")...)
		if insertErr != nil {
			t.Fatal(insertErr)
		}
		wantConstraint(t, commitErr, checkViolation, "entries_line_book")
	})
	t.Run("commit twice", func(t *testing.T) {
		p := newPending()
		mustWriteEntry(t, f.tenant, resolve("commit", p), f.inr(100, "P")...)
		insertErr, _ := writeEntry(t, f.tenant, resolve("commit", p), f.inr(100, "P")...)
		wantConstraint(t, insertErr, uniqueViolation, "entries_resolved_once")
	})
	t.Run("void then commit", func(t *testing.T) {
		p := newPending()
		mustWriteEntry(t, f.tenant, resolve("void", p))
		insertErr, _ := writeEntry(t, f.tenant, resolve("commit", p), f.inr(100, "P")...)
		wantConstraint(t, insertErr, uniqueViolation, "entries_resolved_once")
	})
	t.Run("reversed twice", func(t *testing.T) {
		original := f.entry(t, "post")
		mustWriteEntry(t, f.tenant, original, f.inr(100, "P")...)
		first, second := f.entry(t, "post"), f.entry(t, "post")
		first.reverses, second.reverses = original.id, original.id
		mustWriteEntry(t, f.tenant, first, f.inr(100, "P")...)
		insertErr, _ := writeEntry(t, f.tenant, second, f.inr(100, "P")...)
		wantConstraint(t, insertErr, uniqueViolation, "entries_reversed_once")
	})
}

// The CHECK constraints on entries: which kinds may carry which links, and
// a complete external reference.
func TestEntryChecks(t *testing.T) {
	f := newJournalFixture(t)
	target := f.entry(t, "pending")
	mustWriteEntry(t, f.tenant, target, f.inr(100, "N")...)

	cases := []struct {
		name       string
		entry      testEntry
		constraint string
	}{
		{"unknown kind", testEntry{kind: "draft"}, "entries_kind_check"},
		{"commit without a target", testEntry{kind: "commit"}, "entries_resolves_kind"},
		{"void without a target", testEntry{kind: "void"}, "entries_resolves_kind"},
		{"post that resolves", testEntry{kind: "post", resolves: target.id}, "entries_resolves_kind"},
		{"pending that resolves", testEntry{kind: "pending", resolves: target.id}, "entries_resolves_kind"},
		{"pending that reverses", testEntry{kind: "pending", reverses: target.id}, "entries_reverses_kind"},
		{"commit that reverses", testEntry{kind: "commit", resolves: target.id, reverses: target.id}, "entries_reverses_kind"},
		{"external id without system", testEntry{kind: "post", extID: "inv-1"}, "entries_external_ref_complete"},
		{"external system without id", testEntry{kind: "post", extSystem: "munshi"}, "entries_external_ref_complete"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.entry.id, c.entry.ledger = newID(t), f.ledger
			insertErr, _ := writeEntry(t, f.tenant, c.entry)
			wantConstraint(t, insertErr, checkViolation, c.constraint)
		})
	}
}

// An external reference is unique within a ledger, and only there.
func TestExternalRefUniquePerLedger(t *testing.T) {
	f, other := newJournalFixture(t), newJournalFixture(t)
	withRef := func(f journalFixture) testEntry {
		e := f.entry(t, "post")
		e.extSystem, e.extID = "munshi", "inv-0042"
		return e
	}
	mustWriteEntry(t, f.tenant, withRef(f), f.inr(100, "P")...)
	insertErr, _ := writeEntry(t, f.tenant, withRef(f), f.inr(100, "P")...)
	wantConstraint(t, insertErr, uniqueViolation, "entries_external_ref")
	mustWriteEntry(t, other.tenant, withRef(other), other.inr(100, "P")...)
}

// Acceptance: the journal is append-only, in two layers. The application role
// has no grant; the owner, who has every right on its own tables, is stopped
// by the trigger, with or without a tenant set.
func TestJournalAppendOnly(t *testing.T) {
	f := newJournalFixture(t)
	mustWriteEntry(t, f.tenant, f.entry(t, "post"), f.inr(100, "P")...)
	ctx := context.Background()

	for _, sql := range []string{
		`update entries set description = 'edited'`,
		`delete from entries`,
		`truncate entries cascade`,
		`update entry_lines set amount_minor = 1`,
		`delete from entry_lines`,
		`truncate entry_lines`,
	} {
		t.Run("app: "+sql, func(t *testing.T) {
			wantCode(t, execAs(t, f.tenant, sql), permissionDenied)
		})
		for name, tenant := range map[string]string{"with tenant": f.tenant.String(), "no tenant": ""} {
			t.Run("owner "+name+": "+sql, func(t *testing.T) {
				tx, err := testdb.Pool(t, testdb.Owner).Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, tenant); err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(ctx, sql)
				wantCode(t, err, restrictViolation)
			})
		}
	}
}

// Acceptance: the close watermark only moves forward, per ledger.
func TestPeriodClosesForward(t *testing.T) {
	f := newJournalFixture(t)
	second := newID(t)
	mustExecAs(t, f.tenant, `insert into ledgers (id, tenant_id, name) values ($1, $2, 'second')`, second, f.tenant)
	closeLedger := func(ledger uuid.UUID, through string) error {
		return execAs(t, f.tenant,
			`insert into period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
			 values ($1, $2, $3::text::date, clock_timestamp(), 'test')`, f.tenant, ledger, through)
	}

	if err := closeLedger(f.ledger, "2026-03-31"); err != nil {
		t.Fatalf("first close: %v", err)
	}
	wantConstraint(t, closeLedger(f.ledger, "2026-02-28"), checkViolation, "period_closes_forward")
	wantConstraint(t, closeLedger(f.ledger, "2026-03-31"), checkViolation, "period_closes_forward")
	if err := closeLedger(f.ledger, "2026-04-30"); err != nil {
		t.Fatalf("later close: %v", err)
	}
	if err := closeLedger(second, "2026-02-28"); err != nil {
		t.Fatalf("another ledger's close: %v", err)
	}
}

const insertOutbox = `insert into outbox (event_id, tenant_id, topic, partition_key, type, subject, payload)
	values ($1, $2, 'ledger.entries.v1', 'k', 'ledger.entry.posted.v1', 's', $3)`

// exampleEvent returns the contract's example. testdb checks every outbox
// row, so a row written by hand needs a valid event.
func exampleEvent(t *testing.T) []byte {
	t.Helper()
	event, err := contract.Files.ReadFile("examples/entry-posted.event.json")
	if err != nil {
		t.Fatal(err)
	}
	return event
}

// Acceptance: the application can insert into the outbox but not read it.
func TestOutboxInsertOnly(t *testing.T) {
	f := newFixture(t, false)
	mustExecAs(t, f.tenant, insertOutbox, newID(t), f.tenant, exampleEvent(t))
	wantCode(t, execAs(t, f.tenant, `select * from outbox`), permissionDenied)
}

// An idempotency key is claimed, then completed with a response. A completed
// key without a response could not be replayed, so it is refused.
func TestIdempotencyKeyStates(t *testing.T) {
	f := newFixture(t, false)
	mustExecAs(t, f.tenant,
		`insert into idempotency_keys (tenant_id, key, request_hash, status, lease_token, lease_until)
		 values ($1, 'k1', sha256('r'), 'in_progress', $2, now() + interval '30 seconds')`, f.tenant, newID(t))
	wantConstraint(t,
		execAs(t, f.tenant, `update idempotency_keys set status = 'completed' where key = 'k1'`),
		checkViolation, "idempotency_keys_completed_has_response")
	mustExecAs(t, f.tenant,
		`update idempotency_keys set status = 'completed', response_status = 201, response_body = '{}' where key = 'k1'`)
}

// The exact privileges each role holds on the new tables. Privileges come
// from the catalog, so an extra grant fails the test as surely as a missing
// one. UPDATE(x) is an UPDATE limited to column x.
func TestJournalGrants(t *testing.T) {
	want := map[string][]string{
		"entries":          {"bahi_app INSERT", "bahi_app SELECT", "bahi_verify SELECT"},
		"entry_lines":      {"bahi_app INSERT", "bahi_app SELECT", "bahi_verify SELECT"},
		"period_closes":    {"bahi_app INSERT", "bahi_app SELECT", "bahi_verify SELECT"},
		"idempotency_keys": {"bahi_app INSERT", "bahi_app SELECT", "bahi_app UPDATE", "bahi_maint DELETE", "bahi_maint SELECT", "bahi_verify SELECT"},
		"outbox":           {"bahi_app INSERT", "bahi_relay DELETE", "bahi_relay SELECT", "bahi_relay UPDATE(published_at)", "bahi_verify SELECT"},
	}
	for table, wantGrants := range want {
		t.Run(table, func(t *testing.T) {
			rows, err := testdb.Pool(t, testdb.Owner).Query(context.Background(),
				`select g from (
				     select a.grantee::regrole || ' ' || a.privilege_type as g
				       from pg_class c, aclexplode(c.relacl) a
				      where c.oid = $1::text::regclass and a.grantee <> c.relowner
				     union all
				     select a.grantee::regrole || ' ' || a.privilege_type || '(' || att.attname || ')'
				       from pg_attribute att, aclexplode(att.attacl) a
				      where att.attrelid = $1::text::regclass
				 ) grants order by g collate "C"`, table)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, wantGrants) {
				t.Errorf("grants = %v\nwant     %v", got, wantGrants)
			}
		})
	}
}

// Threat T1: tenant A, writing rows that carry its own tenant_id, cannot
// point them at tenant B's ledger, entry or account. For resolves and
// reverses the target is already used in B, to show that A gets the same
// foreign-key error either way and learns nothing (ADR-0010).
func TestAttackJournalReferences(t *testing.T) {
	a, b := newJournalFixture(t), newJournalFixture(t)
	bPost, bReversal := b.entry(t, "post"), b.entry(t, "post")
	bReversal.reverses = bPost.id
	mustWriteEntry(t, b.tenant, bPost, b.inr(100, "P")...)
	mustWriteEntry(t, b.tenant, bReversal, b.inr(100, "P")...)
	bPending, bVoid := b.entry(t, "pending"), b.entry(t, "void")
	bVoid.resolves = bPending.id
	mustWriteEntry(t, b.tenant, bPending, b.inr(100, "N")...)
	mustWriteEntry(t, b.tenant, bVoid)

	t.Run("ledger", func(t *testing.T) {
		e := a.entry(t, "post")
		e.ledger = b.ledger
		insertErr, _ := writeEntry(t, a.tenant, e)
		wantCode(t, insertErr, foreignKeyViolation)
	})
	t.Run("resolves", func(t *testing.T) {
		e := a.entry(t, "void")
		e.resolves = bPending.id
		insertErr, _ := writeEntry(t, a.tenant, e)
		wantCode(t, insertErr, foreignKeyViolation)
	})
	t.Run("reverses", func(t *testing.T) {
		e := a.entry(t, "post")
		e.reverses = bPost.id
		insertErr, _ := writeEntry(t, a.tenant, e)
		wantCode(t, insertErr, foreignKeyViolation)
	})
	t.Run("line on B's account", func(t *testing.T) {
		insertErr, _ := writeEntry(t, a.tenant, a.entry(t, "post"), b.inr(100, "P")...)
		wantCode(t, insertErr, foreignKeyViolation)
	})
	t.Run("line on B's entry", func(t *testing.T) {
		err := asTenant(t, newStore(t, Config{}), a.tenant, func(ctx context.Context, tx pgx.Tx) error {
			return insertLine(ctx, tx, a.tenant, bPost.id, 3, a.inr(100, "P")[0])
		})
		wantCode(t, err, foreignKeyViolation)
	})
}

// A committed entry is sealed: a later transaction cannot add lines to it,
// not even a pair that balances. (Owner decision on the W2-04 pull request.)
func TestCommittedEntryIsSealed(t *testing.T) {
	f := newJournalFixture(t)
	s := newStore(t, Config{})
	e := f.entry(t, "post")
	mustWriteEntry(t, f.tenant, e, f.inr(100, "P")...)

	for name, lines := range map[string][]testLine{
		"one line":        f.inr(50, "P")[:1],
		"a balanced pair": f.inr(50, "P"),
	} {
		t.Run(name, func(t *testing.T) {
			err := asTenant(t, s, f.tenant, func(ctx context.Context, tx pgx.Tx) error {
				for i, l := range lines {
					if err := insertLine(ctx, tx, f.tenant, e.id, 3+i, l); err != nil {
						return err
					}
				}
				return nil
			})
			wantConstraint(t, err, restrictViolation, "entry_lines_sealed")
		})
	}
}

// The seal compares top-level transactions, so an entry and its lines may be
// written under different savepoints, as the posting path will do (spec
// W3-01, step P2).
func TestSealAllowsSavepoints(t *testing.T) {
	f := newJournalFixture(t)
	e := f.entry(t, "post")
	err := asTenant(t, newStore(t, Config{}), f.tenant, func(ctx context.Context, tx pgx.Tx) error {
		// Begin on a pgx.Tx creates a savepoint; Commit releases it.
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := insertEntry(ctx, sp, f.tenant, e); err != nil {
			return err
		}
		if err := sp.Commit(ctx); err != nil {
			return err
		}
		for i, l := range f.inr(100, "P") {
			if err := insertLine(ctx, tx, f.tenant, e.id, i+1, l); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
