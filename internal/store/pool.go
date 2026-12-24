package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/telemetry"
)

// NewPool creates a connection pool that reports its use to tel. It does not
// connect yet, so it succeeds even if the database is down.
func NewPool(ctx context.Context, cfg *pgxpool.Config, tel *telemetry.Telemetry) (*pgxpool.Pool, error) {
	cfg = cfg.Copy()
	cfg.ConnConfig.Tracer = acquireTracer{tel}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := tel.ObservePool(func() int64 { return int64(pool.Stat().AcquiredConns()) }); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// acquireTracer measures how long the pool takes to hand out a connection.
// pgx finds the two Acquire methods by itself, but the field that holds the
// tracer needs a pgx.QueryTracer, so the two Query methods are there and do
// nothing.
type acquireTracer struct{ tel *telemetry.Telemetry }

var _ pgxpool.AcquireTracer = acquireTracer{} // fails to compile if a method is missing

type acquireStart struct{} // context key

func (acquireTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, acquireStart{}, time.Now())
}

func (a acquireTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if start, ok := ctx.Value(acquireStart{}).(time.Time); ok {
		a.tel.AcquireWaited(ctx, time.Since(start))
	}
}

func (acquireTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (acquireTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
