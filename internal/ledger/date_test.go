package ledger

import (
	"testing"
	"time"
)

// The business day changes at midnight in Asia/Kolkata, which is 18:30 UTC.
func TestBusinessDate(t *testing.T) {
	for instant, want := range map[string]string{
		"2026-03-31T18:29:59.999999Z": "2026-03-31",
		"2026-03-31T18:30:00Z":        "2026-04-01",
		"2026-03-31T23:30:00-05:00":   "2026-04-01", // whatever zone t is in
		"2026-12-31T18:30:00Z":        "2027-01-01",
	} {
		at, err := time.Parse(time.RFC3339Nano, instant)
		if err != nil {
			t.Fatal(err)
		}
		if got := BusinessDate(at); got.String() != want {
			t.Errorf("BusinessDate(%s) = %s, want %s", instant, got, want)
		}
	}
}

func TestDateAfter(t *testing.T) {
	day := func(s string) Date {
		d, err := ParseDate(s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, tc := range []struct {
		d, other Date
		want     bool
	}{
		{day("2026-04-01"), day("2026-03-31"), true},
		{day("2026-03-31"), day("2026-03-31"), false},
		{day("2026-03-31"), day("2026-04-01"), false},
		{day("2026-01-01"), day("0999-12-31"), true},
		{day("0001-01-01"), Date{}, true},
		{Date{}, Date{}, false},
	} {
		if got := tc.d.After(tc.other); got != tc.want {
			t.Errorf("%q after %q = %v, want %v", tc.d, tc.other, got, tc.want)
		}
	}
}
