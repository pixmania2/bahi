package ledger

import (
	"errors"
	"fmt"
	"slices"

	"github.com/pixmania2/bahi/internal/money"
)

// Kind is what an entry does. The string values match the API contract and
// the entries.kind check constraint.
type Kind string

// The four entry kinds (ADR-0005). The zero value "" is not a valid Kind.
const (
	KindPost    Kind = "post"    // moves value in the posted book
	KindPending Kind = "pending" // reserves value in the pending book
	KindCommit  Kind = "commit"  // turns a pending entry's reservation into posted value
	KindVoid    Kind = "void"    // releases a pending entry's reservation
)

// Direction is the side of a line. The values match entry_lines.direction
// and are what the content hash covers (spec H4); the API says "debit" and
// "credit" instead.
type Direction string

// The two directions. The zero value "" is not a valid Direction.
const (
	Debit  Direction = "D"
	Credit Direction = "C"
)

// Limits on the number of lines in an entry (spec V1; the maximum is
// provisional, design Q14).
const (
	MinLines = 2
	MaxLines = 500
)

// Account is the unchanging part of an account, as the rules need it.
type Account struct {
	ID       AccountID
	LedgerID LedgerID
	Code     string
	Asset    string
	Type     AccountType
	Flags    Flags
}

// Line is one debit or credit of a positive amount to one account.
type Line struct {
	LineNo      int // 1..n in request order
	AccountID   AccountID
	Asset       string // always the account's asset
	Direction   Direction
	AmountMinor int64
}

// ExternalRef is the producer's own identifier for the business event. The
// zero ExternalRef means the entry has none.
type ExternalRef struct {
	System string
	ID     string
}

// Entry is one journal entry.
//
// New entries are made only by NewEntry, Commit, Void and Reverse, which
// apply the rules. The fields are exported so that the store can also fill
// in an Entry it has read from the database, including a damaged one whose
// hash `bahi verify` must recompute. Treat an Entry as read-only.
type Entry struct {
	ID            EntryID
	LedgerID      LedgerID
	Kind          Kind
	EffectiveDate Date
	Description   string // "" means none
	ExternalRef   ExternalRef
	Reverses      EntryID // set only on a reversal
	Resolves      EntryID // set only on a commit or void
	Lines         []Line  // empty for a void
	ContentHash   [32]byte

	// ReversedBy and ResolvedBy say which later entry reversed or resolved
	// this one. They are looked up, not stored on the entry (ADR-0005), so
	// they are not hashed. The store must fill them in before it calls
	// Reverse, Commit or Void.
	ReversedBy EntryID
	ResolvedBy EntryID
}

// EntryInput is a request to create a post or pending entry.
type EntryInput struct {
	ID            EntryID // a new UUIDv7 from the caller (ADR-0009)
	LedgerID      LedgerID
	Kind          Kind
	EffectiveDate Date
	Description   string
	ExternalRef   ExternalRef
	Lines         []LineInput
}

// LineInput is one requested line. It names its account by AccountID or by
// AccountCode, never both. There is no asset: that is the account's (V4).
type LineInput struct {
	AccountID   AccountID
	AccountCode string
	Direction   Direction
	AmountMinor int64
}

// NewEntry builds a post or pending entry, or explains why it cannot
// (spec §1). accounts holds the accounts the lines refer to; a line whose
// account is missing from it, or is in another ledger, is refused.
//
// The checks run from the most basic to the most specific: malformed input
// (ErrValidation), number of lines (ErrInvalidEntry), accounts
// (ErrUnknownAccount), and balance (ErrUnbalanced).
func NewEntry(in EntryInput, accounts map[AccountID]Account) (Entry, error) {
	if in.ID.IsZero() {
		return Entry{}, errNoID
	}
	if problems := in.check(); len(problems) > 0 { // V2, V8, V9
		return Entry{}, ErrValidation{problems}
	}
	if n := len(in.Lines); n < MinLines || n > MaxLines { // V1
		return Entry{}, ErrInvalidEntry{fmt.Sprintf("must have %d to %d lines, got %d", MinLines, MaxLines, n)}
	}

	// Codes are unique within a ledger only, so accounts of other ledgers
	// stay out of the index (V3).
	byCode := make(map[string]AccountID, len(accounts))
	for id, a := range accounts {
		if a.LedgerID == in.LedgerID {
			byCode[a.Code] = id
		}
	}

	lines := make([]Line, len(in.Lines))
	for i, l := range in.Lines {
		id := l.AccountID
		if l.AccountCode != "" {
			id = byCode[l.AccountCode] // the zero id if absent, which is not in accounts
		}
		account, ok := accounts[id]
		if !ok || account.LedgerID != in.LedgerID { // V3
			return Entry{}, ErrUnknownAccount{Line: i + 1}
		}
		lines[i] = Line{
			LineNo:      i + 1, // V11
			AccountID:   id,
			Asset:       account.Asset, // V4
			Direction:   l.Direction,
			AmountMinor: l.AmountMinor,
		}
	}
	if err := checkBalanced(lines); err != nil { // V5, V6, V7
		return Entry{}, err
	}

	return seal(Entry{
		ID:            in.ID,
		LedgerID:      in.LedgerID,
		Kind:          in.Kind,
		EffectiveDate: in.EffectiveDate,
		Description:   in.Description,
		ExternalRef:   in.ExternalRef,
		Lines:         lines,
	}), nil
}

