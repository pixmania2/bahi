package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W3-01: the protocol around a posting (lease, takeover, release) and the
// order of its steps. What a client sees is tested in internal/api.

// poster posts entries between two accounts of one ledger.
type poster struct {
	t                   *testing.T
	s                   *Store
	tenant, ledger      uuid.UUID
	bank, sales, wallet uuid.UUID // wallet has limit_debits
}

func newPoster(t *testing.T, cfg Config) poster {
	t.Helper()
	f := newJournalFixture(t)
	p := poster{t: t, s: newStore(t, cfg), tenant: f.tenant, ledger: f.ledger, bank: f.bank, sales: f.sales, wallet: newID(t)}
	mustExecAs(t, p.tenant, `insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type, flags)
		values ($1, $2, $3, '2000', 'Wallet', 'INR', 'liability', 1)`, p.wallet, p.tenant, p.ledger)
	mustExecAs(t, p.tenant, `insert into account_balances (account_id, tenant_id, limit_debits, limit_credits)
		values ($1, $3, false, false), ($2, $3, true, false)`, p.sales, p.wallet, p.tenant)
	return p
}

func (p poster) input(debit, credit uuid.UUID, amount int64) PostInput {
	date, _ := ledger.ParseDate(testDate)
	return PostInput{CreatedBy: "test", Entry: ledger.EntryInput{
		LedgerID: ledger.LedgerID(p.ledger), Kind: ledger.KindPost, EffectiveDate: date,
		Lines: []ledger.LineInput{
			{AccountID: ledger.AccountID(debit), Direction: ledger.Debit, AmountMinor: amount},
			{AccountID: ledger.AccountID(credit), Direction: ledger.Credit, AmountMinor: amount},
		},
	}}
}

func (p poster) idem(key string) Idempotency {
	return Idempotency{Tenant: p.tenant, Key: key, Hash: [32]byte{1}}
}

// plain renders an entry as its id, and limit and period errors as 409.
var plain = EntryRenderer{
	Created: func(e Entry) (Response, error) {
		return Response{Status: 201, Body: []byte(`"` + e.ID.String() + `"`)}, nil
	},
	Failure: func(err error) (Response, bool) {
		var (
			limit  ledger.ErrLimitExceeded
			period *PeriodClosedError
		)
		return Response{Status: 409, Body: []byte(`"failed"`)}, errors.As(err, &limit) || errors.As(err, &period)
	},
}

// resend runs a mutation as a client would (spec W5-01, R9): if the store
// gave up after repeated conflicts, it sends the same request with the same
// key again, up to 5 times. This only happens under Serializable.
func resend(send func() (Response, error)) (Response, error) {
	for try := 0; ; try++ {
		resp, err := send()
		if !errors.Is(err, ErrRetriesExhausted) || try == 5 {
			return resp, err
		}
	}
}

func (p poster) post(key string, in PostInput) (Response, error) {
	return resend(func() (Response, error) { return p.s.PostEntry(context.Background(), p.idem(key), in, plain) })
}

func (p poster) mustPost(key string, in PostInput) Response {
	p.t.Helper()
	resp, err := p.post(key, in)
	if err != nil || resp.Status != 201 {
		p.t.Fatalf("post: %d %s, %v", resp.Status, resp.Body, err)
	}
	return resp
}

// query reads one value as bahi_verify.
func query[T any](t *testing.T, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := testdb.Pool(t, testdb.Verify).QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func (p poster) entries() int {
	p.t.Helper()
	return query[int](p.t, `select count(*) from entries where tenant_id = $1`, p.tenant)
}

// holdTx opens a transaction as the tenant and runs sql in it. The locks it
// takes last until the returned function commits it.
func (p poster) holdTx(sql string, args ...any) (tx pgx.Tx, commit func()) {
	p.t.Helper()
	ctx := context.Background()
	tx, err := testdb.Pool(p.t, testdb.App).Begin(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, p.tenant.String()); err != nil {
		p.t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		p.t.Fatal(err)
	}
	return tx, func() {
		p.t.Helper()
		if err := tx.Commit(ctx); err != nil {
			p.t.Fatal(err)
		}
	}
}

// plantClose closes the ledger through testDate in tx, which must hold the
// ledger lock. It writes what a close writes, apart from the event.
func (p poster) plantClose(tx pgx.Tx) {
	p.t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `insert into period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
		values ($1, $2, $3::text::date, clock_timestamp(), 'test')`, p.tenant, p.ledger, testDate); err != nil {
		p.t.Fatal(err)
	}
	if err := db.New(tx).RaiseCloses(ctx, p.ledger); err != nil {
		p.t.Fatal(err)
	}
}

