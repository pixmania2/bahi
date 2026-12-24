package store

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/telemetry/telemetrytest"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W6-02: what the store reports.

func strategyLabel(s Strategy) attribute.KeyValue { return attribute.String("strategy", string(s)) }

func lockLabel(lock string) attribute.KeyValue { return attribute.String("lock", lock) }

func TestRetryIsCounted(t *testing.T) {
	for code, reason := range map[string]string{serializationFailure: "serialization", deadlockDetected: "deadlock"} {
		rec := telemetrytest.New(t)
		p := newPoster(t, Config{Strategy: Serializable, Telemetry: rec.Telemetry})
		failures := 1
		resp, err := p.s.PostEntry(context.Background(), p.idem("k"), p.input(p.bank, p.sales, 100), conflicting(code, &failures))
		if err != nil || resp.Status != 201 {
			t.Fatalf("%+v, %v", resp, err)
		}
		if n := rec.Count("bahi_tx_retries_total", strategyLabel(Serializable), attribute.String("reason", reason)); n != 1 {
			t.Errorf("%s: %d retries counted, want 1", reason, n)
		}
		spans := rec.Spans("tx")
		if len(spans) != 2 {
			t.Fatalf("%s: %d tx spans, want one per attempt", reason, len(spans))
		}
		for i, s := range spans {
			if a := telemetrytest.Attributes(s); a["attempt"] != int64(i+1) || a["strategy"] != "serializable" {
				t.Errorf("span %d has %v", i, a)
			}
		}
		if spans[0].Status().Code != codes.Error || spans[0].Status().Description != "" || spans[1].Status().Code == codes.Error {
			t.Errorf("status of the attempts = %+v, %+v", spans[0].Status(), spans[1].Status())
		}
	}
}

// Attempts that all fail are one retry fewer than attempts, and one give-up.
func TestExhaustedRetriesAreCounted(t *testing.T) {
	rec := telemetrytest.New(t)
	p := newPoster(t, Config{Strategy: Serializable, Attempts: 3, Telemetry: rec.Telemetry})
	failures := 3
	if _, err := p.s.PostEntry(context.Background(), p.idem("k"), p.input(p.bank, p.sales, 100), conflicting(serializationFailure, &failures)); err == nil {
		t.Fatal("want an error")
	}
	if n := rec.Count("bahi_tx_retries_total", strategyLabel(Serializable), attribute.String("reason", "serialization")); n != 2 {
		t.Errorf("%d retries, want 2", n)
	}
	if n := rec.Count("bahi_tx_retry_exhausted_total", strategyLabel(Serializable)); n != 1 {
		t.Errorf("%d give-ups, want 1", n)
	}
}

// ADR-0001: a deadlock under lock first is not retried, but it is counted.
func TestDeadlockUnderLockFirstIsCounted(t *testing.T) {
	rec := telemetrytest.New(t)
	p := newPoster(t, Config{Strategy: LockFirst, Telemetry: rec.Telemetry})
	failures := 1
	_, err := p.s.PostEntry(context.Background(), p.idem("k"), p.input(p.bank, p.sales, 100), conflicting(deadlockDetected, &failures))
	wantCode(t, err, deadlockDetected)
	if n := rec.Count("bahi_tx_deadlocks_total", strategyLabel(LockFirst)); n != 1 {
		t.Errorf("%d deadlocks counted, want 1", n)
	}
	if n := rec.Count("bahi_tx_retries_total", strategyLabel(LockFirst), attribute.String("reason", "deadlock")); n != 0 {
		t.Errorf("%d retries counted, want none", n)
	}
}

// A counter must exist before its first event, or its first rise is invisible.
func TestCountersStartAtZero(t *testing.T) {
	rec := telemetrytest.New(t)
	newStore(t, Config{Strategy: Serializable, Telemetry: rec.Telemetry})
	got := map[string]int{}
	for _, p := range rec.Points() {
		if p.Count != 0 {
			t.Errorf("%+v, want 0", p)
		}
		got[p.Metric]++
	}
	for metric, series := range map[string]int{
		"bahi_tx_retries_total": 2, "bahi_tx_retry_exhausted_total": 1, "bahi_tx_deadlocks_total": 1, "bahi_idempotent_replays_total": 1,
	} {
		if got[metric] != series {
			t.Errorf("%s has %d time series, want %d", metric, got[metric], series)
		}
	}
}

