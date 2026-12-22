package ledger

import (
	"fmt"
	"time"
	// The time zone database, built into the binary, so that BusinessDate does
	// not depend on what the machine or container image has installed.
	_ "time/tzdata"
)

// kolkata is the zone of business dates (design §7.2).
var kolkata = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil { // impossible: time/tzdata has it
		panic(err)
	}
	return loc
}()

// Date is a business date in the Asia/Kolkata calendar (design §7.2). It has
// no time of day and no time zone, so unlike a time.Time it cannot move to
// the neighbouring day when a zone is converted.
//
// It holds the YYYY-MM-DD text, which is also what the content hash covers
// (spec H3). The field is unexported, so ParseDate is the only way to make a
// Date that is not zero, and every such Date is a real calendar date.
type Date struct{ iso string }

// ParseDate parses a date written as YYYY-MM-DD. It refuses dates that do
// not exist, such as 2026-02-29, and the year 0000, which PostgreSQL's date
// type does not have.
func ParseDate(s string) (Date, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil || t.Year() == 0 {
		return Date{}, fmt.Errorf("ledger: %q is not a calendar date in the form YYYY-MM-DD", s)
	}
	return Date{iso: s}, nil
}

// BusinessDate returns the date in Asia/Kolkata at the instant t. It is only
// for deciding what "today" is. The effective date of an entry always comes
// from the caller and is never derived from a clock (ADR-0011).
func BusinessDate(t time.Time) Date { return Date{iso: t.In(kolkata).Format(time.DateOnly)} }

// After reports whether d is later than other. Any date is later than the
// zero Date. Comparing the text is enough because years have four digits.
func (d Date) After(other Date) bool { return d.iso > other.iso }

// String returns the date as YYYY-MM-DD, or "" for the zero Date.
func (d Date) String() string { return d.iso }

// IsZero reports whether d is the zero Date, meaning "not supplied".
func (d Date) IsZero() bool { return d.iso == "" }
