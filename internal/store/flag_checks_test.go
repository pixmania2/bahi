package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/pixmania2/bahi/internal/testdb"
)

// Migration 00006: the database refuses unknown account flags, and balance
// rows whose limit copies differ from the account's flags.

const (
	flagsKnown  = "accounts_flags_known"
	limitsMatch = "account_balances_limits_match_flags"
)

// Every flag value is tried with every pair of copies. Exactly one pair is
// accepted for each value from 0 to 7, and other values are refused.
func TestAccountFlagsAndLimitCopies(t *testing.T) {
	f := newFixture(t, false)
	insertAccount := `insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type, flags)
		values ($1, $2, $3, $4, 'x', 'INR', 'asset', $5)`

	for _, flags := range []int{-2147483648, -1, 8, 9, 2147483647} {
		err := execAs(t, f.tenant, insertAccount, newID(t), f.tenant, f.ledger, fmt.Sprintf("bad-%d", flags), flags)
		wantConstraint(t, err, checkViolation, flagsKnown)
	}
	for flags := range 8 {
		id := newID(t)
		mustExecAs(t, f.tenant, insertAccount, id, f.tenant, f.ledger, fmt.Sprintf("ok-%d", flags), flags)
		debits, credits := flags&1 != 0, flags&2 != 0
		insertBalance := `insert into account_balances (account_id, tenant_id, limit_debits, limit_credits)
			values ($1, $2, $3, $4)`
		for _, c := range [][2]bool{{!debits, credits}, {debits, !credits}, {!debits, !credits}} {
			err := execAs(t, f.tenant, insertBalance, id, f.tenant, c[0], c[1])
			wantConstraint(t, err, foreignKeyViolation, limitsMatch)
		}
		mustExecAs(t, f.tenant, insertBalance, id, f.tenant, debits, credits)
	}
}

// After creation neither side can move away from the other: not the copy (the
// application role may update the balance row), and not the flags, even for a
// role that may update accounts.
func TestLimitCopiesCannotDrift(t *testing.T) {
	f := newFixture(t, true)

	for _, set := range []string{"limit_debits = false", "limit_credits = true"} {
		err := execAs(t, f.tenant, `update account_balances set `+set+` where account_id = $1`, f.account)
		wantConstraint(t, err, foreignKeyViolation, limitsMatch)
	}

	_, err := testdb.Pool(t, testdb.Superuser).Exec(context.Background(),
		`update accounts set flags = 0 where id = $1`, f.account)
	wantConstraint(t, err, foreignKeyViolation, limitsMatch)
}
