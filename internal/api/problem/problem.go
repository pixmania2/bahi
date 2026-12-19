// Package problem writes RFC 9457 application/problem+json error responses
// (design §7.3).
//
// W2-01 needs only the authentication rows of the catalogue, so only those
// are defined here. W2-02 adds the rest of the catalogue and fills in
// `instance` with the trace id.
package problem

import (
	"encoding/json"
	"net/http"
)

// TypePrefix is the URI scheme for problem types (contract Q8:
// urn:bahi:problem:<slug>). It is the only place the scheme is spelled out.
const TypePrefix = "urn:bahi:problem:"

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

// The catalogue rows used so far.
var (
	Unauthenticated = Problem{Slug: "unauthenticated", Status: http.StatusUnauthorized, Title: "Unauthenticated"}
	Forbidden       = Problem{Slug: "forbidden", Status: http.StatusForbidden, Title: "Forbidden"}
	Internal        = Problem{Slug: "internal", Status: http.StatusInternalServerError, Title: "Internal error"}
)

// Write sends p as the response. detail is human-readable and may be empty.
// extensions are extra members for this problem type; they cannot replace
// the standard members (type, title, status, detail).
func Write(w http.ResponseWriter, _ *http.Request, p Problem, detail string, extensions map[string]any) {
	body := make(map[string]any, len(extensions)+4)
	for k, v := range extensions {
		body[k] = v
	}
	body["type"] = p.Type()
	body["title"] = p.Title
	body["status"] = p.Status
	if detail != "" {
		body["detail"] = detail
	}

	w.Header().Set("Content-Type", ContentType)
	w.WriteHeader(p.Status)
	// The status line is already sent, so an encoding error cannot be
	// reported to the client; the body is plain strings and numbers anyway.
	_ = json.NewEncoder(w).Encode(body)
}