// waitBlocked returns once n database sessions wait for a lock. Tests in
// this package do not run in parallel, so the sessions are the test's own.
func waitBlocked(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if query[int](t, `select count(distinct pid) from pg_locks where not granted`) >= n {
			return
		}
	}
	t.Fatalf("no %d blocked sessions", n)
}

type result struct {
	resp Response
	err  error
}

// start posts in the background.
func (p poster) start(key string, in PostInput) <-chan result {
	ch := make(chan result, 1)
	go func() {
		resp, err := p.post(key, in)
		ch <- result{resp, err}
	}()
	return ch
}

// While an attempt runs, its key answers "in progress" at once.
func TestKeyInProgress(t *testing.T) {
	p := newPoster(t, Config{})
	in := p.input(p.bank, p.sales, 100)
	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	first := p.start("k", in)
	waitBlocked(t, 1)

	if _, err := p.post("k", in); !errors.Is(err, ErrKeyInProgress) {
		t.Errorf("second attempt: %v, want ErrKeyInProgress", err)
	}
	commit()
	r := <-first
	if r.err != nil || r.resp.Status != 201 {
		t.Fatalf("first attempt: %+v", r)
	}
	if resp := p.mustPost("k", in); !resp.Replayed || string(resp.Body) != string(r.resp.Body) {
		t.Errorf("replay = %+v, want %s", resp, r.resp.Body)
	}
}

// If a process dies after the claim, the key is stuck only until the lease
// runs out. Until then, and for another request even after it, the claim holds.
func TestLeaseTakeover(t *testing.T) {
	p := newPoster(t, Config{Lease: 300 * time.Millisecond})
	in := p.input(p.bank, p.sales, 100)
	if _, _, err := p.s.claim(context.Background(), p.idem("k")); err != nil { // and then "the process dies"
		t.Fatal(err)
	}
	if _, err := p.post("k", in); !errors.Is(err, ErrKeyInProgress) {
		t.Errorf("within the lease: %v, want ErrKeyInProgress", err)
	}
	time.Sleep(350 * time.Millisecond)
	other := p.idem("k")
	other.Hash = [32]byte{2}
	if _, err := p.s.PostEntry(context.Background(), other, in, plain); !errors.Is(err, ErrKeyReused) {
		t.Errorf("another request after the lease: %v, want ErrKeyReused", err)
	}
	if resp := p.mustPost("k", in); resp.Replayed {
		t.Error("takeover was reported as a replay")
	}
}

// Spec P9: an attempt that outlives its lease loses the key to a retry and
// must undo everything. Only the retry's entry exists.
func TestLostLeaseRollsBack(t *testing.T) {
	p := newPoster(t, Config{Lease: 200 * time.Millisecond})
	in := p.input(p.bank, p.sales, 100)
	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	slow := p.start("k", in)
	waitBlocked(t, 1)
	time.Sleep(250 * time.Millisecond)
	retry := p.start("k", in) // takes the key over, then queues behind slow
	waitBlocked(t, 2)
	commit()

	if r := <-slow; !errors.Is(r.err, ErrKeyInProgress) {
		t.Errorf("slow attempt: %+v, want ErrKeyInProgress", r)
	}
	if r := <-retry; r.err != nil || r.resp.Status != 201 {
		t.Errorf("retry: %+v, want 201", r)
	}
	if n := p.entries(); n != 1 {
		t.Errorf("%d entries, want 1", n)
	}
	if v := query[int64](t, `select debits_posted from account_balances where account_id = $1`, p.bank); v != 100 {
		t.Errorf("debits_posted = %d, want 100", v)
	}
	if n := query[int](t, `select count(*) from outbox where tenant_id = $1`, p.tenant); n != 1 {
		t.Errorf("%d outbox rows, want 1", n)
	}
}