// A posting that waits 200 ms for a balance row reports that wait, in the
// histogram and on the span, below the span of the transaction.
func TestLockWaitIsMeasured(t *testing.T) {
	rec := telemetrytest.New(t)
	p := newPoster(t, Config{Strategy: LockFirst, Telemetry: rec.Telemetry})
	_, release := p.holdTx(`select 1 from account_balances where account_id = $1 for update`, p.bank)
	const held = 200 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := p.post("k", p.input(p.bank, p.sales, 100))
		done <- err
	}()
	// The posting starts within a few milliseconds, so it waits most of this.
	time.Sleep(held)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if n := rec.Count("bahi_lock_wait_seconds", lockLabel("ledger")); n != 1 {
		t.Errorf("%d waits for the ledger lock, want 1", n)
	}
	if n := rec.Count("bahi_lock_wait_seconds", lockLabel("balances")); n != 1 {
		t.Errorf("%d waits for balance locks, want 1", n)
	}
	for _, pt := range rec.Points() {
		if v, _ := pt.Labels.Value("lock"); v.AsString() == "balances" && pt.Sum < held.Seconds()/2 {
			t.Errorf("the wait for balance locks was %.3f s, want about %v", pt.Sum, held)
		}
	}
	tx, balances, ledgerLock := rec.Spans("tx"), rec.Spans("lock.balances"), rec.Spans("lock.ledger")
	if len(tx) != 1 || len(balances) != 1 || len(ledgerLock) != 1 {
		t.Fatalf("%d tx, %d lock.balances, %d lock.ledger spans; want one each", len(tx), len(balances), len(ledgerLock))
	}
	if balances[0].Parent().SpanID() != tx[0].SpanContext().SpanID() {
		t.Error("lock.balances is not below tx")
	}
	a := telemetrytest.Attributes(balances[0])
	if wait, _ := a["wait_ms"].(float64); wait < 100 || a["accounts"] != int64(2) {
		t.Errorf("lock.balances has %v, want 2 accounts and a wait of about 200 ms", a)
	}
}

// SERIALIZABLE reads the balances without a lock, so there is no wait to
// report. The ledger lock is the same.
func TestSerializableReportsNoBalanceLock(t *testing.T) {
	rec := telemetrytest.New(t)
	p := newPoster(t, Config{Strategy: Serializable, Telemetry: rec.Telemetry})
	p.mustPost("k", p.input(p.bank, p.sales, 100))
	if n := rec.Count("bahi_lock_wait_seconds", lockLabel("balances")); n != 0 {
		t.Errorf("%d waits for balance locks, want none", n)
	}
	if n := rec.Count("bahi_lock_wait_seconds", lockLabel("ledger")); n < 1 {
		t.Error("no wait for the ledger lock")
	}
}

func TestCloseReportsTheExclusiveLock(t *testing.T) {
	rec := telemetrytest.New(t)
	p := newPoster(t, Config{Telemetry: rec.Telemetry})
	date, _ := ledger.ParseDate(testDate)
	resp, err := p.s.ClosePeriod(context.Background(), p.idem("k"), CloseInput{LedgerID: p.ledger, ClosedThrough: date, ClosedBy: "test"},
		CloseRenderer{Failure: plain.Failure, Closed: func(PeriodClose) (Response, error) { return Response{Status: 201, Body: []byte(`"ok"`)}, nil }})
	if err != nil || resp.Status != 201 {
		t.Fatalf("%+v, %v", resp, err)
	}
	if n := rec.Count("bahi_lock_wait_seconds", lockLabel("ledger_exclusive")); n != 1 {
		t.Errorf("%d waits for the exclusive lock, want 1", n)
	}
}

func TestReplayIsCounted(t *testing.T) {
	rec := telemetrytest.New(t)
	p := newPoster(t, Config{Telemetry: rec.Telemetry})
	in := p.input(p.bank, p.sales, 100)
	for i, want := range []int64{0, 1, 2} {
		p.mustPost("k", in)
		if n := rec.Count("bahi_idempotent_replays_total"); n != want {
			t.Errorf("after request %d: %d replays, want %d", i+1, n, want)
		}
	}
}

func TestPoolIsMeasured(t *testing.T) {
	rec := telemetrytest.New(t)
	cfg := testdb.PoolConfig(t, testdb.App)
	cfg.MaxConns = 1
	pool, err := NewPool(context.Background(), cfg, rec.Telemetry)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s, err := New(pool, Config{})
	if err != nil {
		t.Fatal(err)
	}
	tenant := testdb.NewTenant(t)
	transact := func(tenant uuid.UUID, fn func(pgx.Tx) error) {
		t.Helper()
		if err := s.InTenantTx(context.Background(), tenant, fn); err != nil {
			t.Error(err)
		}
	}
	done := make(chan struct{})
	transact(tenant, func(pgx.Tx) error {
		if n := rec.Count("bahi_db_pool_in_use"); n != 1 {
			t.Errorf("%d connections in use, want 1", n)
		}
		// The only connection is taken, so this one has to wait.
		go func() { defer close(done); transact(tenant, func(pgx.Tx) error { return nil }) }()
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	<-done
	for _, p := range rec.Points() {
		if p.Metric == "bahi_db_pool_acquire_wait_seconds" && (p.Count != 2 || p.Sum < 0.1) {
			t.Errorf("%d waits, %.3f s in total; want 2, one of them about 200 ms", p.Count, p.Sum)
		}
	}
	if n := rec.Count("bahi_db_pool_acquire_wait_seconds"); n != 2 {
		t.Errorf("%d waits recorded, want 2", n)
	}
}
