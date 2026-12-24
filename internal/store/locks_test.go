package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/store/db"
)

// balanceWrite matches a statement that updates or locks account_balances,
// up to the end of the statement or of the Go string that holds it.
var balanceWrite = regexp.MustCompile(
	"(?is)\\bupdate\\s+(only\\s+)?(public\\.)?account_balances\\b" +
		"|\\baccount_balances\\b[^;`]*\\bfor\\s+(no\\s+key\\s+update|update|share|key\\s+share)\\b")

// balanceCall matches a call of a generated query that does so, that reads
// the rows for an update, or that takes the ledger lock.
var balanceCall = regexp.MustCompile(`\.(LockBalances|ReadBalances|UpdateBalances?|LockLedgerShared|LockLedgerExclusive|CheckNoNewClose|RaiseCloses)\(`)

// W3-01 definition of done: only locks.go locks or updates balance rows. The
// SQL lives in queries/locks.sql, sqlc turns it into db/locks.sql.go and
// db/batch.go, and only locks.go calls those. Like TestOnlyInTenantTxUsesThePool this is a text
// search: a tripwire, not a proof.
func TestOnlyLocksTouchesBalances(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var writes, calls []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") || d.Name() == "bin" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(path)
		if ext != ".go" && ext != ".sql" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		text, err := os.ReadFile(path) // #nosec G304 G122 -- walks this repository
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if balanceWrite.Match(text) {
			writes = append(writes, rel)
		}
		if balanceCall.Match(text) {
			calls = append(calls, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Equality also proves that the patterns still find the real statements.
	if want := []string{"internal/store/db/batch.go", "internal/store/db/locks.sql.go", "internal/store/queries/locks.sql"}; !slices.Equal(writes, want) {
		t.Errorf("files that update or lock account_balances: %q, want %q", writes, want)
	}
	if want := []string{"internal/store/locks.go", "internal/store/strategy_racy.go"}; !slices.Equal(calls, want) {
		t.Errorf("files that call the locking queries: %q, want %q", calls, want)
	}
}

// The deliberately broken strategies of the concurrency suite must never be
// part of a normal build (spec W5-01, K1). Go reads a build constraint only
// before the package clause, so the first line has to be the tag.
func TestBrokenStrategiesNeedTheTag(t *testing.T) {
	text, err := os.ReadFile("strategy_racy.go")
	if err != nil {
		t.Fatal(err)
	}
	if first, _, _ := strings.Cut(string(text), "\n"); first != "//go:build racetest" {
		t.Errorf("strategy_racy.go starts with %q, want the racetest build tag", first)
	}
}

func TestBalanceWritePattern(t *testing.T) {
	for _, sql := range []string{
		"UPDATE account_balances SET closed = true",
		"update only public.account_balances as b set version = 1",
		"select * from account_balances\nwhere account_id = $1\nfor update",
		"SELECT 1 FROM accounts JOIN account_balances USING (x) FOR NO KEY UPDATE",
	} {
		if !balanceWrite.MatchString(sql) {
			t.Errorf("not matched: %s", sql)
		}
	}
	for _, sql := range []string{
		"SELECT * FROM account_balances WHERE account_id = $1",
		"GRANT SELECT, INSERT, UPDATE ON account_balances TO bahi_app",
		"SELECT 1 FROM account_balances; SELECT 1 FROM idempotency_keys FOR UPDATE",
	} {
		if balanceWrite.MatchString(sql) {
			t.Errorf("matched: %s", sql)
		}
	}
}

// The database is the backstop for limits: an update past one is refused and
// recognised, whatever the Go code checked before.
func TestLimitConstraintIsRecognised(t *testing.T) {
	s := newStore(t, Config{})
	f := newFixture(t, true) // limit_debits, balance 0
	err := asTenant(t, s, f.tenant, func(ctx context.Context, tx pgx.Tx) error {
		_, err := db.New(tx).UpdateBalances(ctx, db.UpdateBalancesParams{
			AccountIds: []uuid.UUID{f.account}, DebitsPosted: []int64{1}, CreditsPosted: []int64{0},
			DebitsPending: []int64{0}, CreditsPending: []int64{0},
		})
		return limitOr("update", err)
	})
	if !errors.Is(err, ErrLimitConstraint) {
		t.Errorf("err = %v, want ErrLimitConstraint", err)
	}
}
