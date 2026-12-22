package api

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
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
