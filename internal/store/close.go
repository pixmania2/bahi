package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
	"github.com/pixmania2/bahi/internal/telemetry"
)

// CloseNotForwardError is close-not-forward: the ledger is already closed
// through ClosedThrough, which is the requested date or a later one.
type CloseNotForwardError struct{ ClosedThrough ledger.Date }

func (e *CloseNotForwardError) Error() string {
	return "store: ledger is already closed through " + e.ClosedThrough.String()
}

// CloseInFutureError is close-in-future: the requested date is later than
// Today, the current date in Asia/Kolkata.
type CloseInFutureError struct{ Today ledger.Date }

func (e *CloseInFutureError) Error() string {
	return "store: close date is later than today, " + e.Today.String()
}

// CloseInput is a request to close a ledger through a date (W4-02).
type CloseInput struct {
	LedgerID      uuid.UUID
	ClosedThrough ledger.Date
	ClosedBy      string // the principal's subject
	Traceparent   string // of the request; "" if it had none
}

// PeriodClose is one move of a ledger's close watermark.
type PeriodClose struct {
	LedgerID      uuid.UUID
	ClosedThrough ledger.Date
	Previous      ledger.Date // the watermark before; zero if there was none
	ClosedAt      time.Time
	ClosedBy      string
}

// CloseRenderer is EntryRenderer for a close.
type CloseRenderer struct {
	Closed  func(PeriodClose) (Response, error)
	Failure Failure
}

// ClosePeriod moves the ledger's close watermark forward. From then on no
// post, commit or reversal can be dated on or before it. There is no way back
// (ADR-0011).
//
// Errors are those of PostEntry, and ErrNotFound if the tenant has no such
// ledger. ErrNotFound is not stored under the idempotency key.
func (s *Store) ClosePeriod(ctx context.Context, m Idempotency, in CloseInput, render CloseRenderer) (Response, error) {
	return s.mutate(ctx, m, render.Failure, func(ctx context.Context, tx pgx.Tx) (Response, uuid.UUID, error) {
		c, err := closePeriod(ctx, db.New(tx), s.cfg.Telemetry, m.Tenant, in)
		if err != nil {
			return Response{}, uuid.Nil, err
		}
		resp, err := render.Closed(c)
		return resp, uuid.Nil, err // a close creates no entry
	})
}

// closePeriod takes the place of steps P3 to P8 of
// docs/specs/W3-01-posting-steps.md. The order matters:
//
//  1. Lock the ledger exclusively. This waits for every posting that already
//     read the old watermark, so none of them can commit after the close.
//  2. Read the watermark and the clock, in a statement that starts after the
//     wait. An earlier read could miss a close that was committed meanwhile,
//     and closed_at could be earlier than an entry that got in first.
//  3. Check the date, write the close and its event.
//
// Open pending entries are not looked at: they do not block a close.
func closePeriod(ctx context.Context, q *db.Queries, tel *telemetry.Telemetry, tenant uuid.UUID, in CloseInput) (PeriodClose, error) {
	lockCtx, end := tel.StartLock(ctx, telemetry.LedgerExclusive, 0)
	found, err := lockLedgerExclusive(lockCtx, q, in.LedgerID)
	end(err)
	if err != nil {
		return PeriodClose{}, err
	}
	if !found {
		return PeriodClose{}, ErrNotFound
	}

	state, err := q.CloseState(ctx, in.LedgerID)
	if err != nil {
		return PeriodClose{}, wrap("read close watermark", err)
	}
	watermark, err := optionalDate(state.ClosedThrough)
	if err != nil {
		return PeriodClose{}, err
	}
	if !in.ClosedThrough.After(watermark) {
		return PeriodClose{}, &CloseNotForwardError{watermark}
	}
	if today := ledger.BusinessDate(state.ReadAt); in.ClosedThrough.After(today) {
		return PeriodClose{}, &CloseInFutureError{today}
	}

	c := PeriodClose{
		LedgerID: in.LedgerID, ClosedThrough: in.ClosedThrough, Previous: watermark,
		ClosedAt: state.ReadAt.UTC(), ClosedBy: in.ClosedBy,
	}
	err = q.InsertPeriodClose(ctx, db.InsertPeriodCloseParams{
		LedgerID: c.LedgerID, ClosedThrough: toDate(c.ClosedThrough), ClosedAt: c.ClosedAt, ClosedBy: c.ClosedBy,
	})
	if err != nil {
		return PeriodClose{}, wrap("insert period close", err)
	}
	return c, insertCloseEvent(ctx, q, tenant, c, in.Traceparent)
}
