package ledger

import (
	"fmt"
	"strings"
)

// Each error type below stands for one problem slug of design §7.3 and
// carries that problem's extension members as fields. Callers use errors.As
// to find out which one they have and to read the fields:
//
//	var e ledger.ErrUnbalanced
//	if errors.As(err, &e) { ... e.Asset ... }

// ErrValidation is validation-failed: the input is malformed. It lists every
// problem found, not only the first.
type ErrValidation struct {
	// Problems name their field as a path in the request body, for example
	// "lines/0/amount_minor". Positions in the path count from 0, as in a
	// JSON Pointer.
	Problems []FieldProblem
}

func (e ErrValidation) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = p.Field + " " + p.Reason
	}
	return "ledger: validation failed: " + strings.Join(parts, "; ")
}

// ErrInvalidEntry is invalid-entry: well-formed, but can never be an entry.
type ErrInvalidEntry struct{ Reason string }

func (e ErrInvalidEntry) Error() string { return "ledger: invalid entry: " + e.Reason }

// ErrUnknownAccount is unknown-account: the line's account does not exist in
// the entry's ledger. An account of another ledger gives the same error.
type ErrUnknownAccount struct{ Line int }

func (e ErrUnknownAccount) Error() string {
	return fmt.Sprintf("ledger: line %d: unknown account", e.Line)
}

// ErrUnbalanced is unbalanced-entry: debits and credits differ for an asset.
type ErrUnbalanced struct {
	Asset           string
	Debits, Credits int64
}

func (e ErrUnbalanced) Error() string {
	return fmt.Sprintf("ledger: unbalanced in %s: debits %d, credits %d", e.Asset, e.Debits, e.Credits)
}

// ErrLimitExceeded is limit-exceeded: the entry would break a limit flag of
// Account. Line is the entry's first line on that account.
type ErrLimitExceeded struct {
	Account AccountID
	Line    int
}

func (e ErrLimitExceeded) Error() string {
	return fmt.Sprintf("ledger: line %d: limit exceeded on account %s", e.Line, e.Account)
}

// ErrAccountClosed is account-closed: the entry touches a closed account.
type ErrAccountClosed struct{ Account AccountID }

func (e ErrAccountClosed) Error() string {
	return fmt.Sprintf("ledger: account %s is closed", e.Account)
}

// ErrSystemOnly is forbidden: the entry moves a SYSTEM_ONLY account, and the
// caller may not (spec M2-13). Line is the first line on such an account.
type ErrSystemOnly struct {
	Account AccountID
	Line    int
}

func (e ErrSystemOnly) Error() string {
	return fmt.Sprintf("ledger: line %d: account %s is SYSTEM_ONLY", e.Line, e.Account)
}

// ErrNotReversible is not-reversible: the entry is pending, a void, or
// itself a reversal.
type ErrNotReversible struct{}

func (ErrNotReversible) Error() string { return "ledger: entry cannot be reversed" }

// ErrAlreadyReversed is already-reversed.
type ErrAlreadyReversed struct{ ReversedBy EntryID }

func (e ErrAlreadyReversed) Error() string {
	return fmt.Sprintf("ledger: entry is already reversed by %s", e.ReversedBy)
}

// ErrNotPending is not-pending: a commit or void of an entry of another kind.
type ErrNotPending struct{}

func (ErrNotPending) Error() string { return "ledger: entry is not pending" }

// ErrAlreadyResolved is already-resolved: committed or voided before.
type ErrAlreadyResolved struct{ ResolvedBy EntryID }

func (e ErrAlreadyResolved) Error() string {
	return fmt.Sprintf("ledger: entry is already resolved by %s", e.ResolvedBy)
}

// ErrInternal is internal: a bug in Bahi or damaged data, never something
// the client did. Err is the underlying error, or nil.
type ErrInternal struct {
	Reason string
	Err    error
}

func (e ErrInternal) Error() string {
	if e.Err != nil {
		return "ledger: internal: " + e.Reason + ": " + e.Err.Error()
	}
	return "ledger: internal: " + e.Reason
}

// Unwrap lets errors.Is and errors.As see Err, for example money.ErrOverflow.
func (e ErrInternal) Unwrap() error { return e.Err }
