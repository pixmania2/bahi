package ledger

import (
	"errors"
	"fmt"

	"github.com/pixmania2/bahi/internal/money"
)

// Balance is one account's row in account_balances: four totals that are
// never negative, the copied limit flags, and a change counter (ADR-0002).
type Balance struct {
	DebitsPosted   int64
	CreditsPosted  int64
	DebitsPending  int64
	CreditsPending int64
	LimitDebits    bool // DEBITS_MUST_NOT_EXCEED_CREDITS
	LimitCredits   bool // CREDITS_MUST_NOT_EXCEED_DEBITS
	Closed         bool
	Version        int64
}

// Apply works out what an entry does to the balances of the accounts it
// touches (spec §2). balances holds their current, locked rows. The result
// holds the new rows of the touched accounts; balances itself is never
// changed, so on an error nothing has happened.
//
// For KindPost and KindPending, lines are the entry's own. For KindCommit
// and KindVoid they are the lines of the pending entry being resolved: a
// void has no lines of its own. Calling Apply with no lines is therefore
// always a mistake and gives ErrInternal.
//
// If an entry breaks several rules, a closed account is reported before a
// limit, and within each rule the account that comes first in the lines. A
// total that no longer fits in an int64 is ErrInvalidEntry, found before
// limits are checked.
func Apply(kind Kind, lines []Line, balances map[AccountID]Balance) (map[AccountID]Balance, error) {
	if len(lines) == 0 {
		return nil, ErrInternal{Reason: "apply: no lines"}
	}

	out := make(map[AccountID]Balance, len(balances))
	firstLines := make([]Line, 0, len(lines)) // the first line on each account, in line order
	for _, l := range lines {
		if _, seen := out[l.AccountID]; seen {
			continue
		}
		b, ok := balances[l.AccountID]
		if !ok {
			return nil, ErrInternal{Reason: fmt.Sprintf("apply: no balance row for account %s", l.AccountID)}
		}
		if b.Closed && kind != KindVoid { // A7
			return nil, ErrAccountClosed{l.AccountID}
		}
		version, err := money.Add(b.Version, 1) // A9: once per account, not per line
		if err != nil {
			return nil, ErrInternal{"apply: version", err}
		}
		b.Version = version
		out[l.AccountID] = b
		firstLines = append(firstLines, l)
	}

	for _, l := range lines {
		b := out[l.AccountID] // a copy: Balance is a struct, not a pointer
		err := b.move(kind, l)
		switch {
		case errors.Is(err, money.ErrOverflow): // A8: valid amounts can add up to this
			return nil, ErrInvalidEntry{fmt.Sprintf("line %d takes an account total past the largest amount allowed", l.LineNo)}
		case err != nil: // A8, A10: only a bug gets here
			return nil, ErrInternal{fmt.Sprintf("apply: %s, line %d", kind, l.LineNo), err}
		}
		out[l.AccountID] = b
	}

	if kind == KindPost || kind == KindPending { // A5; A6 says why not the others
		for _, l := range firstLines {
			if out[l.AccountID].overLimit() {
				return nil, ErrLimitExceeded{Account: l.AccountID, Line: l.LineNo}
			}
		}
	}
	return out, nil
}

// move applies one line to b (rules A1 to A4). Amounts are positive and
// nothing here subtracts from a posted total, so posted totals only grow
// (A10).
func (b *Balance) move(kind Kind, l Line) error {
	if err := money.ValidateLineAmount(l.AmountMinor); err != nil {
		return err
	}
	// Pick the pair of totals on the line's side. They are pointers into b,
	// so the assignments below change b itself.
	var posted, pending *int64
	switch l.Direction {
	case Debit:
		posted, pending = &b.DebitsPosted, &b.DebitsPending
	case Credit:
		posted, pending = &b.CreditsPosted, &b.CreditsPending
	default:
		return fmt.Errorf("unknown direction %q", l.Direction)
	}

	var err error
	switch kind {
	case KindPost: // A1
		*posted, err = money.Add(*posted, l.AmountMinor)
	case KindPending: // A2
		*pending, err = money.Add(*pending, l.AmountMinor)
	case KindCommit: // A3
		if *pending, err = money.Sub(*pending, l.AmountMinor); err != nil {
			return err
		}
		*posted, err = money.Add(*posted, l.AmountMinor)
	case KindVoid: // A4
		*pending, err = money.Sub(*pending, l.AmountMinor)
	default:
		return fmt.Errorf("unknown entry kind %q", kind)
	}
	return err
}

// overLimit reports whether b breaks one of its limit flags (A5).
func (b Balance) overLimit() bool {
	return b.LimitDebits && exceeds(b.DebitsPosted, b.DebitsPending, b.CreditsPosted) ||
		b.LimitCredits && exceeds(b.CreditsPosted, b.CreditsPending, b.DebitsPosted)
}

// exceeds reports whether posted + pending > limit, for totals that are not
// negative. It compares pending with the room that is left instead of adding
// the two, because the sum might not fit in an int64.
func exceeds(posted, pending, limit int64) bool {
	room, err := money.Sub(limit, posted)
	return err != nil || pending > room // an error means posted alone is above the limit
}
