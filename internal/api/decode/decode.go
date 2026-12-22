// Package decode reads JSON request bodies strictly.
//
// A body is accepted only if it is at most MaxBodyBytes, holds exactly one
// JSON document, has no member the target struct does not declare (names
// match exactly, including case), has no duplicate member, and every value
// has the JSON type the target field expects. Amounts use the Amount type:
// a base-10 integer string within int64 (design Q15, ADR-0008); a JSON
// number there is rejected.
//
// Every failure is reported as validation-failed with one entry per problem
// found, each with a JSON Pointer (RFC 6901) to the offending value.
//
// How it works, in four steps over the same bytes:
//
//  1. Read the body, at most MaxBodyBytes + 1 bytes so an oversized body is
//     detected without reading all of it.
//  2. Tokenise it with encoding/json's streaming Decoder into a generic tree
//     (maps, slices, strings, json.Number, bools, nil). This pass finds
//     malformed JSON, duplicate members and trailing data.
//  3. Walk the tree next to the Go type of the target (reflection) and
//     collect every type mismatch, unknown member and bad amount, each with
//     its pointer. encoding/json alone cannot do this: it stops at the first
//     error, matches member names case-insensitively, keeps the last of two
//     duplicate members, and does not say where an unknown field is.
//  4. Only if the walk found nothing, unmarshal into the target with
//     encoding/json. By then the shape is known to be right.
package decode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/money"
)

// MaxBodyBytes is the largest request body accepted: 1 MiB.
const MaxBodyBytes = 1 << 20

// MaxErrors caps the number of entries in one validation-failed response.
const MaxErrors = 50

// Error is a request body that failed validation. Errors has at least one
// entry.
type Error struct {
	Errors []problem.FieldError
}

func (e *Error) Error() string {
	parts := make([]string, len(e.Errors))
	for i, fe := range e.Errors {
		parts[i] = fmt.Sprintf("%q: %s", fe.Pointer, fe.Reason)
	}
	return "decode: " + strings.Join(parts, "; ")
}

func bodyError(reason string) *Error {
	return &Error{Errors: []problem.FieldError{{Pointer: "", Reason: reason}}}
}

// Decode reads one JSON document from r into dst, which must be a non-nil
// pointer to a struct. It returns an *Error when the body is not valid for
// dst, and another error only when reading r fails.
func Decode(r io.Reader, dst any) error {
	// Pass 1: read, with the cap.
	body, err := io.ReadAll(io.LimitReader(r, MaxBodyBytes+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return bodyError(tooLarge)
		}
		return fmt.Errorf("decode: read body: %w", err)
	}
	if len(body) > MaxBodyBytes {
		return bodyError(tooLarge)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return bodyError("request body is empty")
	}

	// Pass 2: tokenise.
	tree, err := parse(body)
	if err != nil {
		return err
	}

	// Pass 3: check the tree against the target type.
	w := walker{}
	w.check(tree, typeOfTarget(dst), "")
	if len(w.errs) > 0 {
		return &Error{Errors: w.errs}
	}

	// Pass 4: fill dst. The walk has already checked every member, so an
	// error here means a type the walker does not inspect (one with its own
	// UnmarshalJSON) rejected its value.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return &Error{Errors: []problem.FieldError{{Pointer: dottedToPointer(te.Field), Reason: "has the wrong type"}}}
		}
		return bodyError("invalid value: " + err.Error())
	}
	return nil
}

const tooLarge = "request body is larger than 1 MiB"

// Body decodes the request body into dst. If the body is not valid it
// writes the 400 validation-failed response and returns false; the handler
// should then return without writing anything else.
//
// Body does not check Content-Type; any media type is read as JSON.
func Body(w http.ResponseWriter, r *http.Request, dst any) bool {
	err := Decode(http.MaxBytesReader(w, r.Body, MaxBodyBytes), dst)
	if err == nil {
		return true
	}
	var de *Error
	if errors.As(err, &de) {
		problem.WriteValidation(w, r, "The request body is not valid.", de.Errors)
		return false
	}
	// Reading the body failed (the client went away mid-upload, or a
	// network error). The body was incomplete, so it is not valid either.
	problem.WriteValidation(w, r, "The request body could not be read.",
		[]problem.FieldError{{Pointer: "", Reason: "request body could not be read"}})
	return false
}

// OptionalBody is Body for an operation whose request body may be left out.
// It then leaves dst as it is and returns true.
func OptionalBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	// Content-Length does not settle it: it is unknown for a chunked request.
	// Peek looks at the first byte without consuming it.
	body := bufio.NewReader(r.Body)
	if _, err := body.Peek(1); errors.Is(err, io.EOF) {
		return true
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{body, r.Body}
	return Body(w, r, dst)
}

// Amount is an integer amount in minor units, sent on the wire as a
// base-10 integer string over the full int64 range (ADR-0008, design Q15).
// Whether it may be zero or negative depends on the field; the ledger checks
// that, not the decoder.
type Amount int64

// UnmarshalJSON accepts only a JSON string in money.ParseMinor's form.
// The walker reports bad amounts with their pointer before this runs; the
// checks here keep Amount safe if it is ever decoded some other way.
func (a *Amount) UnmarshalJSON(b []byte) error {
	var s string
	if len(b) == 0 || b[0] != '"' {
		return errors.New("amount must be a JSON string")
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	n, err := money.ParseMinor(s)
	if err != nil {
		return err
	}
	*a = Amount(n)
	return nil
}

// MarshalJSON writes the amount as a base-10 integer string.
func (a Amount) MarshalJSON() ([]byte, error) {
	return []byte(`"` + money.FormatMinor(int64(a)) + `"`), nil
}

// amountReason explains why s is not a valid amount.
func amountReason(s string) string {
	if _, err := money.ParseMinor(s); err != nil {
		if errors.Is(err, money.ErrRange) {
			return "amount is outside the signed 64-bit range"
		}
		return "amount must be a base-10 integer string: digits with an optional leading minus, no leading zeros, fraction or exponent"
	}
	return ""
}
