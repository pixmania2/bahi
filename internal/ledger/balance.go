package ledger

import "github.com/pixmania2/bahi/internal/money"

// Net returns the signed balance of an account of type t with these debit
// and credit totals (design §3). Asset and expense accounts are
// debit-normal: debits - credits. Liability, equity and income accounts are
// credit-normal: credits - debits.
//
// The totals must not be negative. The result then always fits in an int64;
// the error is a guard.
func (t AccountType) Net(debits, credits int64) (int64, error) {
	switch t {
	case TypeAsset, TypeExpense:
		return money.Add(debits, -credits) // money.Sub refuses results below zero
	default:
		return money.Add(credits, -debits)
	}
}

// Posted returns the signed posted balance of an account of type t.
func (b Balance) Posted(t AccountType) (int64, error) {
	return t.Net(b.DebitsPosted, b.CreditsPosted)
}

// Available returns the posted balance less the pending amounts on the side
// that reduces it: pending credits on a debit-normal account, pending debits
// on a credit-normal one. Pending amounts on the other side are not counted
// until they are committed.
//
// It returns money.ErrOverflow if the result does not fit in an int64, which
// takes a posted balance and a pending total that are both near the limit.
func (b Balance) Available(t AccountType) (int64, error) {
	posted, err := b.Posted(t)
	if err != nil {
		return 0, err
	}
	reducing := b.DebitsPending
	if t == TypeAsset || t == TypeExpense {
		reducing = b.CreditsPending
	}
	return money.Add(posted, -reducing)
}