// T1, T2: a lock timeout stores nothing and releases the key, so a retry
// with the same key runs at once, long before the 30 s lease ends.
func TestLockTimeoutReleasesKey(t *testing.T) {
	for name, cfg := range map[string]Config{
		"lock_timeout":      {LockTimeout: 100 * time.Millisecond},
		"statement_timeout": {StatementTimeout: 100 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPoster(t, cfg)
			in := p.input(p.bank, p.sales, 100)
			_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
			if _, err := p.post("k", in); !errors.Is(err, ErrLockTimeout) {
				t.Fatalf("err = %v, want ErrLockTimeout", err)
			}
			commit()
			if resp := p.mustPost("k", in); resp.Replayed {
				t.Error("the timeout was remembered")
			}
			if n := p.entries(); n != 1 {
				t.Errorf("%d entries, want 1", n)
			}
		})
	}
}

// Spec P2: a business error that comes after the writes undoes them, and the
// failure itself is still stored.
func TestBusinessErrorUndoesWork(t *testing.T) {
	p := newPoster(t, Config{})
	in := p.input(p.bank, p.sales, 100)
	late := EntryRenderer{
		Created: func(Entry) (Response, error) { return Response{}, ledger.ErrLimitExceeded{} },
		Failure: plain.Failure,
	}
	for _, replayed := range []bool{false, true} {
		resp, err := p.s.PostEntry(context.Background(), p.idem("k"), in, late)
		if err != nil || resp.Status != 409 || resp.Replayed != replayed {
			t.Errorf("response %+v, %v, want 409 with replayed = %v", resp, err, replayed)
		}
	}
	if n := p.entries(); n != 0 {
		t.Errorf("%d entries, want 0", n)
	}
	p.checkBooks()
}

// An entry read back names its reversal.
func TestEntryReversedBy(t *testing.T) {
	p := newPoster(t, Config{})
	p.mustPost("k", p.input(p.bank, p.sales, 100))
	id := query[uuid.UUID](t, `select id from entries where tenant_id = $1`, p.tenant)
	reversal := testEntry{id: newID(t), ledger: p.ledger, kind: "post", reverses: id}
	mustWriteEntry(t, p.tenant, reversal, testLine{p.bank, "INR", "C", 100, "P"}, testLine{p.sales, "INR", "D", 100, "P"})
	e, err := p.s.Entry(context.Background(), p.tenant, id)
	if err != nil || uuid.UUID(e.ReversedBy) != reversal.id {
		t.Errorf("reversed by %s (%v), want %s", e.ReversedBy, err, reversal.id)
	}
	r, err := p.s.Entry(context.Background(), p.tenant, reversal.id)
	if err != nil || uuid.UUID(r.Reverses) != id || !r.ReversedBy.IsZero() {
		t.Errorf("reversal = %+v, %v", r, err)
	}
}

// A client that goes away mid-request, or a panic, also releases the key.
func TestReleaseAfterCancelAndPanic(t *testing.T) {
	p := newPoster(t, Config{})
	in := p.input(p.bank, p.sales, 100)

	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.s.PostEntry(ctx, p.idem("cancel"), in, plain)
		done <- err
	}()
	waitBlocked(t, 1)
	cancel()
	if err := <-done; err == nil {
		t.Error("cancelled request succeeded")
	}
	commit()
	p.mustPost("cancel", in)

	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_, _ = p.s.PostEntry(context.Background(), p.idem("panic"), in,
			EntryRenderer{Created: func(Entry) (Response, error) { panic("boom") }, Failure: plain.Failure})
	}()
	p.mustPost("panic", in)
	if n := p.entries(); n != 2 {
		t.Errorf("%d entries, want 2", n)
	}
}

