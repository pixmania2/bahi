package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
)

// This file is the only place that takes the ledger lock and that locks or
// updates balance rows (ADR-0001, ADR-0011), apart from strategy_racy.go,
// which a normal build does not contain. Deadlocks are impossible only
// while every write path takes its locks here and in this order: first
// lockLedger, then lockBalances once with all the accounts it needs. A close
// takes only lockLedgerExclusive.
//
// The SERIALIZABLE strategy (strategy.go) uses lockLedgerFresh and
// readBalances instead. It locks the balance rows only when it updates them,
// in the same order.

// ledgerLockClass is the first half of the ledger's advisory lock key. It
// keeps these locks apart from any other use of advisory locks. The value is
// arbitrary but must never change while two versions of Bahi run together.
const ledgerLockClass int32 = 0x62616869 // "bahi" in ASCII

// ErrLimitConstraint means the database refused a balance update because of
// a limit flag. ledger.Apply checks limits first, on locked rows, so this is
// only reached if that check is ever wrong (ADR-0001: the CHECK constraints
// are the backstop).
var ErrLimitConstraint = errors.New("store: limit constraint refused the balance update")

// ledgerLockKey is the second half of the lock key: 32 bits of hash of the
// ledger id. If two ledgers share a hash, a close of one also waits for
// postings to the other, which is slower but still correct.
func ledgerLockKey(id uuid.UUID) int32 {
	h := fnv.New32a()
	_, _ = h.Write(id[:])   // never fails
	return int32(h.Sum32()) // #nosec G115 -- keeps the same 32 bits
}

// lockLedger takes the ledger's lock in shared mode until the transaction
// ends. It reports false, without taking a lock, if the tenant has no such
// ledger.
func lockLedger(ctx context.Context, q *db.Queries, id uuid.UUID) (bool, error) {
	n, err := q.LockLedgerShared(ctx, db.LockLedgerSharedParams{
		Class: ledgerLockClass, LedgerHash: ledgerLockKey(id), LedgerID: id,
	})
	return n == 1, wrap("lock ledger", err)
}

// lockLedgerFresh is lockLedger for a SERIALIZABLE transaction. Such a
// transaction sees the database as it was at its first statement, so after a
// wait for a close it would read the old watermark. If a close was committed
// since then, lockLedgerFresh fails with a serialization failure, and the next
// attempt sees the close (spec W5-04, section 2).
func lockLedgerFresh(ctx context.Context, q *db.Queries, id uuid.UUID) (bool, error) {
	found, err := lockLedger(ctx, q, id)
	if err != nil || !found {
		return found, err
	}
	return true, wrap("check for a new close", q.CheckNoNewClose(ctx, id))
}

// lockLedgerExclusive takes the same lock for a close. Once it returns, every
// posting that held the lock has committed or rolled back, and every later one
// waits until this transaction ends (ADR-0011). It reports false, without
// taking a lock, if the tenant has no such ledger.
//
// It also changes the ledger row, for lockLedgerFresh. Every strategy does
// this, so services with different strategies can share a database.
func lockLedgerExclusive(ctx context.Context, q *db.Queries, id uuid.UUID) (bool, error) {
	n, err := q.LockLedgerExclusive(ctx, db.LockLedgerExclusiveParams{
		Class: ledgerLockClass, LedgerHash: ledgerLockKey(id), LedgerID: id,
	})
	if err != nil || n == 0 {
		return false, wrap("lock ledger exclusively", err)
	}
	return true, wrap("raise the close counter", q.RaiseCloses(ctx, id))
}

// lockBalances locks the balance rows of the accounts, in ascending account
// id whatever the order of ids, and returns them.
func lockBalances(ctx context.Context, q *db.Queries, ids []uuid.UUID) (map[ledger.AccountID]ledger.Balance, error) {
	rows, err := q.LockBalances(ctx, ids)
	return balancesByID(rows), wrap("lock balances", err)
}

// readBalances returns the same rows as they are in the transaction's
// snapshot, without a lock. Only a SERIALIZABLE transaction may use it: if
// another transaction changes one of the rows, the update fails with a
// serialization failure.
func readBalances(ctx context.Context, q *db.Queries, ids []uuid.UUID) (map[ledger.AccountID]ledger.Balance, error) {
	rows, err := q.ReadBalances(ctx, ids)
	return balancesByID(rows), wrap("read balances", err)
}

