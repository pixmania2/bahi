package api

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
)

// fieldErrors collects the problems of one request, so the client sees all
// of them at once (up to decode.MaxErrors).
type fieldErrors []problem.FieldError

func (e *fieldErrors) add(pointer, reason string) {
	if len(*e) < decode.MaxErrors {
		*e = append(*e, problem.FieldError{Pointer: pointer, Reason: reason})
	}
}

// reject writes 400 validation-failed and returns true if there are any
// problems.
func (e fieldErrors) reject(w http.ResponseWriter, r *http.Request) bool {
	if len(e) == 0 {
		return false
	}
	problem.WriteValidation(w, r, "The request body is not valid.", e)
	return true
}

// rejectQuery is reject for a request whose parameters are in the query.
func (e fieldErrors) rejectQuery(w http.ResponseWriter, r *http.Request) bool {
	if len(e) == 0 {
		return false
	}
	problem.WriteValidation(w, r, "The query parameters are not valid.", e)
	return true
}

// queryParams parses the query of r. allowed names the parameters the
// endpoint has. Any other one is an error, as an unknown member of a body is:
// a misspelt as_of would otherwise be ignored and answered with today's
// balance. So is one given twice, since there is no telling which was meant.
func queryParams(r *http.Request, allowed ...string) (url.Values, fieldErrors) {
	var errs fieldErrors
	q, err := url.ParseQuery(r.URL.RawQuery) // r.URL.Query() drops what it cannot parse
	if err != nil {
		errs.add("query:", "is not a valid query string")
		return nil, errs
	}
	for _, name := range slices.Sorted(maps.Keys(q)) {
		switch {
		case !slices.Contains(allowed, name):
			errs.add("query:"+name, "is not a parameter of this operation")
		case len(q[name]) > 1:
			errs.add("query:"+name, "must be given only once")
		}
	}
	return q, errs
}

// queryDate reads a required date parameter.
func queryDate(q url.Values, name string, errs *fieldErrors) ledger.Date {
	if !q.Has(name) {
		errs.add("query:"+name, "is required")
		return ledger.Date{}
	}
	date, err := ledger.ParseDate(q.Get(name))
	if err != nil {
		errs.add("query:"+name, "must be a calendar date in the form YYYY-MM-DD")
	}
	return date
}

// parseUUID accepts only the canonical 36-character form. uuid.Parse alone
// also takes braces, a urn:uuid: prefix and no hyphens, which the contract
// does not allow.
func parseUUID(s string) (uuid.UUID, bool) {
	if len(s) != 36 {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }
