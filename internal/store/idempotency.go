package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pixmania2/bahi/internal/store/db"
)

const (
	// DefaultLease is how long an attempt holds an idempotency key before a
	// retry may take it over (ADR-0003).
	DefaultLease = 30 * time.Second
	// releaseTimeout bounds the clean-up after a failed attempt.
	releaseTimeout = 2 * time.Second
)

// Errors of the idempotency protocol and of lock waits.
var (
	// ErrKeyReused: the key was already used for a different request.
	ErrKeyReused = errors.New("store: idempotency key reused with a different request")
	// ErrKeyInProgress: another attempt holds the key.
	ErrKeyInProgress = errors.New("store: idempotency key in progress")
	// ErrLockTimeout: gave up waiting for the database. Nothing was stored,
	// so a retry with the same key runs afresh (spec W3-01, T2).
	ErrLockTimeout = errors.New("store: timed out waiting for a lock")
)

// Idempotency identifies one mutating request (ADR-0003). Hash covers the
// method, the path and the canonical form of the validated request.
type Idempotency struct {
	Tenant uuid.UUID
	Key    string
	Hash   [32]byte
}

// Response is an HTTP outcome in the form it is stored and replayed.
type Response struct {
	Status int
	Body   []byte // JSON
	// Replayed is true if an earlier attempt produced this response.
	Replayed bool
}

// Failure turns an error of a mutation into the response to remember. ok is
// false if the error is not a business outcome (409 or 422); then nothing is
// stored and the error goes back to the caller.
type Failure func(error) (resp Response, ok bool)

// mutate runs work at most once per idempotency key and stores its outcome.
// Every mutating operation goes through here. The P numbers are the steps of
// docs/specs/W3-01-posting-steps.md.
//
//	P0      claim the key in its own transaction, or answer at once
//	P1      begin the mutation transaction (withStrategy)
//	P2      savepoint
//	P3-P8   work
//	        on a business error, roll back to the savepoint: the work is
//	        undone, the transaction lives on
//	P9      store the response on the key, in the same transaction
//	P10     commit
//
// If anything else goes wrong (a timeout, a lost connection, a panic), the
// whole transaction rolls back and the claim is released.
//
// Under the Serializable strategy P1 to P10 can run several times, while the
// claim is held. Work must therefore start from its arguments each time.
func (s *Store) mutate(ctx context.Context, m Idempotency, failure Failure,
	work func(ctx context.Context, tx pgx.Tx) (resp Response, entryID uuid.UUID, err error),
) (out Response, err error) {
	token, replay, err := s.claim(ctx, m) // P0
	if err != nil {
		return Response{}, err
	}
	if replay != nil {
		s.cfg.Telemetry.Replayed(ctx)
		return *replay, nil
	}

	finished := false
	// A deferred function that sets a named result (err) changes what mutate
	// returns. It also runs during a panic.
	defer func() {
		if !finished {
			err = errors.Join(err, s.release(ctx, m, token))
		}
	}()

	err = s.withStrategy(ctx, m.Tenant, func(ctx context.Context, tx pgx.Tx) error { // P1, P10
		savepoint, err := tx.Begin(ctx) // P2: Begin inside a transaction makes a savepoint
		if err != nil {
			return wrap("savepoint", err)
		}
		resp, entryID, err := work(ctx, savepoint) // P3-P8
		if err == nil {
			err = wrap("release savepoint", savepoint.Commit(ctx))
			if err != nil {
				return err
			}
		} else {
			var ok bool
			if resp, ok = failure(err); !ok {
				return err
			}
			entryID = uuid.Nil
			if err := savepoint.Rollback(ctx); err != nil {
				return wrap("roll back to savepoint", err)
			}
		}
		out, err = complete(ctx, db.New(tx), m, token, resp, entryID) // P9
		if err == nil && s.cfg.Hooks != nil {
			s.cfg.Hooks.BeforeCommit(ctx, tx.Conn().PgConn().PID())
		}
		return err
	})
	if err != nil {
		return Response{}, timeoutOr(err)
	}
	finished = true
	if s.cfg.Hooks != nil {
		s.cfg.Hooks.AfterCommit(ctx)
	}
	return out, nil
}

