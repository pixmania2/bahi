package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pixmania2/bahi/internal/ledger"
)

// W4-02: how a close and a posting wait for each other. What a client sees is
// tested in internal/api.

const endOfMarch = "2026-03-31"

// closing renders a close as its date, and close-not-forward as 422.
var closing = CloseRenderer{
	Closed: func(c PeriodClose) (Response, error) {
		return Response{Status: 201, Body: []byte(`"` + c.ClosedThrough.String() + `"`)}, nil
	},
	Failure: func(err error) (Response, bool) {
		var notForward *CloseNotForwardError
		return Response{Status: 422, Body: []byte(`"failed"`)}, errors.As(err, &notForward)
	},
}

// startClose closes the ledger in the background.
func (p poster) startClose(key, through string, render CloseRenderer) <-chan result {
	date, err := ledger.ParseDate(through)
	if err != nil {
		p.t.Fatal(err)
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := p.s.ClosePeriod(context.Background(), p.idem(key),
			CloseInput{LedgerID: p.ledger, ClosedThrough: date, ClosedBy: "test"}, render)
		ch <- result{resp, err}
	}()
	return ch
}

// waitLedgerLock returns once a session waits for this ledger's advisory lock
// in the given mode, ShareLock or ExclusiveLock. It fails if finished
// delivers a result first: then the session did not wait at all.
func (p poster) waitLedgerLock(mode string, finished <-chan result) {
	p.t.Helper()
	lockKey := int64(uint32(ledgerLockKey(p.ledger))) // #nosec G115 -- pg_locks shows the same 32 bits unsigned
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if query[bool](p.t, `select exists (select 1 from pg_locks where locktype = 'advisory' and not granted
			and mode = $1 and classid::bigint = $2 and objid::bigint = $3)`,
			mode, ledgerLockClass, lockKey) {
			return
		}
		select {
		case r := <-finished:
			p.t.Fatalf("finished without waiting for the ledger lock: %+v", r)
		default:
		}
	}
	p.t.Fatalf("nothing waits for the ledger's %s", mode)
}

func (p poster) closedAt() time.Time {
	p.t.Helper()
	return query[time.Time](p.t, `select closed_at from period_closes where ledger_id = $1`, p.ledger)
}

// The race that a close must win (invariant 7), first half: a posting has
// passed the watermark check and is held there by a channel. The close has to
// wait for it.
func TestCloseWaitsForPosting(t *testing.T) {
	p := newPoster(t, Config{})
	paused, resumed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	defer resume() // if the test fails early, the paused transaction must still end
	hooked := EntryRenderer{Failure: plain.Failure, Created: func(e Entry) (Response, error) {
		close(paused) // the ledger lock is held and the watermark was read
		<-resumed
		return plain.Created(e)
	}}
	posting := make(chan result, 1)
	go func() {
		resp, err := p.s.PostEntry(context.Background(), p.idem("post"), p.input(p.bank, p.sales, 100), hooked) // dated 15 March
		posting <- result{resp, err}
	}()
	select {
	case <-paused:
	case r := <-posting:
		t.Fatalf("posting ended early: %+v", r)
	}

	closed := p.startClose("close", endOfMarch, closing)
	p.waitLedgerLock("ExclusiveLock", closed)
	if n := query[int](t, `select count(*) from period_closes where ledger_id = $1`, p.ledger); n != 0 {
		t.Errorf("the close was committed while a posting was in flight")
	}
	released := query[time.Time](t, `select clock_timestamp()`)
	resume()

	if r := <-posting; r.err != nil || r.resp.Status != 201 {
		t.Errorf("posting: %+v, want 201", r)
	}
	if r := <-closed; r.err != nil || r.resp.Status != 201 {
		t.Fatalf("close: %+v, want 201", r)
	}
	created, at := query[time.Time](t, `select created_at from entries where tenant_id = $1`, p.tenant), p.closedAt()
	if !created.Before(at) {
		t.Errorf("created_at %v is not before closed_at %v", created, at)
	}
	if at.Before(released) {
		t.Errorf("closed_at %v was read before the lock was free (%v)", at, released)
	}
	// The order of events is the order of commits.
	if last := query[string](t, `select type from outbox where tenant_id = $1 order by seq desc limit 1`, p.tenant); last != periodClosedType {
		t.Errorf("the last event is %s, want the close", last)
	}
}

// Second half: the close holds the lock, and a posting that starts now has to
// wait and then sees the new watermark.
func TestPostingWaitsForRunningClose(t *testing.T) {
	p := newPoster(t, Config{})
	paused, resumed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	defer resume() // if the test fails early, the paused transaction must still end
	closed := p.startClose("close", endOfMarch, CloseRenderer{Failure: closing.Failure, Closed: func(c PeriodClose) (Response, error) {
		close(paused)
		<-resumed
		return closing.Closed(c)
	}})
	select {
	case <-paused:
	case r := <-closed:
		t.Fatalf("close ended early: %+v", r)
	}

	posting := p.start("post", p.input(p.bank, p.sales, 100)) // dated 15 March
	p.waitLedgerLock("ShareLock", posting)
	resume()

	if r := <-closed; r.err != nil || r.resp.Status != 201 {
		t.Errorf("close: %+v, want 201", r)
	}
	if r := <-posting; r.err != nil || r.resp.Status != 409 {
		t.Errorf("posting: %+v, want 409", r)
	}
	if n := p.entries(); n != 0 {
		t.Errorf("%d entries, want 0", n)
	}
}

