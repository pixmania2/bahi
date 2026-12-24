package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W5-04: what only the SERIALIZABLE strategy does. The other tests of this
// package run under it too, when BAHI_CONCURRENCY_STRATEGY says so (CI job
// "serializable"). These name the strategy, so they always run.

func TestNewStrategy(t *testing.T) {
	s, err := New(nil, Config{})
	if err != nil || s.cfg.Strategy != LockFirst || s.strategy.retry || s.cfg.Attempts != DefaultAttempts {
		t.Errorf("defaults = %+v, %v", s.cfg, err)
	}
	if s, err := New(nil, Config{Strategy: Serializable}); err != nil || s.strategy.isolation != pgx.Serializable {
		t.Errorf("serializable: %v", err)
	}
	if _, err := New(nil, Config{Strategy: "optimistic"}); err == nil || !strings.Contains(err.Error(), "lock, serializable") {
		t.Errorf("unknown strategy: %v, want an error that lists the known ones", err)
	}
	if _, err := New(nil, Config{Attempts: -1}); err == nil {
		t.Error("a negative number of attempts was accepted")
	}
}

func TestRetryWait(t *testing.T) {
	for attempt, limit := range map[int]time.Duration{
		1: firstWait, 2: 2 * firstWait, 3: 4 * firstWait, 5: maxWait, 1000: maxWait,
	} {
		var longest time.Duration
		for range 1000 {
			w := retryWait(attempt)
			if w < 0 || w >= limit {
				t.Fatalf("wait after attempt %d = %v, want less than %v", attempt, w, limit)
			}
			longest = max(longest, w)
		}
		if longest < limit/2 {
			t.Errorf("longest of 1000 waits after attempt %d = %v, want close to %v", attempt, longest, limit)
		}
	}
}

// conflicting renders an entry like plain, but fails with the SQLSTATE while
// *left is above zero. The error reaches the retry loop exactly like one from
// PostgreSQL, after all the writes of the attempt.
func conflicting(code string, left *int) EntryRenderer {
	return EntryRenderer{Failure: plain.Failure, Created: func(e Entry) (Response, error) {
		if *left > 0 {
			*left--
			return Response{}, &pgconn.PgError{Code: code, Message: "forced by the test"}
		}
		return plain.Created(e)
	}}
}

// Spec W5-04, A3: when every attempt meets a conflict, the mutation gives up,
// nothing is stored, and the same key works afterwards.
func TestRetriesExhausted(t *testing.T) {
	p := newPoster(t, Config{Strategy: Serializable, Attempts: 5})
	in := p.input(p.bank, p.sales, 100)
	failures := 5
	if _, err := p.s.PostEntry(context.Background(), p.idem("k"), in, conflicting(serializationFailure, &failures)); !errors.Is(err, ErrRetriesExhausted) {
		t.Fatalf("err = %v, want ErrRetriesExhausted", err)
	}
	if failures != 0 {
		t.Errorf("%d of 5 forced failures left: too few attempts", failures)
	}
	if got, want := p.s.Stats(), (Stats{SerializationFailures: 5, RetriesExhausted: 1}); got != want {
		t.Errorf("stats = %+v, want %+v", got, want)
	}
	if n := query[int](t, `select (select count(*) from entries where tenant_id = $1) + (select count(*) from outbox where tenant_id = $1)
		+ (select count(*) from idempotency_keys where tenant_id = $1 and status = 'completed')::int`, p.tenant); n != 0 {
		t.Errorf("%d rows stored, want none", n)
	}
	if resp := p.mustPost("k", in); resp.Replayed {
		t.Error("the failure was remembered")
	}
	p.checkBooks()
}

// One conflict fewer than the limit, of either kind, is not visible outside.
func TestRetrySucceedsOnLastAttempt(t *testing.T) {
	for _, code := range []string{serializationFailure, deadlockDetected} {
		p := newPoster(t, Config{Strategy: Serializable, Attempts: 3})
		failures := 2
		resp, err := p.s.PostEntry(context.Background(), p.idem("k"), p.input(p.bank, p.sales, 100), conflicting(code, &failures))
		if err != nil || resp.Status != 201 || p.entries() != 1 {
			t.Errorf("%s: %+v, %v, %d entries; want 201 and one entry", code, resp, err, p.entries())
		}
		p.checkBooks()
	}
}

// ADR-0001: under lock first a deadlock is a bug, so it is not hidden by a retry.
func TestLockFirstDoesNotRetry(t *testing.T) {
	p := newPoster(t, Config{Strategy: LockFirst})
	failures := 1
	_, err := p.s.PostEntry(context.Background(), p.idem("k"), p.input(p.bank, p.sales, 100), conflicting(deadlockDetected, &failures))
	wantCode(t, err, deadlockDetected)
}

// A client that goes away ends the wait between two attempts.
func TestRetryStopsWithTheClient(t *testing.T) {
	p := newPoster(t, Config{Strategy: Serializable, Attempts: 1000})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	failures := 1000
	start := time.Now()
	_, err := p.s.PostEntry(ctx, p.idem("k"), p.input(p.bank, p.sales, 100), conflicting(serializationFailure, &failures))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("err = %v after %v, want the deadline", err, time.Since(start))
	}
}

