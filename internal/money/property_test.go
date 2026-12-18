package money

import (
	"errors"
	"math"
	"testing"

	"pgregory.net/rapid"
)

// For any non-negative a and b, Add either reports overflow or returns a
// value at least as large as both inputs (W1-02 acceptance test).
func TestAddNonNegativeProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := rapid.Int64Range(0, math.MaxInt64).Draw(t, "a")
		b := rapid.Int64Range(0, math.MaxInt64).Draw(t, "b")
		sum, err := Add(a, b)
		if err != nil {
			if !errors.Is(err, ErrOverflow) {
				t.Fatalf("Add(%d, %d) returned unexpected error %v", a, b, err)
			}
			return
		}
		if sum < a || sum < b {
			t.Fatalf("Add(%d, %d) = %d, smaller than an input", a, b, sum)
		}
	})
}

// Sub undoes Add: whenever a+b fits, (a+b)-b == a.
func TestSubUndoesAddProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := rapid.Int64Range(0, math.MaxInt64).Draw(t, "a")
		b := rapid.Int64Range(0, math.MaxInt64).Draw(t, "b")
		sum, err := Add(a, b)
		if err != nil {
			return
		}
		back, err := Sub(sum, b)
		if err != nil || back != a {
			t.Fatalf("Sub(Add(%d, %d), %d) = %d, %v; want %d", a, b, b, back, err, a)
		}
	})
}

// Every int64 survives a format-then-parse round trip unchanged.
func TestWireRoundTripProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.Int64().Draw(t, "n")
		got, err := ParseMinor(FormatMinor(n))
		if err != nil || got != n {
			t.Fatalf("ParseMinor(FormatMinor(%d)) = %d, %v", n, got, err)
		}
	})
}
