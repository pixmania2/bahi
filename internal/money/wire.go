package money

import (
	"errors"
	"fmt"
	"strconv"
)

// Errors returned by ParseMinor.
var (
	// ErrSyntax means the text is not in the contract's integer-string form.
	ErrSyntax = errors.New("money: amount must be a base-10 integer string")
	// ErrRange means the text is well formed but outside the int64 range.
	ErrRange = errors.New("money: amount is outside the signed 64-bit range")
)

// maxWireLen is the longest valid amount string: a minus sign and 19 digits.
const maxWireLen = 20

// ParseMinor parses an amount as it appears on the wire (ADR-0008, design
// Q15): a base-10 integer string matching ^(0|-?[1-9][0-9]{0,18})$ whose
// value fits in an int64. It is stricter than strconv.ParseInt, which also
// accepts a leading '+', leading zeros and "-0".
//
// Whether a value may be negative or zero depends on the field, so callers
// check that afterwards (ValidateLineAmount for line amounts).
func ParseMinor(s string) (int64, error) {
	if !wellFormed(s) {
		return 0, fmt.Errorf("%w: %q", ErrSyntax, s)
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		// wellFormed has ruled out every syntax error, so this is a range error.
		return 0, fmt.Errorf("%w: %q", ErrRange, s)
	}
	return n, nil
}

// FormatMinor renders n in the wire form ParseMinor accepts.
func FormatMinor(n int64) string {
	return strconv.FormatInt(n, 10)
}

// wellFormed checks the shape ^(0|-?[1-9][0-9]{0,18})$ byte by byte.
func wellFormed(s string) bool {
	if s == "0" {
		return true
	}
	digits := s
	if len(s) > 0 && s[0] == '-' {
		digits = s[1:]
	}
	if len(digits) == 0 || len(digits) > maxWireLen-1 || digits[0] == '0' {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}
