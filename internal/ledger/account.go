package ledger

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pixmania2/bahi/internal/money"
)

// AccountType is an account's place in the accounting equation. The string
// values match the API contract and the accounts.type check constraint.
type AccountType string

// The five account types. The zero value "" is not a valid AccountType.
const (
	TypeAsset     AccountType = "asset"
	TypeLiability AccountType = "liability"
	TypeEquity    AccountType = "equity"
	TypeIncome    AccountType = "income"
	TypeExpense   AccountType = "expense"
)

// Valid reports whether t is one of the five account types.
func (t AccountType) Valid() bool {
	switch t {
	case TypeAsset, TypeLiability, TypeEquity, TypeIncome, TypeExpense:
		return true
	}
	return false
}

// Flags is an account's flag set, one bit per flag, stored in
// accounts.flags. The bit values are fixed by migration 00002 and must
// never be renumbered.
type Flags int32

// The account flags (design §6.1). All are immutable after creation.
const (
	DebitsMustNotExceedCredits Flags = 1 << iota // 1: copied to account_balances.limit_debits
	CreditsMustNotExceedDebits                   // 2: copied to account_balances.limit_credits
	SystemOnly                                   // 4: only keys with ledger:system may move it (spec M2-13)
)

// flagNames lists the contract's flag names in bit order.
var flagNames = []struct {
	flag Flags
	name string
}{
	{DebitsMustNotExceedCredits, "DEBITS_MUST_NOT_EXCEED_CREDITS"},
	{CreditsMustNotExceedDebits, "CREDITS_MUST_NOT_EXCEED_DEBITS"},
	{SystemOnly, "SYSTEM_ONLY"},
}

// ParseFlag converts one contract flag name to its bit.
func ParseFlag(name string) (Flags, bool) {
	for _, f := range flagNames {
		if f.name == name {
			return f.flag, true
		}
	}
	return 0, false
}

// Names returns the contract names of the flags in f, in bit order. It is
// empty, never nil, when no flag is set, so it encodes as [] in JSON.
func (f Flags) Names() []string {
	names := []string{}
	for _, fn := range flagNames {
		if f&fn.flag != 0 {
			names = append(names, fn.name)
		}
	}
	return names
}

// Length limits from the contract (NewAccount).
const (
	maxAccountCodeLen = 64
	maxAccountNameLen = 200
)

// AccountSpec describes an account to create: a chart template line or one
// element of POST /v1/accounts.
type AccountSpec struct {
	Code  string
	Name  string
	Type  AccountType
	Asset string
	Flags Flags
}

// FieldProblem says what is wrong with one field. Field is the contract's
// field name, for example "code".
type FieldProblem struct {
	Field  string
	Reason string
}

// Check returns every problem with s, or nil if it is well-formed. Whether
// the asset is registered and the code is free needs the database, so the
// store checks those.
func (s AccountSpec) Check() []FieldProblem {
	var out []FieldProblem
	if !ValidAccountCode(s.Code) {
		out = append(out, FieldProblem{"code", "must be 1 to 64 characters from A-Z, a-z, 0-9, ':', '_' and '-'"})
	}
	if reason := CheckName(s.Name, maxAccountNameLen); reason != "" {
		out = append(out, FieldProblem{"name", reason})
	}
	if !s.Type.Valid() {
		out = append(out, FieldProblem{"type", "must be one of asset, liability, equity, income, expense"})
	}
	if !money.ValidCode(s.Asset) {
		out = append(out, FieldProblem{"asset", "is not a valid asset code"})
	}
	return out
}

// CheckName returns why name is not a valid display name of at most maxLen
// characters, or "" if it is. Length counts Unicode characters, as JSON
// Schema's maxLength does, not bytes. NUL is refused because a PostgreSQL
// text column cannot store it.
func CheckName(name string, maxLen int) string {
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		return "is required"
	case n > maxLen:
		return "must be at most " + strconv.Itoa(maxLen) + " characters"
	case strings.ContainsRune(name, 0):
		return "must not contain the NUL character"
	}
	return ""
}

// ValidAccountCode reports whether code matches the contract's AccountCode pattern
// ^[A-Za-z0-9:_-]{1,64}$. A colon (2100:sup-x) is only a naming convention.
func ValidAccountCode(code string) bool {
	if len(code) == 0 || len(code) > maxAccountCodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		switch c := code[i]; {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == ':', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
