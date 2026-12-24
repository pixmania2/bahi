//go:build racetest

package concurrency

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// The controls of spec W5-01, section 3: the store is wrong on purpose, and
// the suite must see it. Run them with
//
//	go test -tags racetest -race ./tests/concurrency -run Control
//
// t.Cleanup(store.UseBroken(...)) comes first in each test, so it runs last,
// after every server of the test has stopped.

// K3, K4: the racy store, in a database without the limit CHECK constraints,
// overdraws a wallet of 100 in at least 9 of 10 rounds.
func TestControlRacyStoreOverdraws(t *testing.T) {
	t.Cleanup(store.UseBroken(store.Racy))
	urls := testdb.NewDatabase(t, "bahi_racy")
	conn, err := pgxpool.New(context.Background(), urls[testdb.Superuser])
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(context.Background(), `alter table account_balances
		drop constraint account_balances_limit_debits,
		drop constraint account_balances_limit_credits`)
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}

	overdrawn := 0
	for round := range 10 {
		e := newEnvIn(t, urls, *workers)
		e.lenient = true
		got := hotRound(e, round, 100)
		e.stop()
		limits := 0
		for _, c := range e.verify().Checks {
			if c.Invariant == 4 {
				limits = c.Violations
			}
		}
		counts := got.accepted > 100 && limits > 0
		if counts {
			overdrawn++
		}
		t.Logf("round %d: %d debits accepted from a wallet of 100, %d refused, %d other answers; %d limit violations in verify; counts: %t",
			round, got.accepted, got.refused, got.otherwise, limits, counts)
	}
	if overdrawn < 9 {
		t.Errorf("the racy store overdrew the wallet in %d of 10 rounds, want at least 9: the suite cannot see the race", overdrawn)
	}
}

// K5: with the constraints in place the racy store lets exactly the funded
// amount through, and only a refusal without the account shows the bug.
func TestControlRacyStoreWithConstraints(t *testing.T) {
	t.Cleanup(store.UseBroken(store.Racy))
	unnamed := 0
	for round := range 3 {
		e := newEnv(t, *workers)
		e.lenient = true
		got := hotRound(e, round, 100)
		e.stop()
		unnamed += got.unnamed
		t.Logf("round %d: %d debits accepted, %d refused, %d of them without account_id, %d other answers",
			round, got.accepted, got.refused, got.unnamed, got.otherwise)
		if got.accepted != 100 || got.otherwise != 0 {
			t.Errorf("round %d: %d accepted and %d other answers, want exactly 100 and none: the constraints should hold",
				round, got.accepted, got.otherwise)
		}
		if r := e.verify(); !r.Clean {
			t.Errorf("round %d: verify found violations:\n%s", round, strings.Join(violations(r), "\n"))
		}
	}
	if unnamed == 0 {
		t.Error("no refusal without account_id: rule R6 would not see the missing lock")
	}
}

// K6: a store that locks rows in random order deadlocks in scenario 3.
func TestControlLockOrderDeadlocks(t *testing.T) {
	t.Cleanup(store.UseBroken(store.RandomOrder))
	e := newEnv(t, *workers)
	e.lenient = true
	opposedPairs(e)
	n := e.newDeadlocks()
	e.report()
	if n == 0 {
		t.Error("no deadlock: rule R5 would not see a wrong lock order")
	}
	t.Logf("PostgreSQL counted %d deadlocks", n)
}