// 32 goroutines post entries dated in March and April while March is closed.
func TestCloseUnderLoad(t *testing.T) {
	p := newPoster(t, Config{})
	var (
		posted, refused atomic.Int64
		isClosed        atomic.Bool
		warm            = make(chan struct{})
		warmOnce        sync.Once
		wg              sync.WaitGroup
	)
	for w := range 32 {
		wg.Go(func() {
			for i := 0; ; i++ {
				// Each goroutine ends with one entry dated in March that
				// starts after the close was answered.
				last := isClosed.Load()
				month, day := 3+rand.IntN(2), 1+rand.IntN(30) // #nosec G404 -- test data
				if last {
					month = 3
				}
				in := p.input(p.bank, p.sales, 1)
				in.Entry.EffectiveDate, _ = ledger.ParseDate(fmt.Sprintf("2026-%02d-%02d", month, day))
				resp, err := p.post(fmt.Sprintf("%d-%d", w, i), in)
				switch {
				case err != nil:
					t.Errorf("post: %v", err)
				case resp.Status == 201 && last:
					t.Errorf("an entry dated in March was posted after the close")
				case resp.Status == 201:
					if posted.Add(1) >= 100 {
						warmOnce.Do(func() { close(warm) })
					}
				default:
					refused.Add(1)
				}
				if last || err != nil {
					return
				}
			}
		})
	}
	select {
	case <-warm:
	case <-time.After(30 * time.Second):
		t.Error("the goroutines never posted 100 entries")
	}
	r := <-p.startClose("close", endOfMarch, closing)
	isClosed.Store(true)
	wg.Wait()
	if r.err != nil || r.resp.Status != 201 {
		t.Fatalf("close: %+v, want 201", r)
	}

	at := p.closedAt()
	if n := query[int](t, `select count(*) from entries where tenant_id = $1 and effective_date <= '2026-03-31' and created_at >= $2`,
		p.tenant, at); n != 0 {
		t.Errorf("%d entries dated in March were created after the close", n)
	}
	if n := query[int](t, `select count(*) from entries where tenant_id = $1 and effective_date <= '2026-03-31'`, p.tenant); n == 0 {
		t.Error("no entry dated in March got in before the close: the test proves nothing")
	}
	if n := refused.Load(); n < 32 {
		t.Errorf("%d entries refused, want at least the last of each goroutine", n)
	}
	p.checkBooks()
}

// Closes of one ledger wait for each other too. The second one reads the
// watermark after its wait, so it is told about the first.
func TestCloseWaitsForClose(t *testing.T) {
	p := newPoster(t, Config{})
	paused, resumed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(resumed) })
	defer resume()
	first := p.startClose("1", endOfMarch, CloseRenderer{Failure: closing.Failure, Closed: func(c PeriodClose) (Response, error) {
		close(paused)
		<-resumed
		return closing.Closed(c)
	}})
	select {
	case <-paused:
	case r := <-first:
		t.Fatalf("first close ended early: %+v", r)
	}
	second := p.startClose("2", endOfMarch, closing)
	p.waitLedgerLock("ExclusiveLock", second)
	resume()

	if r := <-first; r.err != nil || r.resp.Status != 201 {
		t.Errorf("first close: %+v, want 201", r)
	}
	if r := <-second; r.err != nil || r.resp.Status != 422 {
		t.Errorf("second close: %+v, want 422", r)
	}
	if n := query[int](t, `select count(*) from outbox where tenant_id = $1`, p.tenant); n != 1 {
		t.Errorf("%d events, want 1", n)
	}
}

// A close that cannot get the lock in time stores nothing: the same key works
// afterwards.
func TestCloseLockTimeout(t *testing.T) {
	p := newPoster(t, Config{LockTimeout: 100 * time.Millisecond})
	_, commit := p.holdTx(`select pg_advisory_xact_lock_shared($1::integer, $2::integer)`, ledgerLockClass, ledgerLockKey(p.ledger))
	if r := <-p.startClose("k", endOfMarch, closing); !errors.Is(r.err, ErrLockTimeout) {
		t.Fatalf("%+v, want ErrLockTimeout", r)
	}
	commit()
	if r := <-p.startClose("k", endOfMarch, closing); r.err != nil || r.resp.Status != 201 || r.resp.Replayed {
		t.Errorf("retry: %+v, want a fresh 201", r)
	}
}

// A close of a foreign ledger neither waits for its postings nor holds them up.
func TestForeignLedgerIsNotClosed(t *testing.T) {
	p, attacker := newPoster(t, Config{}), newPoster(t, Config{LockTimeout: 200 * time.Millisecond})
	_, commit := p.holdTx(`select pg_advisory_xact_lock_shared($1::integer, $2::integer)`, ledgerLockClass, ledgerLockKey(p.ledger))
	defer commit()
	attacker.ledger = p.ledger
	if r := <-attacker.startClose("k", endOfMarch, closing); !errors.Is(r.err, ErrNotFound) {
		t.Errorf("%+v, want ErrNotFound without waiting", r)
	}
	if n := query[int](t, `select count(*) from idempotency_keys where tenant_id = $1 and status = 'completed'`, attacker.tenant); n != 0 {
		t.Errorf("%d completed keys, want 0: not-found is not remembered", n)
	}
}
