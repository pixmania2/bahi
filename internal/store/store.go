package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/telemetry"
)

// Default timeouts for every transaction InTenantTx opens.
const (
	// DefaultAcquireTimeout is how long a caller may wait for a connection
	// from the pool. It equals the lock timeout: both mean "the ledger is
	// busy", and both answer 503.
	DefaultAcquireTimeout = 5 * time.Second
	// DefaultLockTimeout is how long a statement may wait for a row lock
	// before PostgreSQL cancels it (owner decision T1 in the W3-01 spec).
	DefaultLockTimeout = 5 * time.Second
	// DefaultStatementTimeout caps any one statement (design §11, threat T6).
	// It is longer than the lock timeout so that a lock wait surfaces as a
	// lock timeout, not a statement timeout.
	DefaultStatementTimeout = 10 * time.Second
)

// Config holds the settings of a Store. A zero field means "use the
// default".
type Config struct {
	AcquireTimeout   time.Duration
	LockTimeout      time.Duration
	StatementTimeout time.Duration
	// Lease is how long an attempt holds an idempotency key (DefaultLease).
	Lease time.Duration
	// Strategy is how concurrent mutations are kept apart (LockFirst).
	Strategy Strategy
	// Attempts is how often Serializable runs a mutation (DefaultAttempts).
	Attempts int
	// Telemetry records retries, lock waits and replays (nil: nothing is).
	Telemetry *telemetry.Telemetry
	// Hooks is for the fault tests only. Leave it nil.
	Hooks Hooks
}

// ErrNoTenant is returned by InTenantTx for the zero tenant id. The database
// would fail closed anyway (no rows visible, no insert passes); refusing
// early gives a clear error instead of an empty result.
var ErrNoTenant = errors.New("store: tenant id is required")

// ErrPoolTimeout: no database connection became free in time. The transaction
// that needed it never began, so it stored nothing.
var ErrPoolTimeout = errors.New("store: timed out waiting for a database connection")

// Store is the only code allowed to open database transactions. Everything
// that reads or writes tenant data goes through InTenantTx, so the tenant
// setting can never be forgotten.
type Store struct {
	pool     *pgxpool.Pool
	cfg      Config
	strategy strategy // the one that cfg.Strategy names
	counters counters
}

// New returns a Store over pool. The pool must log in as bahi_app, the role
// that row-level security applies to.
func New(pool *pgxpool.Pool, cfg Config) (*Store, error) {
	if cfg.AcquireTimeout == 0 {
		cfg.AcquireTimeout = DefaultAcquireTimeout
	}
	if cfg.LockTimeout == 0 {
		cfg.LockTimeout = DefaultLockTimeout
	}
	if cfg.StatementTimeout == 0 {
		cfg.StatementTimeout = DefaultStatementTimeout
	}
	if cfg.Lease == 0 {
		cfg.Lease = DefaultLease
	}
	if cfg.Strategy == "" {
		cfg.Strategy = LockFirst
	}
	if cfg.Attempts == 0 {
		cfg.Attempts = DefaultAttempts
	}
	if cfg.Attempts < 0 {
		return nil, fmt.Errorf("store: the number of attempts must not be negative (%d)", cfg.Attempts)
	}
	if cfg.Telemetry == nil {
		cfg.Telemetry = telemetry.Off()
	}
	strategy, ok := strategies[cfg.Strategy]
	if !ok {
		return nil, fmt.Errorf("store: unknown concurrency strategy %q, want one of: %s", cfg.Strategy, strategyNames())
	}
	if cfg.AcquireTimeout < 0 {
		return nil, fmt.Errorf("store: the acquire timeout must not be negative (%v)", cfg.AcquireTimeout)
	}
	if cfg.Lease < 0 {
		return nil, fmt.Errorf("store: the lease must not be negative (%v)", cfg.Lease)
	}
	// PostgreSQL timeouts are whole milliseconds and 0 there means "no
	// limit", so anything under a millisecond would silently disable them.
	if cfg.LockTimeout < time.Millisecond || cfg.StatementTimeout < time.Millisecond {
		return nil, fmt.Errorf("store: timeouts must be at least 1ms (lock %v, statement %v)",
			cfg.LockTimeout, cfg.StatementTimeout)
	}
	cfg.Telemetry.InitStrategy(context.Background(), string(cfg.Strategy))
	return &Store{pool: pool, cfg: cfg, strategy: strategy.observed(cfg.Telemetry)}, nil
}