func balancesByID(rows []db.AccountBalance) map[ledger.AccountID]ledger.Balance {
	out := make(map[ledger.AccountID]ledger.Balance, len(rows))
	for _, r := range rows {
		out[ledger.AccountID(r.AccountID)] = toBalance(r)
	}
	return out
}

func toBalance(r db.AccountBalance) ledger.Balance {
	return ledger.Balance{
		DebitsPosted: r.DebitsPosted, CreditsPosted: r.CreditsPosted,
		DebitsPending: r.DebitsPending, CreditsPending: r.CreditsPending,
		LimitDebits: r.LimitDebits, LimitCredits: r.LimitCredits,
		Closed: r.Closed, Version: r.Version,
	}
}

// updateBalances moves the rows locked by lockBalances from before to after,
// the result of ledger.Apply. It sends the differences, not the new totals
// (ADR-0002), and then checks that the database arrived at the same versions.
func updateBalances(ctx context.Context, q *db.Queries, before, after map[ledger.AccountID]ledger.Balance) error {
	var p db.UpdateBalancesParams
	for id, a := range after {
		b := before[id]
		p.AccountIds = append(p.AccountIds, uuid.UUID(id))
		// Totals are never negative, so a difference always fits in an int64.
		p.DebitsPosted = append(p.DebitsPosted, a.DebitsPosted-b.DebitsPosted)
		p.CreditsPosted = append(p.CreditsPosted, a.CreditsPosted-b.CreditsPosted)
		p.DebitsPending = append(p.DebitsPending, a.DebitsPending-b.DebitsPending)
		p.CreditsPending = append(p.CreditsPending, a.CreditsPending-b.CreditsPending)
	}
	rows, err := q.UpdateBalances(ctx, p)
	if err != nil {
		return limitOr("update balances", err)
	}
	if len(rows) != len(after) {
		return fmt.Errorf("store: updated %d balance rows, want %d", len(rows), len(after))
	}
	for _, r := range rows {
		if err := checkVersion(r.AccountID, r.Version, after); err != nil {
			return err
		}
	}
	return nil
}

func checkVersion(id uuid.UUID, version int64, after map[ledger.AccountID]ledger.Balance) error {
	if want := after[ledger.AccountID(id)].Version; version != want {
		return fmt.Errorf("store: account %s is at version %d, want %d: it changed after it was read", id, version, want)
	}
	return nil
}

// updateBalancesInOrder does the same as updateBalances with one statement
// per row, in ascending account id. The rows are not locked yet, and a single
// statement would lock them in no fixed order, so two postings could deadlock
// (spec W5-04, S5). The statements go to the database in one round trip.
func updateBalancesInOrder(ctx context.Context, q *db.Queries, before, after map[ledger.AccountID]ledger.Balance) error {
	params := make([]db.UpdateBalanceParams, 0, len(after))
	for id, a := range after {
		b := before[id]
		params = append(params, db.UpdateBalanceParams{
			AccountID:      uuid.UUID(id),
			DebitsPosted:   a.DebitsPosted - b.DebitsPosted,
			CreditsPosted:  a.CreditsPosted - b.CreditsPosted,
			DebitsPending:  a.DebitsPending - b.DebitsPending,
			CreditsPending: a.CreditsPending - b.CreditsPending,
		})
	}
	// PostgreSQL compares uuids byte by byte too.
	slices.SortFunc(params, func(a, b db.UpdateBalanceParams) int { return bytes.Compare(a.AccountID[:], b.AccountID[:]) })

	var first error // after an error PostgreSQL skips the rest of the batch
	q.UpdateBalance(ctx, params).QueryRow(func(i int, version int64, err error) {
		if first != nil {
			return
		}
		if err != nil {
			first = limitOr("update balance", err)
			return
		}
		first = checkVersion(params[i].AccountID, version, after)
	})
	return first
}

// limitOr turns a violation of a limit constraint into ErrLimitConstraint
// and wraps any other error.
func limitOr(op string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23514" &&
		(pgErr.ConstraintName == "account_balances_limit_debits" || pgErr.ConstraintName == "account_balances_limit_credits") {
		return fmt.Errorf("%w: %w", ErrLimitConstraint, err)
	}
	return wrap(op, err)
}
