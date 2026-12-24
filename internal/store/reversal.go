package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
)

// ReverseInput is a request to reverse a posted entry (W4-01).
type ReverseInput struct {
	Original      uuid.UUID   // the entry to reverse
	EffectiveDate ledger.Date // of the reversal
	Description   string      // "" for the default, "Reversal of <original id>"
	CreatedBy     string      // the principal's subject
	Traceparent   string      // of the request; "" if it had none
	MaySystem     bool        // the principal may move SYSTEM_ONLY accounts
}

// ReverseEntry posts a new entry that cancels the effect of an earlier one.
// The earlier entry never changes.
//
// Errors are those of PostEntry, and ErrNotFound if the tenant has no such
// entry. ErrNotFound is not stored under the idempotency key.
func (s *Store) ReverseEntry(ctx context.Context, m Idempotency, in ReverseInput, render EntryRenderer) (Response, error) {
	return s.mutate(ctx, m, render.Failure, func(ctx context.Context, tx pgx.Tx) (Response, uuid.UUID, error) {
		e, err := reverse(ctx, db.New(tx), s.strategy, m.Tenant, in)
		if err != nil {
			return Response{}, uuid.Nil, err
		}
		resp, err := render.Created(e)
		return resp, uuid.UUID(e.ID), err
	})
}

// reverse is steps P3 to P8 of docs/specs/W3-01-posting-steps.md for a
// reversal. It takes the same locks in the same order as post.
func reverse(ctx context.Context, q *db.Queries, st strategy, tenant uuid.UUID, in ReverseInput) (Entry, error) {
	// Read before any lock, to learn which ledger and accounts to lock. That
	// is safe because an entry and its lines never change. Only whether it
	// is reversed can change, and that is read again below.
	original, err := loadEntry(ctx, q, in.Original)
	if err != nil {
		return Entry{}, err
	}
	if err := original.checkMayMove(in.MaySystem); err != nil { // spec M2-13
		return Entry{}, err
	}
	if !original.Reversible() { // X1
		return Entry{}, ledger.ErrNotReversible{}
	}

	// P3: the ledger lock first.
	ledgerID := uuid.UUID(original.LedgerID)
	found, err := st.lockLedger(ctx, q, ledgerID)
	if err != nil {
		return Entry{}, err
	}
	if !found {
		return Entry{}, fmt.Errorf("store: ledger %s of entry %s was not found", ledgerID, original.ID)
	}
	// An entry that is already reversed says so whatever the date, because no
	// other date would help (spec W2-05, X2). This early check only decides
	// which error wins; the one after the balance locks is the one that counts.
	if err := checkUnreversed(ctx, q, in.Original); err != nil {
		return Entry{}, err
	}
	// The reversal's own date counts, not the original's (ADR-0011).
	createdAt, err := checkOpen(ctx, q, ledgerID, in.EffectiveDate)
	if err != nil {
		return Entry{}, err
	}

	// P5. There is no P4: the original's lines already name accounts by id.
	ids := make([]uuid.UUID, len(original.Lines))
	for i, l := range original.Lines {
		ids[i] = uuid.UUID(l.AccountID)
	}
	before, err := st.readBalances(ctx, q, ids)
	if err != nil {
		return Entry{}, err
	}
	// Whoever reverses this entry holds these same rows until it commits. So
	// now that they are ours, the answer cannot change any more (X2).
	if err := checkUnreversed(ctx, q, in.Original); err != nil {
		return Entry{}, err
	}

	// P6. A reversal is applied like any other post, so limits and closed
	// accounts can refuse it (X6, design Q4).
	id, err := uuid.NewV7()
	if err != nil {
		return Entry{}, fmt.Errorf("store: new entry id: %w", err)
	}
	entry, err := ledger.Reverse(ledger.EntryID(id), original.Entry, in.EffectiveDate, in.Description)
	if err != nil {
		return Entry{}, err
	}
	after, err := ledger.Apply(entry.Kind, entry.Lines, before)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Entry: entry, CreatedAt: createdAt, AccountCodes: original.AccountCodes}

	// P7, P8.
	return e, record(ctx, q, st, tenant, e, entry.Lines, before, after, in.CreatedBy, in.Traceparent)
}

// checkUnreversed returns ledger.ErrAlreadyReversed if a reversal of the
// entry exists. Like checkUnresolved it is a statement of its own, so that it
// sees what was committed while this transaction waited for a lock.
func checkUnreversed(ctx context.Context, q *db.Queries, original uuid.UUID) error {
	id, err := q.ReversalOf(ctx, original)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return wrap("read reversal", err)
	}
	return ledger.ErrAlreadyReversed{ReversedBy: ledger.EntryID(id)}
}
