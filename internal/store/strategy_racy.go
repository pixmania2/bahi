//go:build racetest

package store

import (
	"bytes"
	"context"
	"maps"
	"math/rand/v2"
	"slices"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
)

// This file holds deliberately broken ways to lock balance rows (spec W5-01,
// section 3). They exist only so that the concurrency suite can prove it
// sees what they break. Only a build with the racetest tag contains them
// (K1); TestBrokenStrategiesNeedTheTag checks the tag line above.

// Broken names a deliberately broken strategy.
type Broken int

const (
	// Racy reads the balance rows without a lock, skips the version check
	// and updates the rows one at a time in ascending account id (K2). Two
	// postings can then both pass a limit that only one of them fits.
	Racy Broken = iota + 1
	// RandomOrder locks the rows one at a time in random order (K6). Two
	// postings that share two accounts can then deadlock.
	RandomOrder
)

// UseBroken makes every Store in this process use b, until restore is
// called. Call it before any request runs, and restore after the last one
// has ended: the swap itself is not safe for concurrent use.
func UseBroken(b Broken) (restore func()) {
	saved := balanceRows
	switch b {
	case Racy:
		balanceRows = balanceStrategy{lock: readUnlocked, update: updateOneByOne}
	case RandomOrder:
		balanceRows = balanceStrategy{lock: lockInRandomOrder, update: updateBalances}
	default:
		panic("store: unknown broken strategy")
	}
	return func() { balanceRows = saved }
}

// readUnlocked reads the rows with a plain SELECT. Another posting can change
// them before this one writes.
func readUnlocked(ctx context.Context, q *db.Queries, ids []uuid.UUID) (map[ledger.AccountID]ledger.Balance, error) {
	out := make(map[ledger.AccountID]ledger.Balance, len(ids))
	for _, id := range ids {
		r, err := q.GetBalance(ctx, id)
		if err != nil {
			return nil, wrap("read balance", err)
		}
		out[ledger.AccountID(id)] = toBalance(r)
	}
	return out, nil
}

// updateOneByOne sends the same differences as updateBalances, one row per
// statement in ascending account id, and does not compare versions. The
// version check would otherwise answer 500 before any limit is broken, and
// one statement for all rows deadlocks, because it reaches unlocked rows in
// no fixed order.
func updateOneByOne(ctx context.Context, q *db.Queries, before, after map[ledger.AccountID]ledger.Balance) error {
	ids := slices.SortedFunc(maps.Keys(after), func(a, b ledger.AccountID) int { return bytes.Compare(a[:], b[:]) })
	for _, id := range ids {
		a, b := after[id], before[id]
		_, err := q.UpdateBalances(ctx, db.UpdateBalancesParams{
			AccountIds:     []uuid.UUID{uuid.UUID(id)},
			DebitsPosted:   []int64{a.DebitsPosted - b.DebitsPosted},
			CreditsPosted:  []int64{a.CreditsPosted - b.CreditsPosted},
			DebitsPending:  []int64{a.DebitsPending - b.DebitsPending},
			CreditsPending: []int64{a.CreditsPending - b.CreditsPending},
		})
		if err != nil {
			return limitOr("update balance", err)
		}
	}
	return nil
}

// lockInRandomOrder locks the same rows as lockBalances, one at a time in a
// random order instead of ascending account id.
func lockInRandomOrder(ctx context.Context, q *db.Queries, ids []uuid.UUID) (map[ledger.AccountID]ledger.Balance, error) {
	ids = slices.Clone(ids)
	rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] }) // #nosec G404 -- a test-only bug, not security
	out := make(map[ledger.AccountID]ledger.Balance, len(ids))
	for _, id := range ids {
		rows, err := q.LockBalances(ctx, []uuid.UUID{id})
		if err != nil {
			return nil, wrap("lock balance", err)
		}
		for _, r := range rows {
			out[ledger.AccountID(r.AccountID)] = toBalance(r)
		}
	}
	return out, nil
}