// claim is step P0. It returns the lease token if this attempt now holds the
// key, or the stored response if the request already has an outcome.
func (s *Store) claim(ctx context.Context, m Idempotency) (token uuid.UUID, replay *Response, err error) {
	token, err = uuid.NewRandom()
	if err != nil {
		return uuid.Nil, nil, fmt.Errorf("store: new lease token: %w", err)
	}
	err = s.InTenantTx(ctx, m.Tenant, func(tx pgx.Tx) error {
		q := db.New(tx)
		_, err := q.ClaimKey(ctx, db.ClaimKeyParams{
			Key: m.Key, RequestHash: m.Hash[:], LeaseToken: token, LeaseSeconds: s.cfg.Lease.Seconds(),
		})
		if !errors.Is(err, pgx.ErrNoRows) {
			return wrap("claim idempotency key", err) // nil: claimed
		}
		k, err := q.KeyState(ctx, m.Key)
		switch {
		case err != nil:
			return wrap("read idempotency key", err)
		case !slices.Equal(k.RequestHash, m.Hash[:]):
			return ErrKeyReused
		case k.Status != "completed":
			return ErrKeyInProgress
		}
		replay = &Response{Status: int(k.ResponseStatus.Int16), Body: k.ResponseBody, Replayed: true}
		return nil
	})
	return token, replay, timeoutOr(err)
}

// complete is step P9. If the lease was taken over in the meantime it returns
// ErrKeyInProgress, which rolls back everything this attempt did.
func complete(ctx context.Context, q *db.Queries, m Idempotency, token uuid.UUID, resp Response, entryID uuid.UUID) (Response, error) {
	body, err := q.CompleteKey(ctx, db.CompleteKeyParams{
		ResponseStatus: pgtype.Int2{Int16: int16(resp.Status), Valid: true}, // #nosec G115 -- an HTTP status
		ResponseBody:   resp.Body,
		EntryID:        optionalID(entryID),
		Key:            m.Key,
		LeaseToken:     token,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Response{}, fmt.Errorf("%w: the lease ran out and another attempt took the key", ErrKeyInProgress)
	}
	return Response{Status: resp.Status, Body: body}, wrap("complete idempotency key", err)
}

// release makes the key unused again, so that the next request with it need not
// wait for the lease to run out and may be a different one (W2-05 spec, E2). It changes nothing if the key was completed (a commit whose answer
// was lost) or taken over. If release itself fails, the lease still runs out.
func (s *Store) release(ctx context.Context, m Idempotency, token uuid.UUID) error {
	// The request's context may be the reason for the failure: the client
	// went away. WithoutCancel keeps its values but not its cancellation.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	err := s.InTenantTx(ctx, m.Tenant, func(tx pgx.Tx) error {
		return wrap("release idempotency key",
			db.New(tx).ReleaseKey(ctx, db.ReleaseKeyParams{Key: m.Key, LeaseToken: token}))
	})
	if errors.Is(err, ErrPoolTimeout) {
		// ErrPoolTimeout promises that nothing was stored. That is true of
		// this clean-up, not of the attempt before it, whose commit may have
		// lost its answer. %v keeps the text and drops the promise.
		return fmt.Errorf("store: release idempotency key: %v", err)
	}
	return err
}

// timeoutOr marks a cancelled wait as ErrLockTimeout and leaves other errors
// as they are. 55P03 is lock_timeout. 57014 is statement_timeout: it limits a
// whole statement, so a posting that waits for several accounts one after the
// other can reach it before any single wait reaches lock_timeout.
func timeoutOr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014") {
		return fmt.Errorf("%w: %w", ErrLockTimeout, err)
	}
	return err
}

// optionalID converts the zero id to SQL NULL.
func optionalID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: id != uuid.Nil} }

// optionalText converts "" to SQL NULL.
func optionalText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }
