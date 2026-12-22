package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
)

// Every statement of a read transaction sees the same moment: a posting that
// commits in between is invisible to all of them. Without that, a statement's
// opening balance and its lines could disagree.
func TestReadTxSeesOneSnapshot(t *testing.T) {
	p := newPoster(t, Config{})
	date, err := ledger.ParseDate(testDate)
	if err != nil {
		t.Fatal(err)
	}
	totals := func(ctx context.Context, tx pgx.Tx) int64 {
		t.Helper()
		sum, err := db.New(tx).PostedTotalsThrough(ctx, db.PostedTotalsThroughParams{AccountID: p.bank, Through: toDate(date)})
		if err != nil {
			t.Fatal(err)
		}
		return sum.Debits
	}

	p.mustPost("before", p.input(p.bank, p.sales, 100))
	err = p.s.inTenantReadTx(context.Background(), p.tenant, func(tx pgx.Tx) error {
		first := totals(context.Background(), tx)
		p.mustPost("during", p.input(p.bank, p.sales, 10)) // does not wait for the reader either
		if second := totals(context.Background(), tx); first != 100 || second != 100 {
			t.Errorf("totals = %d then %d, want 100 twice", first, second)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.s.BalanceAsOf(context.Background(), p.tenant, p.bank, date)
	if err != nil || b.Debits != 110 {
		t.Errorf("afterwards = %+v, %v, want debits 110", b, err)
	}
}

func TestReadTxRefusesWrites(t *testing.T) {
	p := newPoster(t, Config{})
	err := p.s.inTenantReadTx(context.Background(), p.tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `update account_balances set version = version + 1`)
		return err
	})
	wantCode(t, err, "25006") // read_only_sql_transaction
}