// Spec P3: a posting that waited for a close sees its watermark, and
// created_at is read after the wait, not at the start of the transaction.
func TestPostingWaitsForClose(t *testing.T) {
	p := newPoster(t, Config{})
	in := p.input(p.bank, p.sales, 100)
	const lock = `select pg_advisory_xact_lock($1::integer, $2::integer)`

	tx, commit := p.holdTx(lock, ledgerLockClass, ledgerLockKey(p.ledger))
	early := p.start("closed", in)
	waitBlocked(t, 1)
	p.plantClose(tx)
	commit()
	if r := <-early; r.err != nil || r.resp.Status != 409 {
		t.Errorf("posting into the period closed meanwhile: %+v, want 409", r)
	}

	in.Entry.EffectiveDate, _ = ledger.ParseDate("2026-03-16") // the day after the watermark
	_, commit = p.holdTx(lock, ledgerLockClass, ledgerLockKey(p.ledger))
	open := p.start("open", in)
	waitBlocked(t, 1)
	released := query[time.Time](t, `select clock_timestamp()`)
	commit()
	if r := <-open; r.err != nil || r.resp.Status != 201 {
		t.Fatalf("posting after the watermark: %+v", r)
	}
	if at := query[time.Time](t, `select created_at from entries where tenant_id = $1`, p.tenant); at.Before(released) {
		t.Errorf("created_at %v is before the lock was free (%v)", at, released)
	}
}

// Another tenant's ledger lock cannot be taken by guessing the ledger's id.
func TestForeignLedgerIsNotLocked(t *testing.T) {
	p, attacker := newPoster(t, Config{}), newPoster(t, Config{LockTimeout: 200 * time.Millisecond})
	_, commit := p.holdTx(`select pg_advisory_xact_lock($1::integer, $2::integer)`, ledgerLockClass, ledgerLockKey(p.ledger))
	defer commit()
	in := attacker.input(p.bank, p.sales, 1)
	in.Entry.LedgerID = ledger.LedgerID(p.ledger)
	_, err := attacker.post("k", in)
	var unknown ledger.ErrUnknownAccount
	if !errors.As(err, &unknown) || unknown.Line != 1 { // plain does not store this error
		t.Errorf("err = %v, want ErrUnknownAccount on line 1 without waiting", err)
	}
}