// InTenantTx runs fn in one READ COMMITTED transaction scoped to tenantID.
// Mutations of the journal use withStrategy instead.
//
// Steps, in order:
//  1. Take a connection, or give up with ErrPoolTimeout. Begin the transaction.
//  2. In one statement, set app.tenant_id, lock_timeout and
//     statement_timeout with set_config(..., true). The true makes each
//     setting transaction-local: PostgreSQL drops it at COMMIT or ROLLBACK,
//     so the pooled connection goes back to the pool with no tenant on it.
//  3. Run fn with the transaction.
//  4. Commit if fn returned nil; otherwise roll back and return fn's error.
//
// If fn panics the deferred rollback still runs, then the panic continues.
// fn must not commit or roll back the transaction itself.
func (s *Store) InTenantTx(ctx context.Context, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	return s.inTenantTx(ctx, tenantID, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

// inTenantReadTx is InTenantTx for reads that need more than one statement.
//
// REPEATABLE READ makes every statement see the same snapshot, so a posting
// that commits between two of them cannot appear in one and not the other.
// It never waits for a posting and, because the transaction only reads, it
// can never fail with a serialization error. READ ONLY makes the database
// refuse any write.
func (s *Store) inTenantReadTx(ctx context.Context, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	return s.inTenantTx(ctx, tenantID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func (s *Store) inTenantTx(ctx context.Context, tenantID uuid.UUID, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	if tenantID == uuid.Nil {
		return ErrNoTenant
	}

	conn, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	// Deferred functions run last to first, so the connection goes back to
	// the pool after the rollback below.
	defer conn.Release()

	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	// Rollback after a successful Commit does nothing, so this is safe on
	// every path and is what cleans up after an error or a panic in fn.
	defer func() { _ = tx.Rollback(ctx) }()

	// The values are bind parameters ($1..$3), never formatted into the SQL
	// text. SET and SET LOCAL cannot take parameters; set_config can.
	_, err = tx.Exec(ctx,
		`select set_config('app.tenant_id', $1, true),
		        set_config('lock_timeout', $2, true),
		        set_config('statement_timeout', $3, true)`,
		tenantID.String(), millis(s.cfg.LockTimeout), millis(s.cfg.StatementTimeout))
	if err != nil {
		return fmt.Errorf("store: set transaction settings: %w", err)
	}

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

// acquire takes a connection from the pool. The caller must release it.
//
// The time limit covers only the wait. It ends when acquire returns, so it
// does not cut short the work that follows on the connection.
func (s *Store) acquire(ctx context.Context) (*pgxpool.Conn, error) {
	waitCtx, cancel := context.WithTimeout(ctx, s.cfg.AcquireTimeout)
	defer cancel()
	conn, err := s.pool.Acquire(waitCtx)
	if err == nil {
		return conn, nil
	}
	// waitCtx also ends when ctx does: the client left, or the caller set a
	// shorter limit. Only our own limit means that the pool is too busy.
	if ctx.Err() == nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		s.cfg.Telemetry.AcquireTimedOut(ctx)
		return nil, fmt.Errorf("%w: %w", ErrPoolTimeout, err)
	}
	return nil, fmt.Errorf("store: acquire connection: %w", err)
}

// millis formats d as a PostgreSQL duration in milliseconds, e.g. "5000ms".
func millis(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}
