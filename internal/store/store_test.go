package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/store/db"
)

func TestNewTimeouts(t *testing.T) {
	s, err := New(nil, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if s.cfg.LockTimeout != DefaultLockTimeout || s.cfg.StatementTimeout != DefaultStatementTimeout ||
		s.cfg.AcquireTimeout != DefaultAcquireTimeout {
		t.Errorf("defaults = %+v", s.cfg)
	}
	for _, cfg := range []Config{
		{LockTimeout: -time.Second},
		{StatementTimeout: time.Microsecond},
		{AcquireTimeout: -time.Second},
	} {
		if _, err := New(nil, cfg); err == nil {
			t.Errorf("New(%+v) succeeded, want an error", cfg)
		}
	}
}

func TestMillis(t *testing.T) {
	if got := millis(5 * time.Second); got != "5000ms" {
		t.Errorf("millis(5s) = %q, want 5000ms", got)
	}
}

// A committed transaction is visible afterwards; one whose fn returns an
// error leaves nothing behind.
func TestInTenantTxCommitAndRollback(t *testing.T) {
	s := newStore(t, Config{})
	d := seedTenant(t, s)
	kept, dropped := newID(t), newID(t)
	errBoom := errors.New("boom")

	err := asTenant(t, s, d.tenant, func(ctx context.Context, tx pgx.Tx) error {
		_, err := db.New(tx).InsertLedger(ctx, db.InsertLedgerParams{ID: kept, Name: "kept"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = asTenant(t, s, d.tenant, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := db.New(tx).InsertLedger(ctx, db.InsertLedgerParams{ID: dropped, Name: "dropped"}); err != nil {
			return err
		}
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v, want errBoom", err)
	}

	err = asTenant(t, s, d.tenant, func(ctx context.Context, tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.GetLedger(ctx, kept); err != nil {
			t.Errorf("kept ledger: %v", err)
		}
		_, err := q.GetLedger(ctx, dropped)
		wantNoRows(t, "dropped ledger", err)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// InsertAccount creates the balance row in the same statement, with the
// limit copies taken from the flags.
func TestInsertAccountCreatesBalanceRow(t *testing.T) {
	s := newStore(t, Config{})
	d := seedTenant(t, s)

	cases := []struct {
		flags                     int32
		limitDebits, limitCredits bool
	}{{0, false, false}, {1, true, false}, {2, false, true}, {4, false, false}}
	for _, c := range cases {
		id := newID(t)
		err := asTenant(t, s, d.tenant, func(ctx context.Context, tx pgx.Tx) error {
			q := db.New(tx)
			acc, err := q.InsertAccount(ctx, db.InsertAccountParams{
				ID: id, LedgerID: d.ledger, Code: id.String(), Name: "x",
				AssetCode: "INR", Type: "asset", Flags: c.flags,
			})
			if err != nil {
				return err
			}
			if acc.TenantID != d.tenant {
				t.Errorf("tenant_id = %v, want %v (from the setting)", acc.TenantID, d.tenant)
			}
			bal, err := q.GetBalance(ctx, id)
			if err != nil {
				return err
			}
			if bal.LimitDebits != c.limitDebits || bal.LimitCredits != c.limitCredits {
				t.Errorf("flags %d: limits (%v, %v), want (%v, %v)",
					c.flags, bal.LimitDebits, bal.LimitCredits, c.limitDebits, c.limitCredits)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("flags %d: %v", c.flags, err)
		}
	}
}

// lock_timeout from Config applies: a transaction that waits for a row lock
// held by another fails with lock_not_available instead of hanging.
func TestLockTimeout(t *testing.T) {
	holder := newStore(t, Config{})
	d := seedTenant(t, holder)
	waiter := newStore(t, Config{LockTimeout: 100 * time.Millisecond})
	ctx := context.Background()

	locked := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- holder.InTenantTx(ctx, d.tenant, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx,
				`select 1 from account_balances where account_id = $1 for no key update`, d.account); err != nil {
				close(locked)
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	start := time.Now()
	err := waiter.InTenantTx(ctx, d.tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update account_balances set version = version + 1 where account_id = $1`, d.account)
		return err
	})
	close(release)
	if herr := <-holderDone; herr != nil {
		t.Fatalf("holder: %v", herr)
	}
	wantCode(t, err, lockNotAvailable)
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("waited %v; lock_timeout of 100ms was not applied", waited)
	}
}

// statement_timeout from Config applies.
func TestStatementTimeout(t *testing.T) {
	s := newStore(t, Config{StatementTimeout: 100 * time.Millisecond})
	d := seedTenant(t, newStore(t, Config{}))

	err := asTenant(t, s, d.tenant, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_sleep(2)`)
		return err
	})
	wantCode(t, err, queryCanceled)
}
