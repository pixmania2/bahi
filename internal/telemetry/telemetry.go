// Package telemetry defines every metric and span of Bahi (design §12) and
// sends them to an OpenTelemetry collector.
//
// All names and labels are in this package, so that one place shows what
// leaves the process. Two rules hold for all of it:
//
//   - No metric label takes an unbounded value. Each distinct value is a new
//     time series, so a tenant or account id as a label would grow without
//     limit.
//   - No span carries a tenant id, an account id, an amount, or text from a
//     request or a database error (design §11, threat T7). A log line and a
//     span of the same request share the trace id.
package telemetry

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// scope names this code as the source of the metrics and spans.
const scope = "github.com/pixmania2/bahi"

// The metric labels. TestLabels in internal/api checks that there are no others.
const (
	labelRoute    = "route"    // the pattern, such as /v1/entries/{entry_id}
	labelMethod   = "method"   // a standard HTTP method, or OTHER
	labelStatus   = "status"   // the HTTP status code
	labelStrategy = "strategy" // lock or serializable
	labelReason   = "reason"   // a Reason
	labelLock     = "lock"     // a Lock
)

// Reason is why a transaction ran again.
type Reason string

// The conflicts that PostgreSQL reports.
const (
	Serialization Reason = "serialization" // SQLSTATE 40001
	Deadlock      Reason = "deadlock"      // SQLSTATE 40P01
)

// Lock is a kind of lock that a mutation waits for.
type Lock string

// The locks of the write path (spec W3-01).
const (
	LedgerShared    Lock = "ledger"           // taken by postings, step P3
	LedgerExclusive Lock = "ledger_exclusive" // taken by a period close
	Balances        Lock = "balances"         // the balance rows, step P5
)

// Bucket limits in seconds. The library's default limits are meant for
// milliseconds and would put every request into the first bucket. A
// percentile is estimated inside one bucket, so narrow buckets make it more
// exact.
var (
	requestBuckets = []float64{.001, .002, .003, .005, .0075, .01, .015, .02, .03, .05, .075, .1, .15, .2, .3, .5, .75, 1, 1.5, 2.5, 5, 10, 30}
	// A lock wait ends at lock_timeout (5 s), which falls between 5 and 10.
	waitBuckets = []float64{.00025, .0005, .001, .002, .003, .005, .0075, .01, .02, .03, .05, .075, .1, .2, .3, .5, 1, 2.5, 5, 10}
)

// Telemetry records the metrics and spans. It is safe for concurrent use.
type Telemetry struct {
	tracer trace.Tracer
	meter  metric.Meter

	requests        metric.Float64Histogram
	retries         metric.Int64Counter
	exhausted       metric.Int64Counter
	deadlocks       metric.Int64Counter
	lockWait        metric.Float64Histogram
	replays         metric.Int64Counter
	poolInUse       metric.Int64ObservableGauge
	acquireWait     metric.Float64Histogram
	acquireTimeouts metric.Int64Counter
}

// Off returns a Telemetry that records nothing.
func Off() *Telemetry {
	t, err := New(tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider())
	if err != nil {
		panic(err) // the no-op provider accepts every instrument
	}
	return t
}

// New returns a Telemetry that records to the two providers. Tests pass
// providers that keep everything in memory; `bahi serve` uses Start.
//
// The metric names are written as Prometheus shows them, so that a search for
// a name finds the code, the dashboard and the design.
func New(tp trace.TracerProvider, mp metric.MeterProvider) (*Telemetry, error) {
	t := &Telemetry{tracer: tp.Tracer(scope), meter: mp.Meter(scope)}
	var errs [9]error
	t.requests, errs[0] = t.meter.Float64Histogram("bahi_http_request_duration_seconds", metric.WithUnit("s"),
		metric.WithDescription("Server time of a request."),
		metric.WithExplicitBucketBoundaries(requestBuckets...))
	t.retries, errs[1] = t.meter.Int64Counter("bahi_tx_retries_total",
		metric.WithDescription("Mutations that ran again after a conflict."))
	t.exhausted, errs[2] = t.meter.Int64Counter("bahi_tx_retry_exhausted_total",
		metric.WithDescription("Mutations that gave up after repeated conflicts. Lock timeouts are not included."))
	t.deadlocks, errs[3] = t.meter.Int64Counter("bahi_tx_deadlocks_total",
		metric.WithDescription("Mutations cancelled by a deadlock. Must stay at zero under the lock strategy (ADR-0001)."))
	t.lockWait, errs[4] = t.meter.Float64Histogram("bahi_lock_wait_seconds", metric.WithUnit("s"),
		metric.WithDescription("Time to take a lock, including the round trip to the database."),
		metric.WithExplicitBucketBoundaries(waitBuckets...))
	t.replays, errs[5] = t.meter.Int64Counter("bahi_idempotent_replays_total",
		metric.WithDescription("Requests answered with the stored response of an earlier one."))
	t.poolInUse, errs[6] = t.meter.Int64ObservableGauge("bahi_db_pool_in_use",
		metric.WithDescription("Database connections in use."))
	t.acquireWait, errs[7] = t.meter.Float64Histogram("bahi_db_pool_acquire_wait_seconds", metric.WithUnit("s"),
		metric.WithDescription("Time to get a connection from the pool."),
		metric.WithExplicitBucketBoundaries(waitBuckets...))
	t.acquireTimeouts, errs[8] = t.meter.Int64Counter("bahi_db_pool_acquire_timeouts_total",
		metric.WithDescription("Times that no connection became free in time."))
	return t, errors.Join(errs[:]...)
}

