package ledger

import (
	"errors"
	"math"
	"testing"

	"github.com/pixmania2/bahi/internal/money"
)

func TestPostedAndAvailable(t *testing.T) {
	// All four totals differ, so using the wrong one changes the result.
	b := Balance{DebitsPosted: 500, CreditsPosted: 200, DebitsPending: 30, CreditsPending: 7}
	for _, tc := range []struct {
		typ               AccountType
		posted, available int64
	}{
		{TypeAsset, 300, 293},
		{TypeExpense, 300, 293},
		{TypeLiability, -300, -330},
		{TypeEquity, -300, -330},
		{TypeIncome, -300, -330},
	} {
		if got, err := b.Posted(tc.typ); got != tc.posted || err != nil {
			t.Errorf("%s: posted = %d, %v, want %d", tc.typ, got, err, tc.posted)
		}
		if got, err := b.Available(tc.typ); got != tc.available || err != nil {
			t.Errorf("%s: available = %d, %v, want %d", tc.typ, got, err, tc.available)
		}
	}
}

func TestBalanceAtTheLimits(t *testing.T) {
	b := Balance{CreditsPosted: math.MaxInt64}
	if got, err := b.Posted(TypeAsset); got != -math.MaxInt64 || err != nil {
		t.Errorf("posted = %d, %v", got, err)
	}
	b.CreditsPending = 1 // -MaxInt64 - 1 is the smallest int64
	if got, err := b.Available(TypeAsset); got != math.MinInt64 || err != nil {
		t.Errorf("available = %d, %v", got, err)
	}
	b.CreditsPending = 2
	if got, err := b.Available(TypeAsset); !errors.Is(err, money.ErrOverflow) {
		t.Errorf("available = %d, %v, want ErrOverflow", got, err)
	}
}
