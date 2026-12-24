package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
)

// This file resolves pending entries (W3-03, ADR-0005). A commit or void is a
// new entry that points at the pending one; the pending entry never changes.

// ResolveInput is a request to commit or void a pending entry.
type ResolveInput struct {
	Pending       uuid.UUID   // the entry to resolve
	EffectiveDate ledger.Date // of the commit; a void takes the pending entry's
	Description   string
	CreatedBy     string // the principal's subject
	Traceparent   string // of the request; "" if it had none
	MaySystem     bool   // the principal may move SYSTEM_ONLY accounts
}

// CommitEntry turns the reservation of a pending entry into posted value.
//
// Errors are those of PostEntry, and ErrNotFound if the tenant has no such
// entry. ErrNotFound is not stored under the idempotency key.
func (s *Store) CommitEntry(ctx context.Context, m Idempotency, in ResolveInput, render EntryRenderer) (Response, error) {
	return s.resolve(ctx, m, ledger.KindCommit, in, render)
}

// VoidEntry releases the reservation of a pending entry. Errors are those of
// CommitEntry.
func (s *Store) VoidEntry(ctx context.Context, m Idempotency, in ResolveInput, render EntryRenderer) (Response, error) {
	return s.resolve(ctx, m, ledger.KindVoid, in, render)
}

func (s *Store) resolve(ctx context.Context, m Idempotency, kind ledger.Kind, in ResolveInput, render EntryRenderer) (Response, error) {
	return s.mutate(ctx, m, render.Failure, func(ctx context.Context, tx pgx.Tx) (Response, uuid.UUID, error) {
		e, err := resolve(ctx, db.New(tx), s.strategy, m.Tenant, kind, in)
		if err != nil {
			return Response{}, uuid.Nil, err
		}
		resp, err := render.Created(e)
		return resp, uuid.UUID(e.ID), err
	})
}

// resolve is steps P3 to P8 of docs/specs/W3-01-posting-steps.md for a commit
// or a void. It takes the same locks in the same order as post.
func resolve(ctx context.Context, q *db.Queries, st strategy, tenant uuid.UUID, kind ledger.Kind, in ResolveInput) (Entry, error) {
	// Read before any lock, to learn which ledger and accounts to lock. That
	// is safe because an entry and its lines never change. Only whether it
	// is resolved can change, and that is read again below.
	pending, err := loadEntry(ctx, q, in.Pending)
	if err != nil {
		return Entry{}, err
	}
	if err := pending.checkMayMove(in.MaySystem); err != nil { // spec M2-13
		return Entry{}, err
	}
	if pending.Kind != ledger.KindPending { // C1
		return Entry{}, ledger.ErrNotPending{}
	}

	// P3: the ledger lock first.
	ledgerID := uuid.UUID(pending.LedgerID)
	found, err := st.lockLedger(ctx, q, ledgerID)
	if err != nil {
		return Entry{}, err
	}
	if !found {
		return Entry{}, fmt.Errorf("store: ledger %s of entry %s was not found", ledgerID, pending.ID)
	}
	// An entry that is already resolved says so whatever the date, because no
	// other date would help (spec W3-01, T5). This early check only decides which error wins;
	// the one after the balance locks is the one that counts.
	if err := checkUnresolved(ctx, q, in.Pending); err != nil {
		return Entry{}, err
	}
	var createdAt time.Time
	if kind == ledger.KindCommit {
		createdAt, err = checkOpen(ctx, q, ledgerID, in.EffectiveDate)
	} else {
		// A void carries the pending entry's date (C4), which may be in a
		// closed period by now. It has no lines, so it changes nothing there
		// (spec W3-01, T6).
		createdAt, err = readClock(ctx, q, ledgerID)
	}
	if err != nil {
		return Entry{}, err
	}

	// P5. There is no P4: the pending lines already name accounts by id.
	ids := make([]uuid.UUID, len(pending.Lines))
	for i, l := range pending.Lines {
		ids[i] = uuid.UUID(l.AccountID)
	}
	before, err := st.readBalances(ctx, q, ids)
	if err != nil {
		return Entry{}, err
	}
	// Whoever resolves this entry holds these same rows until it commits. So
	// now that they are ours, the answer cannot change any more (C2).
	if err := checkUnresolved(ctx, q, in.Pending); err != nil {
		return Entry{}, err
	}

	// P6.
	id, err := uuid.NewV7()
	if err != nil {
		return Entry{}, fmt.Errorf("store: new entry id: %w", err)
	}
	var entry ledger.Entry
	if kind == ledger.KindCommit {
		entry, err = ledger.Commit(ledger.EntryID(id), pending.Entry, in.EffectiveDate, in.Description)
	} else {
		entry, err = ledger.Void(ledger.EntryID(id), pending.Entry, in.Description)
	}
	if err != nil {
		return Entry{}, err
	}
	after, err := ledger.Apply(kind, pending.Lines, before)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Entry: entry, CreatedAt: createdAt, AccountCodes: pending.AccountCodes}

	// P7, P8.
	return e, record(ctx, q, st, tenant, e, pending.Lines, before, after, in.CreatedBy, in.Traceparent)
}

// checkUnresolved returns ledger.ErrAlreadyResolved if a commit or void of
// the pending entry exists. It is a statement of its own so that, at READ
// COMMITTED, it sees everything committed before it started, including what
// was committed while this transaction waited for a lock.
func checkUnresolved(ctx context.Context, q *db.Queries, pending uuid.UUID) error {
	id, err := q.ResolverOf(ctx, pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return wrap("read resolution", err)
	}
	return ledger.ErrAlreadyResolved{ResolvedBy: ledger.EntryID(id)}
}

// readClock returns the wall clock. Like checkOpen it must run after the
// ledger lock is held (spec W3-01, P3).
func readClock(ctx context.Context, q *db.Queries, ledgerID uuid.UUID) (time.Time, error) {
	state, err := q.CloseState(ctx, ledgerID)
	return state.ReadAt.UTC(), wrap("read clock", err)
}