// StartRequest starts the span of an HTTP request. parent is the span of the
// caller, or the zero value if the request named none.
func (t *Telemetry) StartRequest(ctx context.Context, method string, parent trace.SpanContext) (context.Context, trace.Span) {
	if parent.IsValid() {
		ctx = trace.ContextWithRemoteSpanContext(ctx, parent)
	}
	return t.tracer.Start(ctx, knownMethod(method), trace.WithSpanKind(trace.SpanKindServer))
}

// EndRequest ends the span and records the request's duration. The route is
// known only now, because the router runs inside the span.
func (t *Telemetry) EndRequest(ctx context.Context, span trace.Span, method, route string, status int, took time.Duration) {
	method = knownMethod(method)
	span.SetName(method + " " + route)
	span.SetAttributes(attribute.String("http.request.method", method),
		attribute.String("http.route", route), attribute.Int("http.response.status_code", status))
	if status >= 500 {
		span.SetStatus(codes.Error, "")
	}
	t.requests.Record(ctx, took.Seconds(), metric.WithAttributes(
		attribute.String(labelRoute, route), attribute.String(labelMethod, method), attribute.Int(labelStatus, status)))
	span.End()
}

// knownMethod returns the method if it is a standard one. HTTP allows any
// word as a method, so a client could otherwise create label values.
func knownMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	}
	return "OTHER"
}

// StartTx starts the span of one attempt at a mutation's transaction. The
// caller passes the attempt's error to end.
func (t *Telemetry) StartTx(ctx context.Context, strategy string, attempt int) (_ context.Context, end func(error)) {
	ctx, span := t.tracer.Start(ctx, "tx", trace.WithAttributes(
		attribute.String("strategy", strategy), attribute.Int("attempt", attempt)))
	return ctx, func(err error) { endSpan(span, err) }
}

// StartLock starts the wait for a lock. accounts is the number of balance
// rows, 0 for a ledger lock. The caller calls end once it has the lock or has
// failed to get it.
func (t *Telemetry) StartLock(ctx context.Context, lock Lock, accounts int) (_ context.Context, end func(error)) {
	name := "lock.ledger"
	if lock == Balances {
		name = "lock.balances"
	}
	start := time.Now()
	ctx, span := t.tracer.Start(ctx, name)
	return ctx, func(err error) {
		wait := time.Since(start)
		span.SetAttributes(attribute.String("lock", string(lock)),
			attribute.Float64("wait_ms", float64(wait.Microseconds())/1000))
		if lock == Balances {
			span.SetAttributes(attribute.Int("accounts", accounts))
		}
		t.lockWait.Record(ctx, wait.Seconds(), metric.WithAttributes(attribute.String(labelLock, string(lock))))
		endSpan(span, err)
	}
}

// endSpan marks a failure without its text, which can contain ids.
func endSpan(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// InitStrategy reports the counters, those of a strategy included, as 0. Without it a counter
// appears with its first event, and Prometheus cannot see that it rose.
func (t *Telemetry) InitStrategy(ctx context.Context, strategy string) {
	s := attribute.String(labelStrategy, strategy)
	for _, r := range []Reason{Serialization, Deadlock} {
		t.retries.Add(ctx, 0, metric.WithAttributes(s, attribute.String(labelReason, string(r))))
	}
	t.exhausted.Add(ctx, 0, metric.WithAttributes(s))
	t.deadlocks.Add(ctx, 0, metric.WithAttributes(s))
	t.replays.Add(ctx, 0)
	t.acquireTimeouts.Add(ctx, 0)
}

// Retried counts a mutation that runs again because of reason.
func (t *Telemetry) Retried(ctx context.Context, strategy string, reason Reason) {
	t.retries.Add(ctx, 1, metric.WithAttributes(
		attribute.String(labelStrategy, strategy), attribute.String(labelReason, string(reason))))
}

// RetriesExhausted counts a mutation that gave up.
func (t *Telemetry) RetriesExhausted(ctx context.Context, strategy string) {
	t.exhausted.Add(ctx, 1, metric.WithAttributes(attribute.String(labelStrategy, strategy)))
}

// Deadlocked counts a deadlock, whether or not the mutation runs again.
func (t *Telemetry) Deadlocked(ctx context.Context, strategy string) {
	t.deadlocks.Add(ctx, 1, metric.WithAttributes(attribute.String(labelStrategy, strategy)))
}

// Replayed counts a request that got the stored response of an earlier one.
func (t *Telemetry) Replayed(ctx context.Context) { t.replays.Add(ctx, 1) }

// AcquireWaited records how long a request waited for a connection.
func (t *Telemetry) AcquireWaited(ctx context.Context, wait time.Duration) {
	t.acquireWait.Record(ctx, wait.Seconds())
}

// AcquireTimedOut counts a wait for a connection that was given up.
func (t *Telemetry) AcquireTimedOut(ctx context.Context) { t.acquireTimeouts.Add(ctx, 1) }

// ObservePool reports inUse as the number of connections in use. It is called
// each time the metrics are read.
func (t *Telemetry) ObservePool(inUse func() int64) error {
	_, err := t.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		o.ObserveInt64(t.poolInUse, inUse())
		return nil
	}, t.poolInUse)
	return err
}