// check returns everything that is malformed in the input: rules V2, V8 and
// V9, and an external reference with only one of its two parts.
func (in EntryInput) check() []FieldProblem {
	var out []FieldProblem
	if in.Kind != KindPost && in.Kind != KindPending {
		out = append(out, FieldProblem{"mode", "must be post or pending"})
	}
	if in.EffectiveDate.IsZero() {
		out = append(out, dateRequired)
	}
	if (in.ExternalRef.System == "") != (in.ExternalRef.ID == "") {
		out = append(out, FieldProblem{"external_ref", "must have both system and id"})
	}
	for i, l := range in.Lines {
		path := fmt.Sprintf("lines/%d", i)
		if (l.AccountID == AccountID{}) == (l.AccountCode == "") {
			out = append(out, FieldProblem{path, "must have exactly one of account_id and account_code"})
		}
		if l.Direction != Debit && l.Direction != Credit {
			out = append(out, FieldProblem{path + "/direction", "must be debit or credit"})
		}
		if money.ValidateLineAmount(l.AmountMinor) != nil {
			out = append(out, FieldProblem{path + "/amount_minor", "must be greater than zero"})
		}
	}
	return out
}

// checkBalanced applies V5 and V7: for each asset, the debits must equal the
// credits. V6 follows, because every amount is positive: an asset with lines
// on one side only cannot balance. If several assets are out of balance, the
// one that appears first in the lines is reported.
func checkBalanced(lines []Line) error {
	type sums struct{ debits, credits int64 }
	totals := map[string]sums{}
	var assets []string // in order of first use, because map order is random
	for _, l := range lines {
		s, seen := totals[l.Asset]
		if !seen {
			assets = append(assets, l.Asset)
		}
		side := &s.debits
		if l.Direction == Credit {
			side = &s.credits
		}
		sum, err := money.Add(*side, l.AmountMinor)
		if err != nil {
			return ErrInvalidEntry{"the amounts in " + l.Asset + " add up to more than the largest amount allowed"}
		}
		*side = sum
		totals[l.Asset] = s
	}
	for _, asset := range assets {
		if s := totals[asset]; s.debits != s.credits {
			return ErrUnbalanced{Asset: asset, Debits: s.debits, Credits: s.credits}
		}
	}
	return nil
}

// Commit builds the entry that commits all of pending (spec §4). The new
// entry copies the pending lines into the posted book under its own date.
// To move the balances, call Apply with KindCommit and the same lines.
func Commit(id EntryID, pending Entry, effectiveDate Date, description string) (Entry, error) {
	if err := checkResolvable(id, pending); err != nil {
		return Entry{}, err
	}
	if effectiveDate.IsZero() { // C3
		return Entry{}, ErrValidation{[]FieldProblem{dateRequired}}
	}
	return seal(Entry{
		ID:            id,
		LedgerID:      pending.LedgerID,
		Kind:          KindCommit,
		EffectiveDate: effectiveDate,
		Description:   description,
		Resolves:      pending.ID,
		Lines:         slices.Clone(pending.Lines),
	}), nil
}

// Void builds the entry that cancels pending (spec §4). It has no lines and
// takes the pending entry's date. To move the balances, call Apply with
// KindVoid and the lines of the pending entry, not of the void.
func Void(id EntryID, pending Entry, description string) (Entry, error) {
	if err := checkResolvable(id, pending); err != nil {
		return Entry{}, err
	}
	return seal(Entry{
		ID:            id,
		LedgerID:      pending.LedgerID,
		Kind:          KindVoid,
		EffectiveDate: pending.EffectiveDate, // C4
		Description:   description,
		Resolves:      pending.ID,
	}), nil
}

func checkResolvable(id EntryID, pending Entry) error {
	switch {
	case id.IsZero():
		return errNoID
	case pending.Kind != KindPending: // C1
		return ErrNotPending{}
	case !pending.ResolvedBy.IsZero(): // C2
		return ErrAlreadyResolved{pending.ResolvedBy}
	}
	return nil
}

// Reversible reports whether e is of a kind that can be reversed (X1): a post
// that is not itself a reversal, or a commit. It does not say whether e has
// been reversed already.
func (e Entry) Reversible() bool {
	return e.Kind == KindCommit || e.Kind == KindPost && e.Reverses.IsZero()
}

// Reverse builds the entry that cancels the effect of original (spec §3): a
// post entry with the same lines and every direction flipped. An empty
// description becomes "Reversal of <original id>". The reversal never has an
// external reference, because the original's is unique in the ledger (X5).
func Reverse(id EntryID, original Entry, effectiveDate Date, description string) (Entry, error) {
	switch {
	case id.IsZero():
		return Entry{}, errNoID
	case !original.Reversible(): // X1
		return Entry{}, ErrNotReversible{}
	case !original.ReversedBy.IsZero(): // X2
		return Entry{}, ErrAlreadyReversed{original.ReversedBy}
	case effectiveDate.IsZero(): // X4
		return Entry{}, ErrValidation{[]FieldProblem{dateRequired}}
	}
	if description == "" {
		description = "Reversal of " + original.ID.String()
	}
	// Clone first: a slice is a view of shared memory, so flipping the lines
	// in place would change the original too.
	lines := slices.Clone(original.Lines)
	for i := range lines {
		if lines[i].Direction == Debit {
			lines[i].Direction = Credit
		} else {
			lines[i].Direction = Debit
		}
	}
	return seal(Entry{
		ID:            id,
		LedgerID:      original.LedgerID,
		Kind:          KindPost,
		EffectiveDate: effectiveDate,
		Description:   description,
		Reverses:      original.ID,
		Lines:         lines,
	}), nil
}

var (
	dateRequired = FieldProblem{"effective_date", "is required"}
	errNoID      = ErrInternal{"a new entry needs an id", errors.New("id is zero")}
)

// seal sets the content hash. It is the last step of every constructor, so
// no field may change after it (H1).
func seal(e Entry) Entry {
	e.ContentHash = Hash(e)
	return e
}
