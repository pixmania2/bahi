package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/ledger"
)

// W3-03: the order of the steps of a commit and a void, and the backstop.
// What a client sees is tested in internal/api.

// mustReserve creates a pending entry and returns its id.
func (p poster) mustReserve(key string, debit, credit uuid.UUID, amount int64) uuid.UUID {
	p.t.Helper()
	in := p.input(debit, credit, amount)
	in.Entry.Kind = ledger.KindPending
	body := p.mustPost(key, in).Body
	return uuid.MustParse(string(body[1 : len(body)-1])) // plain writes the id as a JSON string
}

// resolve commits, dated testDate, or voids a pending entry.
func (p poster) resolve(key string, kind ledger.Kind, pending uuid.UUID) (Response, error) {
	in := ResolveInput{Pending: pending, CreatedBy: "test"}
	if kind == ledger.KindVoid {
		return p.s.VoidEntry(context.Background(), p.idem(key), in, plain)
	}
	in.EffectiveDate, _ = ledger.ParseDate(testDate)
	return p.s.CommitEntry(context.Background(), p.idem(key), in, plain)
}

func (p poster) startResolve(key string, kind ledger.Kind, pending uuid.UUID) <-chan result {
	ch := make(chan result, 1)
	go func() {
		resp, err := p.resolve(key, kind, pending)
		ch <- result{resp, err}
	}()
	return ch
}

// A resolution that commits while another waits for the balance rows is seen
// once the wait ends (C2). The early check, before the wait, cannot see it.
func TestResolveRechecksAfterBalanceLocks(t *testing.T) {
	p := newPoster(t, Config{})
	pending := p.mustReserve("hold", p.bank, p.sales, 100)
	void := testEntry{id: newID(t), ledger: p.ledger, kind: "void", resolves: pending}

	tx, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	r := p.startResolve("k", ledger.KindCommit, pending)
	waitBlocked(t, 1)
	if err := insertEntry(context.Background(), tx, p.tenant, void); err != nil {
		t.Fatal(err)
	}
	commit()
	var resolved ledger.ErrAlreadyResolved // plain does not store this error
	if r := <-r; !errors.As(r.err, &resolved) || uuid.UUID(resolved.ResolvedBy) != void.id {
		t.Errorf("err = %v, want already resolved by %s", r.err, void.id)
	}
}

// The backstop: if a resolution ever got in without the balance locks, the
// unique index stops the second one, and the answer is the same.
func TestResolveUniqueIndexBackstop(t *testing.T) {
	for _, kind := range []ledger.Kind{ledger.KindCommit, ledger.KindVoid} {
		t.Run(string(kind), func(t *testing.T) {
			p := newPoster(t, Config{})
			pending := p.mustReserve("hold", p.bank, p.sales, 100)
			void := testEntry{id: newID(t), ledger: p.ledger, kind: "void", resolves: pending}
			tx, commit := p.holdTx(`select 1`)
			if err := insertEntry(context.Background(), tx, p.tenant, void); err != nil {
				t.Fatal(err)
			}
			r := p.startResolve("k", kind, pending) // passes both checks, waits at the insert
			waitBlocked(t, 1)
			commit()
			var resolved ledger.ErrAlreadyResolved
			if r := <-r; !errors.As(r.err, &resolved) || uuid.UUID(resolved.ResolvedBy) != void.id {
				t.Errorf("err = %v, want already resolved by %s", r.err, void.id)
			}
			if v := query[int64](t, `select debits_pending from account_balances where account_id = $1`, p.bank); v != 100 {
				t.Errorf("debits_pending = %d, want 100: the loser must not move balances", v)
			}
		})
	}
}