// beforeCommit is a Hooks that runs a function before each COMMIT.
type beforeCommit func()

func (f beforeCommit) BeforeCommit(context.Context, uint32) { f() }
func (beforeCommit) AfterCommit(context.Context)            {}

// Spec W5-04, A4: PostgreSQL finds this conflict only at COMMIT. When every
// statement of the posting has succeeded, another SERIALIZABLE transaction
//   - reads the wallet's balance row, which the posting has changed, so it
//     must come before the posting, and
//   - closes February, which the posting has read as open, so it must come
//     after the posting.
//
// Both cannot be true, and the other one commits first. The posting has only
// COMMIT left to fail at.
func TestConflictAtCommitIsRetried(t *testing.T) {
	var p poster
	attempts := 0
	p = newPoster(t, Config{Strategy: Serializable, Hooks: beforeCommit(func() {
		attempts++
		if attempts > 1 {
			return
		}
		ctx := context.Background()
		tx, err := testdb.Pool(t, testdb.App).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`select set_config('app.tenant_id', $1, true)`, []any{p.tenant.String()}},
			{`select debits_posted from account_balances where account_id = $1`, []any{p.bank}},
			{`insert into period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
				values ($1, $2, '2026-02-28', clock_timestamp(), 'test')`, []any{p.tenant, p.ledger}},
		} {
			if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
				t.Errorf("%s: %v", q.sql, err)
				return
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("the other transaction must win: %v", err)
		}
	})})
	p.mustPost("k", p.input(p.bank, p.sales, 100)) // dated in March
	if attempts != 2 || p.s.Stats().SerializationFailures != 1 {
		t.Errorf("COMMIT was reached %d times with %+v, want 2 times and one failure", attempts, p.s.Stats())
	}
	if n := p.entries(); n != 1 {
		t.Errorf("%d entries, want 1", n)
	}
	p.checkBooks()
}

// Spec W5-04, A2: an entry that took its snapshot before a close, and then
// waited for it, must not get into the closed period (invariant 7).
func TestStaleSnapshotSeesClose(t *testing.T) {
	for name, start := range map[string]func(p poster) func() <-chan result{
		"post": func(p poster) func() <-chan result {
			return func() <-chan result { return p.start("k", p.input(p.bank, p.sales, 100)) }
		},
		"commit": func(p poster) func() <-chan result {
			pending := p.mustReserve("hold", p.bank, p.sales, 100)
			return func() <-chan result { return p.startResolve("k", ledger.KindCommit, pending) }
		},
		"reverse": func(p poster) func() <-chan result {
			original := p.mustPostID("post", p.bank, p.sales, 100)
			return func() <-chan result { return p.startReverse("k", original) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPoster(t, Config{Strategy: Serializable})
			mutation := start(p)
			before := p.entries()

			paused, resumed := make(chan struct{}), make(chan struct{})
			closed := p.startClose("close", endOfMarch, CloseRenderer{Failure: closing.Failure, Closed: func(c PeriodClose) (Response, error) {
				close(paused) // the close is written, but not committed
				<-resumed
				return closing.Closed(c)
			}})
			<-paused
			r := mutation()
			p.waitLedgerLock("ShareLock", r)
			close(resumed)

			if r := <-closed; r.err != nil || r.resp.Status != 201 {
				t.Fatalf("close: %+v, want 201", r)
			}
			if r := <-r; r.err != nil || r.resp.Status != 409 {
				t.Errorf("%s: %+v, want 409", name, r)
			}
			if n := p.entries(); n != before {
				t.Errorf("%d entries, want %d", n, before)
			}
			if n := p.s.Stats().SerializationFailures; n < 1 {
				t.Error("no serialization failure: the test did not reach the case it is for")
			}
		})
	}
}

// Spec W5-04, S5: the balance rows are updated, and so locked, in ascending
// account id. This is TestLockBalancesOrder for this strategy, whose posting
// holds no lock before the update.
func TestUpdateBalancesInOrder(t *testing.T) {
	p := newPoster(t, Config{Strategy: Serializable})
	ids := []uuid.UUID{p.bank, p.sales}
	if strings.Compare(ids[0].String(), ids[1].String()) > 0 {
		ids[0], ids[1] = ids[1], ids[0]
	}
	for _, held := range []int{0, 1} {
		_, commit := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, ids[held])
		r := p.start("k"+ids[held].String(), p.input(p.bank, p.sales, 1))
		waitBlocked(t, 1)
		other := execAs(t, p.tenant, `select 1 from account_balances where account_id = $1 for update nowait`, ids[1-held])
		// Waiting for the first row, the posting holds nothing. Waiting for
		// the second, it holds the first.
		if free := other == nil; free != (held == 0) {
			t.Errorf("row %d held: lock error on the other row = %v", held, other)
		}
		commit()
		if r := <-r; r.err != nil || r.resp.Status != 201 {
			t.Errorf("post: %+v", r)
		}
	}
}
