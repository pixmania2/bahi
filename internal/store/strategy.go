package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
	"github.com/pixmania2/bahi/internal/telemetry"
)

// Strategy names a way to keep concurrent mutations apart (ADR-0001). It is
// chosen once, in Config, for the life of a Store.
type Strategy string

const (
	// LockFirst is the default: READ COMMITTED, and every mutation locks the
	// balance rows it needs before it reads them.
	LockFirst Strategy = "lock"
	// Serializable is the comparison for the benchmark: SERIALIZABLE, no
	// balance locks, and a mutation that PostgreSQL cancels because of a
	// conflict runs again (spec W5-04).
	Serializable Strategy = "serializable"
)

// strategy is what differs between the strategies. The rest of the write
// path is shared.
type strategy struct {
	isolation pgx.TxIsoLevel
	// retry is true if a conflict is part of normal work, so the mutation
	// runs again. Under LockFirst a deadlock means that a code path takes its
	// locks in the wrong order (ADR-0001). It must be seen, not retried.
	retry bool
	// locksBalances is true if readBalances locks the rows, so that its time
	// is a lock wait.
	locksBalances bool

	// lockLedger is the ledger lock of a posting (step P3).
	lockLedger func(ctx context.Context, q *db.Queries, id uuid.UUID) (bool, error)
	// readBalances returns the balance rows of the accounts (P5), and
	// moveBalances moves them from before to after (P7).
	readBalances func(ctx context.Context, q *db.Queries, ids []uuid.UUID) (map[ledger.AccountID]ledger.Balance, error)
	moveBalances func(ctx context.Context, q *db.Queries, before, after map[ledger.AccountID]ledger.Balance) error
}

// strategies has one entry for each value of Config.Strategy. A build with
// the racetest tag adds the broken ones (strategy_racy.go).
var strategies = map[Strategy]strategy{
	LockFirst: {
		isolation:     pgx.ReadCommitted,
		locksBalances: true,
		lockLedger:    lockLedger,
		readBalances:  lockBalances,
		moveBalances:  updateBalances,
	},
	Serializable: {
		isolation:    pgx.Serializable,
		retry:        true,
		lockLedger:   lockLedgerFresh,
		readBalances: readBalances,
		moveBalances: updateBalancesInOrder,
	},
}

// observed returns the strategy with its lock waits recorded by tel.
func (st strategy) observed(tel *telemetry.Telemetry) strategy {
	lock, read := st.lockLedger, st.readBalances
	st.lockLedger = func(ctx context.Context, q *db.Queries, id uuid.UUID) (bool, error) {
		ctx, end := tel.StartLock(ctx, telemetry.LedgerShared, 0)
		found, err := lock(ctx, q, id)
		end(err)
		return found, err
	}
	if st.locksBalances {
		st.readBalances = func(ctx context.Context, q *db.Queries, ids []uuid.UUID) (map[ledger.AccountID]ledger.Balance, error) {
			ctx, end := tel.StartLock(ctx, telemetry.Balances, len(ids))
			balances, err := read(ctx, q, ids)
			end(err)
			return balances, err
		}
	}
	return st
}

// strategyNames lists the known strategies for an error message.
func strategyNames() string {
	var names []string
	for s := range strategies {
		names = append(names, string(s))
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// Retry limits of spec W5-04, Q2.
const (
	// DefaultAttempts is how often a mutation runs, the first time included,
	// before it gives up with ErrRetriesExhausted.
	DefaultAttempts = 10
	// The wait before the next attempt is random, from zero up to a limit.
	// The limit starts at firstWait and doubles each time, up to maxWait.
	firstWait = 40 * time.Millisecond
	maxWait   = 500 * time.Millisecond
)

// ErrRetriesExhausted: every attempt met a conflict with another
// transaction. Nothing was stored, so a retry with the same key runs afresh.
var ErrRetriesExhausted = errors.New("store: gave up after repeated conflicts")

// SQLSTATEs that mean "this transaction was rolled back because of another
// one; run it again".
const (
	serializationFailure = "40001"
	deadlockDetected     = "40P01"
)

// Stats counts conflicts since the Store was created.
type Stats struct {
	SerializationFailures int64 // attempts that ended with 40001
	Deadlocks             int64 // attempts that ended with 40P01
	RetriesExhausted      int64 // mutations that gave up
}

// counters is the live form of Stats. Requests raise them concurrently.
type counters struct{ serialization, deadlock, exhausted atomic.Int64 }

// Stats returns the current counts. The service exports its own metrics
// (package telemetry); this is for tests.
func (s *Store) Stats() Stats {
	return Stats{
		SerializationFailures: s.counters.serialization.Load(),
		Deadlocks:             s.counters.deadlock.Load(),
		RetriesExhausted:      s.counters.exhausted.Load(),
	}
}

// withStrategy runs fn in a transaction at the strategy's isolation level.
// If the strategy retries, a conflict makes it start again from the
// beginning, with a new transaction.
//
// The loop is around the whole transaction, COMMIT included, because under
// SERIALIZABLE PostgreSQL may find the conflict only at COMMIT. Running it
// again cannot do the work twice: both codes mean that the transaction was
// rolled back. An error that does not say so, such as a lost connection, is
// never retried here.
//
// fn gets the context of the attempt, which carries its span. It may run several
// times, so it must not change anything outside the
// transaction that a second run would not simply overwrite.
func (s *Store) withStrategy(ctx context.Context, tenant uuid.UUID, fn func(context.Context, pgx.Tx) error) error {
	for attempt := 1; ; attempt++ {
		txCtx, end := s.cfg.Telemetry.StartTx(ctx, string(s.cfg.Strategy), attempt)
		err := s.inTenantTx(txCtx, tenant, pgx.TxOptions{IsoLevel: s.strategy.isolation},
			func(tx pgx.Tx) error { return fn(txCtx, tx) })
		end(err)
		// Counted under every strategy: a deadlock under LockFirst is a bug
		// that must be seen (ADR-0001).
		reason, conflict := s.countConflict(ctx, err)
		if !s.strategy.retry || !conflict {
			return err
		}
		if attempt >= s.cfg.Attempts {
			s.counters.exhausted.Add(1)
			s.cfg.Telemetry.RetriesExhausted(ctx, string(s.cfg.Strategy))
			return fmt.Errorf("%w (%d attempts): %w", ErrRetriesExhausted, attempt, err)
		}
		// Whichever comes first: the wait is over, or the client is gone.
		select {
		case <-time.After(retryWait(attempt)):
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		}
		s.cfg.Telemetry.Retried(ctx, string(s.cfg.Strategy), reason)
	}
}

// countConflict reports whether err is a conflict and which one, and counts it.
func (s *Store) countConflict(ctx context.Context, err error) (telemetry.Reason, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return "", false
	}
	switch pgErr.Code {
	case serializationFailure:
		s.counters.serialization.Add(1)
		return telemetry.Serialization, true
	case deadlockDetected:
		s.counters.deadlock.Add(1)
		s.cfg.Telemetry.Deadlocked(ctx, string(s.cfg.Strategy))
		return telemetry.Deadlock, true
	}
	return "", false
}

// retryWait picks the wait after the given attempt. It is random so that
// transactions that met once do not meet again at the next attempt.
func retryWait(attempt int) time.Duration {
	limit := firstWait
	for i := 1; i < attempt && limit < maxWait; i++ {
		limit *= 2
	}
	return rand.N(min(limit, maxWait)) // #nosec G404 -- spreads load, not a secret
}