// Spec P3 for resolutions: both wait for a close in progress. The commit then
// sees its watermark; the void is allowed, and its created_at is read after
// the wait.
func TestResolveWaitsForClose(t *testing.T) {
	p := newPoster(t, Config{})
	a, b := p.mustReserve("a", p.bank, p.sales, 100), p.mustReserve("b", p.bank, p.sales, 10)
	tx, commit := p.holdTx(`select pg_advisory_xact_lock($1::integer, $2::integer)`, ledgerLockClass, ledgerLockKey(p.ledger))
	committing, voiding := p.startResolve("commit", ledger.KindCommit, a), p.startResolve("void", ledger.KindVoid, b)
	waitBlocked(t, 2)
	if _, err := tx.Exec(context.Background(), `insert into period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
		values ($1, $2, $3::text::date, clock_timestamp(), 'test')`, p.tenant, p.ledger, testDate); err != nil {
		t.Fatal(err)
	}
	released := query[time.Time](t, `select clock_timestamp()`)
	commit()
	if r := <-committing; r.err != nil || r.resp.Status != 409 {
		t.Errorf("commit into the period closed meanwhile: %+v, want 409", r)
	}
	if r := <-voiding; r.err != nil || r.resp.Status != 201 {
		t.Fatalf("void: %+v, want 201", r)
	}
	if at := query[time.Time](t, `select created_at from entries where resolves_entry_id = $1`, b); at.Before(released) {
		t.Errorf("created_at %v is before the lock was free (%v)", at, released)
	}
	p.checkBooks()
}

// A lock timeout stores nothing: the same key resolves the entry afterwards.
func TestResolveLockTimeout(t *testing.T) {
	p := newPoster(t, Config{LockTimeout: 100 * time.Millisecond})
	pending := p.mustReserve("hold", p.bank, p.sales, 100)
	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	if _, err := p.resolve("k", ledger.KindCommit, pending); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("err = %v, want ErrLockTimeout", err)
	}
	commit()
	if resp, err := p.resolve("k", ledger.KindCommit, pending); err != nil || resp.Status != 201 || resp.Replayed {
		t.Errorf("retry: %+v, %v, want a fresh 201", resp, err)
	}
}

// Postings, reservations, commits and voids on the same three accounts, all
// at once: no deadlock, and at the end the books agree.
func TestMixedTwoPhaseTraffic(t *testing.T) {
	p := newPoster(t, Config{})
	p.mustPost("fund", p.input(p.bank, p.wallet, 100_000))
	accounts := []uuid.UUID{p.bank, p.sales, p.wallet}

	var wg sync.WaitGroup
	for w := range 12 {
		wg.Go(func() {
			for i := range 8 {
				key := fmt.Sprintf("%d-%d", w, i)
				from, step := (w+i)%3, 1+(w+i/4)%2 // every ordered pair of accounts comes up
				in := p.input(accounts[from], accounts[(from+step)%3], 1)
				if i%4 == 3 {
					if r, err := p.post(key, in); err != nil || r.Status != 201 {
						t.Errorf("post: %+v, %v", r, err)
					}
					continue
				}
				in.Entry.Kind = ledger.KindPending
				r, err := p.post(key, in)
				if err != nil || r.Status != 201 {
					t.Errorf("reserve: %+v, %v", r, err)
					return
				}
				pending := uuid.MustParse(string(r.Body[1 : len(r.Body)-1]))
				if i%4 == 2 {
					continue // stays open
				}
				kind := []ledger.Kind{ledger.KindCommit, ledger.KindVoid}[i%4]
				if r, err := p.resolve(key+"r", kind, pending); err != nil || r.Status != 201 {
					t.Errorf("%s: %+v, %v", kind, r, err)
				}
			}
		})
	}
	wg.Wait()
	p.checkBooks()
	if open := query[int](t, `select count(*) from entries e where tenant_id = $1 and kind = 'pending'
		and not exists (select 1 from entries r where r.resolves_entry_id = e.id)`, p.tenant); open != 24 {
		t.Errorf("%d open entries, want 24", open)
	}
	if n := query[int](t, `select count(*) from outbox where tenant_id = $1`, p.tenant); n != p.entries() {
		t.Errorf("%d events for %d entries", n, p.entries())
	}
}