// Spec P8 (ADR-0004): the outbox row is written only once the balance rows
// are locked. A sequence value is used up even by an uncommitted insert, so
// if the insert came first the sequence would move while the posting waits.
func TestOutboxInsertFollowsBalanceLocks(t *testing.T) {
	p := newPoster(t, Config{})
	seq := func() (v int64) {
		t.Helper()
		if err := testdb.Pool(t, testdb.Owner).QueryRow(context.Background(), `select last_value from outbox_seq_seq`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	p.mustPost("warm-up", p.input(p.bank, p.sales, 1)) // last_value moves from the second value on
	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	before := seq()
	r := p.start("k", p.input(p.bank, p.sales, 1))
	waitBlocked(t, 1)
	if now := seq(); now != before {
		t.Errorf("outbox seq moved from %d to %d while the posting waits for its balance locks", before, now)
	}
	commit()
	if r := <-r; r.err != nil {
		t.Fatal(r.err)
	}
	if now := seq(); now != before+1 {
		t.Errorf("outbox seq = %d, want %d", now, before+1)
	}
}

// Two postings with the same external reference at the same moment: the
// second passes the check in P3, waits at the insert, and still answers with
// the first one's id.
func TestExternalRefRace(t *testing.T) {
	p := newPoster(t, Config{})
	first := testEntry{id: newID(t), ledger: p.ledger, kind: "post", extSystem: "munshi", extID: "inv-1"}
	tx, commit := p.holdTx(`select 1`)
	ctx := context.Background()
	if err := insertEntry(ctx, tx, p.tenant, first); err != nil {
		t.Fatal(err)
	}
	for i, l := range []testLine{{p.bank, "INR", "D", 5, "P"}, {p.sales, "INR", "C", 5, "P"}} {
		if err := insertLine(ctx, tx, p.tenant, first.id, i+1, l); err != nil {
			t.Fatal(err)
		}
	}
	in := p.input(p.bank, p.sales, 100)
	in.Entry.ExternalRef = ledger.ExternalRef{System: "munshi", ID: "inv-1"}
	r := p.start("k", in)
	waitBlocked(t, 1)
	commit()
	var dup *DuplicateExternalRefError
	if r := <-r; !errors.As(r.err, &dup) || dup.EntryID != first.id {
		t.Errorf("err = %v, want a duplicate of %s", r.err, first.id)
	}
}

// ADR-0001: entries that name the same accounts in opposite orders never
// deadlock, and no update is lost.
func TestOppositeOrdersDoNotDeadlock(t *testing.T) {
	p := newPoster(t, Config{})
	p.mustPost("fund", p.input(p.bank, p.wallet, 1000))
	accounts := []uuid.UUID{p.bank, p.sales, p.wallet}

	const workers, each = 16, 10
	errs := make(chan error, workers*each)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range each {
				// Four lines that net to zero on the limited wallet, shuffled.
				in := p.input(accounts[(w+i)%3], accounts[(w+i+1)%3], 1)
				back := p.input(accounts[(w+i+1)%3], accounts[(w+i)%3], 1)
				in.Entry.Lines = append(in.Entry.Lines, back.Entry.Lines...)
				rand.Shuffle(len(in.Entry.Lines), func(a, b int) {
					in.Entry.Lines[a], in.Entry.Lines[b] = in.Entry.Lines[b], in.Entry.Lines[a]
				})
				resp, err := p.post(fmt.Sprintf("%d-%d", w, i), in)
				if err == nil && resp.Status != 201 {
					err = fmt.Errorf("status %d", resp.Status)
				}
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	p.checkBooks()
}

// checkBooks compares every balance row with the lines (invariant 3): posted
// totals with the posted book, pending totals with the entries still open. An
// entry raises the version of each account it touches by one; a void touches
// the accounts of the entry it resolves. checkBooks also recomputes every content hash from what is stored (invariant 8).
func (p poster) checkBooks() {
	p.t.Helper()
	if n := query[int](p.t, `select count(*) from account_balances b where tenant_id = $1 and
		(debits_posted, credits_posted, debits_pending, credits_pending, version) not in (
			select coalesce(sum(amount_minor) filter (where book = 'P' and direction = 'D'), 0)::bigint,
			       coalesce(sum(amount_minor) filter (where book = 'P' and direction = 'C'), 0)::bigint,
			       coalesce(sum(amount_minor) filter (where book = 'N' and direction = 'D' and r.id is null), 0)::bigint,
			       coalesce(sum(amount_minor) filter (where book = 'N' and direction = 'C' and r.id is null), 0)::bigint,
			       count(distinct entry_id) + count(distinct r.id) filter (where r.kind = 'void')
			  from entry_lines l left join entries r on r.resolves_entry_id = l.entry_id
			 where account_id = b.account_id)`, p.tenant); n != 0 {
		p.t.Errorf("%d balance rows disagree with their lines", n)
	}
	ids, err := pgx.CollectRows(mustRows(p.t, `select id from entries where tenant_id = $1`, p.tenant), pgx.RowTo[uuid.UUID])
	if err != nil {
		p.t.Fatal(err)
	}
	for _, id := range ids {
		e, err := p.s.Entry(context.Background(), p.tenant, id)
		if err != nil {
			p.t.Fatal(err)
		}
		if ledger.Hash(e.Entry) != e.ContentHash {
			p.t.Errorf("entry %s: the stored hash does not match", id)
		}
	}
}

func mustRows(t *testing.T, sql string, args ...any) pgx.Rows {
	t.Helper()
	rows, err := testdb.Pool(t, testdb.Verify).Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// The locking query sorts: ids given in any order are locked in ascending
// order. A row that a second session holds shows how far the first one got.
func TestLockBalancesOrder(t *testing.T) {
	p := newPoster(t, Config{})
	ids := []uuid.UUID{p.bank, p.sales, p.wallet}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, ids[1])
	in := p.input(ids[2], ids[0], 0)
	in.Entry.Lines = []ledger.LineInput{
		{AccountID: ledger.AccountID(ids[2]), Direction: ledger.Credit, AmountMinor: 2},
		{AccountID: ledger.AccountID(ids[1]), Direction: ledger.Debit, AmountMinor: 1},
		{AccountID: ledger.AccountID(ids[0]), Direction: ledger.Debit, AmountMinor: 1},
	}
	r := p.start("k", in)
	waitBlocked(t, 1)
	// The posting waits for the middle row: it holds the lowest, not the highest.
	for i, free := range map[int]bool{0: false, 2: true} {
		err := execAs(t, p.tenant, `select 1 from account_balances where account_id = $1 for update nowait`, ids[i])
		if (err == nil) != free {
			t.Errorf("row %d: lock error %v, want free = %v", i, err, free)
		}
	}
	commit()
	<-r // whether the wallet's limit allows it does not matter here
}
