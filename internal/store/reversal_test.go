package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
)

// W4-01: the order of the steps of a reversal, and the backstop. What a
// client sees is tested in internal/api.

func (p poster) mustPostID(key string, debit, credit uuid.UUID, amount int64) uuid.UUID {
	p.t.Helper()
	body := p.mustPost(key, p.input(debit, credit, amount)).Body
	return uuid.MustParse(string(body[1 : len(body)-1])) // plain writes the id as a JSON string
}

// reverse reverses an entry, dated testDate.
func (p poster) reverse(key string, original uuid.UUID) (Response, error) {
	date, _ := ledger.ParseDate(testDate)
	return p.s.ReverseEntry(context.Background(), p.idem(key),
		ReverseInput{Original: original, EffectiveDate: date, CreatedBy: "test"}, plain)
}

func (p poster) startReverse(key string, original uuid.UUID) <-chan result {
	ch := make(chan result, 1)
	go func() {
		resp, err := p.reverse(key, original)
		ch <- result{resp, err}
	}()
	return ch
}

// plantReversal inserts a reversal of a 100 bank/sales posting in tx without
// any of the locks, and without moving the balances.
func (p poster) plantReversal(tx pgx.Tx, original uuid.UUID) uuid.UUID {
	p.t.Helper()
	e := testEntry{id: newID(p.t), ledger: p.ledger, kind: "post", reverses: original}
	if err := insertEntry(context.Background(), tx, p.tenant, e); err != nil {
		p.t.Fatal(err)
	}
	for i, l := range []testLine{{p.bank, "INR", "C", 100, "P"}, {p.sales, "INR", "D", 100, "P"}} {
		if err := insertLine(context.Background(), tx, p.tenant, e.id, i+1, l); err != nil {
			p.t.Fatal(err)
		}
	}
	return e.id
}

// wantReversedBy checks the loser of a race: it is told who won, and it has
// not moved any balance.
func (p poster) wantReversedBy(r result, winner uuid.UUID) {
	p.t.Helper()
	var reversed ledger.ErrAlreadyReversed // plain does not store this error
	if !errors.As(r.err, &reversed) || uuid.UUID(reversed.ReversedBy) != winner {
		p.t.Errorf("err = %v, want already reversed by %s", r.err, winner)
	}
	if v := query[int64](p.t, `select credits_posted from account_balances where account_id = $1`, p.bank); v != 0 {
		p.t.Errorf("credits_posted = %d, want 0: the loser must not move balances", v)
	}
}

// A reversal that commits while another waits for the balance rows is seen
// once the wait ends (X2). The early check, before the wait, cannot see it.
func TestReverseRechecksAfterBalanceLocks(t *testing.T) {
	p := newPoster(t, Config{})
	original := p.mustPostID("post", p.bank, p.sales, 100)
	tx, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	r := p.startReverse("k", original)
	waitBlocked(t, 1)
	winner := p.plantReversal(tx, original)
	commit()
	p.wantReversedBy(<-r, winner)
}

// The backstop: if a reversal ever got in without the balance locks, the
// unique index stops the second one, and the answer is the same.
func TestReverseUniqueIndexBackstop(t *testing.T) {
	p := newPoster(t, Config{})
	original := p.mustPostID("post", p.bank, p.sales, 100)
	tx, commit := p.holdTx(`select 1`)
	winner := p.plantReversal(tx, original)
	r := p.startReverse("k", original) // passes both checks, waits at the insert
	waitBlocked(t, 1)
	commit()
	p.wantReversedBy(<-r, winner)
}

// Spec P3: a reversal waits for a close in progress and then sees its
// watermark.
func TestReverseWaitsForClose(t *testing.T) {
	p := newPoster(t, Config{})
	original := p.mustPostID("post", p.bank, p.sales, 100)
	tx, commit := p.holdTx(`select pg_advisory_xact_lock($1::integer, $2::integer)`, ledgerLockClass, ledgerLockKey(p.ledger))
	r := p.startReverse("k", original)
	waitBlocked(t, 1)
	if _, err := tx.Exec(context.Background(), `insert into period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
		values ($1, $2, $3::text::date, clock_timestamp(), 'test')`, p.tenant, p.ledger, testDate); err != nil {
		t.Fatal(err)
	}
	commit()
	if r := <-r; r.err != nil || r.resp.Status != 409 {
		t.Errorf("reversal into the period closed meanwhile: %+v, want 409", r)
	}
	p.checkBooks()
}

// A lock timeout stores nothing: the same key reverses the entry afterwards.
func TestReverseLockTimeout(t *testing.T) {
	p := newPoster(t, Config{LockTimeout: 100 * time.Millisecond})
	original := p.mustPostID("post", p.bank, p.sales, 100)
	_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	if _, err := p.reverse("k", original); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("err = %v, want ErrLockTimeout", err)
	}
	commit()
	if resp, err := p.reverse("k", original); err != nil || resp.Status != 201 || resp.Replayed {
		t.Errorf("retry: %+v, %v, want a fresh 201", resp, err)
	}
	p.checkBooks()
}

// Postings and reversals on the same three accounts, all at once: no
// deadlock, the books agree, and every reversed posting nets to zero (X7).
func TestMixedReversalTraffic(t *testing.T) {
	p := newPoster(t, Config{})
	p.mustPost("fund", p.input(p.bank, p.wallet, 100_000))
	accounts := []uuid.UUID{p.bank, p.sales, p.wallet}
	var wg sync.WaitGroup
	for w := range 12 {
		wg.Go(func() {
			for i := range 8 {
				key := fmt.Sprintf("%d-%d", w, i)
				from, step := (w+i)%3, 1+(w+i/4)%2 // every ordered pair of accounts comes up
				r, err := p.post(key, p.input(accounts[from], accounts[(from+step)%3], 1))
				if err != nil || r.Status != 201 {
					t.Errorf("post: %+v, %v", r, err)
					return
				}
				if r, err := p.reverse(key+"r", uuid.MustParse(string(r.Body[1:len(r.Body)-1]))); err != nil || r.Status != 201 {
					t.Errorf("reverse: %+v, %v", r, err)
				}
			}
		})
	}
	wg.Wait()
	p.checkBooks()
	for account, want := range map[uuid.UUID]int64{p.bank: 100_000, p.sales: 0, p.wallet: -100_000} {
		if net := query[int64](t, `select debits_posted - credits_posted from account_balances where account_id = $1`, account); net != want {
			t.Errorf("net of %s = %d, want %d", account, net, want)
		}
	}
	if n, m := p.entries(), query[int](t, `select count(*) from outbox where tenant_id = $1`, p.tenant); n != 1+2*12*8 || m != n {
		t.Errorf("%d entries and %d events, want %d of each", n, m, 1+2*12*8)
	}
}
