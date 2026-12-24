package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/telemetry/telemetrytest"
	"github.com/pixmania2/bahi/internal/testdb"
)

// newBusyPoster returns a poster whose store has one connection, and a
// function that takes it. The function it returns gives it back.
func newBusyPoster(t *testing.T, cfg Config) (p poster, take func() (release func())) {
	t.Helper()
	p = newPoster(t, cfg)
	poolCfg := testdb.PoolConfig(t, testdb.App)
	poolCfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if p.s, err = New(pool, cfg); err != nil {
		t.Fatal(err)
	}
	return p, func() func() {
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			t.Error(err)
			return func() {}
		}
		return conn.Release
	}
}

// Every way into the database gives up when no connection becomes free. The
// posting never claimed its key, so the same key works afterwards.
func TestPoolTimeout(t *testing.T) {
	rec := telemetrytest.New(t)
	p, take := newBusyPoster(t, Config{AcquireTimeout: 100 * time.Millisecond, Telemetry: rec.Telemetry})
	in := p.input(p.bank, p.sales, 100)
	release := take()

	ctx := context.Background()
	for name, call := range map[string]func() error{
		"transaction": func() error { return p.s.InTenantTx(ctx, p.tenant, func(pgx.Tx) error { return nil }) },
		"key lookup":  func() error { _, err := p.s.APIKeyByHash(ctx, make([]byte, 32)); return err },
		"read":        func() error { _, err := p.s.Balance(ctx, p.tenant, p.bank); return err },
		"posting":     func() error { _, err := p.s.PostEntry(ctx, p.idem("k"), in, plain); return err },
	} {
		start := time.Now()
		if err := call(); !errors.Is(err, ErrPoolTimeout) {
			t.Errorf("%s: err = %v, want ErrPoolTimeout", name, err)
		}
		if took := time.Since(start); took < 100*time.Millisecond || took > 2*time.Second {
			t.Errorf("%s: gave up after %v, want about 100 ms", name, took)
		}
	}
	if n := rec.Count("bahi_db_pool_acquire_timeouts_total"); n != 4 {
		t.Errorf("%d timeouts counted, want 4", n)
	}

	release()
	if resp := p.mustPost("k", in); resp.Replayed {
		t.Error("the posting that timed out left an outcome behind")
	}
}

// A mutation takes a second connection after it has claimed its key. If that
// one does not come, the claim is released, so the same key works afterwards.
func TestPoolTimeoutAfterClaimReleasesKey(t *testing.T) {
	p, take := newBusyPoster(t, Config{AcquireTimeout: 500 * time.Millisecond})
	in := p.input(p.bank, p.sales, 100)
	release := take()

	// The pool serves waiters in order. The posting asks first and gets the
	// connection for its claim. The other user is next, and keeps it until
	// the posting has given up and is waiting to release its claim.
	posting := p.start("k", in)
	time.Sleep(100 * time.Millisecond)
	other := make(chan struct{})
	go func() {
		defer close(other)
		giveBack := take()
		time.Sleep(700 * time.Millisecond)
		giveBack()
	}()
	time.Sleep(100 * time.Millisecond)
	release()

	if r := <-posting; !errors.Is(r.err, ErrPoolTimeout) {
		t.Fatalf("%+v, want ErrPoolTimeout", r)
	}
	<-other
	if n := query[int](t, `select count(*) from idempotency_keys where tenant_id = $1 and key = 'k'`, p.tenant); n != 1 {
		t.Errorf("%d key rows, want 1: the posting was meant to time out after its claim", n)
	}
	if n := p.entries(); n != 0 {
		t.Errorf("%d entries, want none", n)
	}
	if resp := p.mustPost("k", in); resp.Replayed {
		t.Error("the posting that timed out left an outcome behind")
	}
}

// The limit is on the wait for a connection, not on the work done with it.
func TestPoolTimeoutDoesNotLimitWork(t *testing.T) {
	p, _ := newBusyPoster(t, Config{AcquireTimeout: 100 * time.Millisecond})
	err := p.s.InTenantTx(context.Background(), p.tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `select pg_sleep(0.3)`)
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

// Someone else ended the wait: this is not a busy pool.
func TestPoolWaitEndedByCaller(t *testing.T) {
	rec := telemetrytest.New(t)
	p, take := newBusyPoster(t, Config{Telemetry: rec.Telemetry})
	defer take()()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := p.s.InTenantTx(ctx, p.tenant, func(pgx.Tx) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrPoolTimeout) {
		t.Errorf("err = %v, want the caller's deadline and not ErrPoolTimeout", err)
	}
	if n := rec.Count("bahi_db_pool_acquire_timeouts_total"); n != 0 {
		t.Errorf("%d timeouts counted, want 0", n)
	}
}

// ErrPoolTimeout means "nothing was stored". A clean-up that times out must
// not say that about the attempt before it, whose outcome may be unknown.
func TestReleaseHidesPoolTimeout(t *testing.T) {
	p, take := newBusyPoster(t, Config{AcquireTimeout: 50 * time.Millisecond})
	defer take()()
	err := p.s.release(context.Background(), p.idem("k"), newID(t))
	if err == nil || errors.Is(err, ErrPoolTimeout) {
		t.Errorf("err = %v, want an error that is not ErrPoolTimeout", err)
	}
}
