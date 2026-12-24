// Package problem writes RFC 9457 application/problem+json error responses
// with the catalogue of design §7.3.
//
// Every response carries the five standard members: type, title, status,
// detail and instance. instance is the request's trace id as
// urn:trace:<id> (contract Problem.instance), so a client can quote it and
// an operator can find the log lines.
package problem

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/pixmania2/bahi/internal/api/reqinfo"
)

// TypePrefix is the URI scheme for problem types (contract Q8:
// urn:bahi:problem:<slug>). It is the only place the scheme is spelled out.
const TypePrefix = "urn:bahi:problem:"

// InstancePrefix is the scheme of the instance member (contract:
// "Trace id as urn:trace:<id>").
const InstancePrefix = "urn:trace:"

// ContentType is the media type of every problem response.
const ContentType = "application/problem+json"

// Problem is one row of the catalogue in design §7.3.
type Problem struct {
	Slug   string // stable identifier, e.g. "unauthenticated"
	Status int    // HTTP status code
	Title  string // fixed per type; never changes with the request
}

// Type is the problem's `type` member, e.g. "urn:bahi:problem:forbidden".
func (p Problem) Type() string { return TypePrefix + p.Slug }

// The catalogue, one value per row of design §7.3, in the table's order.
// Rule for the status: 422 when the request can never succeed as written,
// 409 when it conflicts with current state.
var (
	ValidationFailed         = Problem{"validation-failed", http.StatusBadRequest, "Validation failed"}
	IdempotencyKeyMissing    = Problem{"idempotency-key-missing", http.StatusBadRequest, "Idempotency-Key header missing or malformed"}
	Unauthenticated          = Problem{"unauthenticated", http.StatusUnauthorized, "Unauthenticated"}
	Forbidden                = Problem{"forbidden", http.StatusForbidden, "Forbidden"}
	NotFound                 = Problem{"not-found", http.StatusNotFound, "Not found or not accessible"}
	UnbalancedEntry          = Problem{"unbalanced-entry", http.StatusUnprocessableEntity, "Entry is not balanced"}
	InvalidEntry             = Problem{"invalid-entry", http.StatusUnprocessableEntity, "Invalid entry"}
	UnknownAccount           = Problem{"unknown-account", http.StatusUnprocessableEntity, "Unknown account"}
	NotPending               = Problem{"not-pending", http.StatusUnprocessableEntity, "Entry is not pending"}
	NotReversible            = Problem{"not-reversible", http.StatusUnprocessableEntity, "Entry cannot be reversed"}
	IdempotencyKeyReused     = Problem{"idempotency-key-reused", http.StatusConflict, "Idempotency-Key reused with a different request"}
	IdempotencyKeyInProgress = Problem{"idempotency-key-in-progress", http.StatusConflict, "Idempotency-Key in use by a request still in progress"}
	DuplicateExternalRef     = Problem{"duplicate-external-ref", http.StatusConflict, "External reference already used"}
	LimitExceeded            = Problem{"limit-exceeded", http.StatusConflict, "Account limit exceeded"}
	AccountClosed            = Problem{"account-closed", http.StatusConflict, "Account is closed"}
	PeriodClosed             = Problem{"period-closed", http.StatusConflict, "Period is closed"}
	AlreadyResolved          = Problem{"already-resolved", http.StatusConflict, "Pending entry already resolved"}
	AlreadyReversed          = Problem{"already-reversed", http.StatusConflict, "Entry already reversed"}
	DuplicateCode            = Problem{"duplicate-code", http.StatusConflict, "Code or name already used"}
	CloseNotForward          = Problem{"close-not-forward", http.StatusUnprocessableEntity, "Close date does not move the period forward"}
	CloseInFuture            = Problem{"close-in-future", http.StatusConflict, "Close date is in the future"}
	RetryExhausted           = Problem{"retry-exhausted", http.StatusServiceUnavailable, "Retries exhausted"}
	Internal                 = Problem{"internal", http.StatusInternalServerError, "Internal error"}
)

// Catalogue lists every problem type in the order of design §7.3. A test
// checks it against the design table row for row.
var Catalogue = []Problem{
	ValidationFailed, IdempotencyKeyMissing, Unauthenticated, Forbidden, NotFound,
	UnbalancedEntry, InvalidEntry, UnknownAccount, NotPending, NotReversible,
	IdempotencyKeyReused, IdempotencyKeyInProgress, DuplicateExternalRef, LimitExceeded,
	AccountClosed, PeriodClosed, AlreadyResolved, AlreadyReversed, DuplicateCode,
	CloseNotForward, CloseInFuture, RetryExhausted, Internal,
}

// FieldError is one entry of the validation-failed `errors` member.
// Pointer is a JSON Pointer (RFC 6901) into the request body ("" is the
// whole body), or "header:<name>" / "query:<name>" (contract Problem.errors).
type FieldError struct {
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
}

// Body returns the members of p's response body.
//
// detail is human-readable and may change between releases; when empty the
// title is used, so the member is always present. extensions are the
// machine-readable members for this problem type (design §7.3, last
// column); they cannot replace the standard members.
//
// instance is taken from the request context (reqinfo). It is omitted only
// when the context carries no request info, which happens in unit tests
// that call a handler without the server's middleware.
func Body(ctx context.Context, p Problem, detail string, extensions map[string]any) map[string]any {
	body := make(map[string]any, len(extensions)+5)
	for k, v := range extensions {
		body[k] = v
	}
	if detail == "" {
		detail = p.Title
	}
	body["type"] = p.Type()
	body["title"] = p.Title
	body["status"] = p.Status
	body["detail"] = detail
	if info := reqinfo.From(ctx); info != nil {
		body["instance"] = InstancePrefix + info.TraceID
	} else {
		delete(body, "instance")
	}
	return body
}

// Write sends p as the response. See Body for the parameters.
func Write(w http.ResponseWriter, r *http.Request, p Problem, detail string, extensions map[string]any) {
	w.Header().Set("Content-Type", ContentType)
	// A problem is about this request only; a cache must never reuse it.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(p.Status)
	// The status line is already sent, so an encoding error cannot be
	// reported to the client; the body is plain strings and numbers anyway.
	_ = json.NewEncoder(w).Encode(Body(r.Context(), p, detail, extensions))
}

// WriteBusy sends 503 retry-exhausted and tells the client to try again in a
// second.
func WriteBusy(w http.ResponseWriter, r *http.Request, detail string) {
	w.Header().Set("Retry-After", "1")
	Write(w, r, RetryExhausted, detail, nil)
}

// WriteValidation sends 400 validation-failed with the errors member.
func WriteValidation(w http.ResponseWriter, r *http.Request, detail string, errs []FieldError) {
	if errs == nil {
		errs = []FieldError{} // "errors": [] rather than null
	}
	Write(w, r, ValidationFailed, detail, map[string]any{"errors": errs})
}
