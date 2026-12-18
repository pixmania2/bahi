package money

import (
	"errors"
	"math"
	"testing"
)

func TestAdd(t *testing.T) {
	tests := []struct {
		name    string
		a, b    int64
		want    int64
		wantErr error
	}{
		{"zero", 0, 0, 0, nil},
		{"small", 100, 250, 350, nil},
		{"just fits", math.MaxInt64 - 1, 1, math.MaxInt64, nil},
		{"max plus zero", math.MaxInt64, 0, math.MaxInt64, nil},
		{"overflow by one", math.MaxInt64, 1, 0, ErrOverflow},
		{"overflow both large", math.MaxInt64, math.MaxInt64, 0, ErrOverflow},
		{"negative operand fits", 10, -3, 7, nil},
		{"underflow", math.MinInt64, -1, 0, ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Add(tt.a, tt.b)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Add(%d, %d) error = %v, want %v", tt.a, tt.b, err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("Add(%d, %d) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestSub(t *testing.T) {
	tests := []struct {
		name    string
		a, b    int64
		want    int64
		wantErr error
	}{
		{"to zero", 5, 5, 0, nil},
		{"positive result", 500, 120, 380, nil},
		{"below zero", 5, 6, 0, ErrNegative},
		{"zero minus one", 0, 1, 0, ErrNegative},
		{"max minus max", math.MaxInt64, math.MaxInt64, 0, nil},
		{"overflow subtracting negative", math.MaxInt64, -1, 0, ErrOverflow},
		{"overflow below min", math.MinInt64, 1, 0, ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Sub(tt.a, tt.b)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Sub(%d, %d) error = %v, want %v", tt.a, tt.b, err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("Sub(%d, %d) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
}

func TestValidateLineAmount(t *testing.T) {
	tests := []struct {
		minor   int64
		wantErr error
	}{
		{0, ErrNotPositive},
		{-1, ErrNotPositive},
		{math.MinInt64, ErrNotPositive},
		{1, nil},
		{1<<53 - 1, nil},
		{1 << 53, nil}, // ADR-0008: the full int64 range, no 2^53 - 1 cap
		{math.MaxInt64, nil},
	}
	for _, tt := range tests {
		if err := ValidateLineAmount(tt.minor); !errors.Is(err, tt.wantErr) {
			t.Errorf("ValidateLineAmount(%d) = %v, want %v", tt.minor, err, tt.wantErr)
		}
	}
}
