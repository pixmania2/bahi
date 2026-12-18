package money

import (
	"errors"
	"math"
	"testing"
)

func TestParseMinor(t *testing.T) {
	tests := []struct {
		in      string
		want    int64
		wantErr error
	}{
		{"0", 0, nil},
		{"1", 1, nil},
		{"1180000", 1180000, nil},
		{"-42", -42, nil},
		{"9223372036854775807", math.MaxInt64, nil},
		{"-9223372036854775808", math.MinInt64, nil},

		{"9223372036854775808", 0, ErrRange},
		{"-9223372036854775809", 0, ErrRange},
		{"99999999999999999999", 0, ErrSyntax}, // 20 digits: longer than the contract allows

		{"", 0, ErrSyntax},
		{"-", 0, ErrSyntax},
		{"-0", 0, ErrSyntax},
		{"+1", 0, ErrSyntax},
		{"007", 0, ErrSyntax},
		{"00", 0, ErrSyntax},
		{"1.5", 0, ErrSyntax},
		{"1e3", 0, ErrSyntax},
		{"1,000", 0, ErrSyntax},
		{" 1", 0, ErrSyntax},
		{"1 ", 0, ErrSyntax},
		{"0x10", 0, ErrSyntax},
		{"1_000", 0, ErrSyntax},
		{"١٢٣", 0, ErrSyntax}, // Arabic-Indic digits are not ASCII digits
		{"--1", 0, ErrSyntax},
	}
	for _, tt := range tests {
		got, err := ParseMinor(tt.in)
		if !errors.Is(err, tt.wantErr) {
			t.Errorf("ParseMinor(%q) error = %v, want %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && got != tt.want {
			t.Errorf("ParseMinor(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestFormatMinor(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{0, "0"},
		{1180000, "1180000"},
		{-42, "-42"},
		{math.MaxInt64, "9223372036854775807"},
		{math.MinInt64, "-9223372036854775808"},
	}
	for _, tt := range tests {
		if got := FormatMinor(tt.in); got != tt.want {
			t.Errorf("FormatMinor(%d) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
