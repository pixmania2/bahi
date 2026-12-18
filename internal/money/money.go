package money

import (
	"errors"
	"math"
)

// Errors returned by the arithmetic and validation functions. Callers compare
// with errors.Is.
var (
	// ErrOverflow means the exact result does not fit in an int64.
	ErrOverflow = errors.New("money: int64 overflow")
	// ErrNegative means a subtraction would take a total below zero.
	ErrNegative = errors.New("money: result would be negative")
	// ErrNotPositive means a line amount is zero or negative.
	ErrNotPositive = errors.New("money: amount must be greater than zero")
)

// Amount is a quantity of one asset in integer minor units: paise for INR
// (scale 2), shares for a scale-0 security. The asset's scale says where the
// decimal point is; Amount itself never holds a fraction of a minor unit.
type Amount struct {
	Minor int64
	Asset string
}

// Add returns a + b, or ErrOverflow if the exact sum does not fit in an
// int64. Go's built-in + wraps around silently on overflow, so all ledger
// arithmetic goes through Add and Sub.
func Add(a, b int64) (int64, error) {
	// The sum overflows only when both operands have the same sign and the
	// result would pass the limit. Comparing against the limit minus one
	// operand checks this without computing the wrapped sum.
	if b > 0 && a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// Sub returns a - b. It returns ErrOverflow if the exact difference does not
// fit in an int64, and ErrNegative if the difference is below zero, because
// the totals it is used on (ADR-0002 cumulative debit and credit totals,
// pending reservations) are never negative.
func Sub(a, b int64) (int64, error) {
	if b < 0 && a > math.MaxInt64+b {
		return 0, ErrOverflow
	}
	if b > 0 && a < math.MinInt64+b {
		return 0, ErrOverflow
	}
	d := a - b
	if d < 0 {
		return 0, ErrNegative
	}
	return d, nil
}

// ValidateLineAmount checks the amount on one entry line: it must be greater
// than zero (direction is carried separately as debit or credit). Any
// positive int64 is accepted; the wire format is a decimal string, so there
// is no 2^53 - 1 cap (ADR-0008, design Q15).
func ValidateLineAmount(minor int64) error {
	if minor <= 0 {
		return ErrNotPositive
	}
	return nil
}
