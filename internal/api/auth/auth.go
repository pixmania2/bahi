// Package auth authenticates HTTP requests and checks scopes (design §11,
// open question Q5 as decided: static hashed API keys behind a small
// interface, so OIDC can replace them later without touching handlers).
//
// The tenant of a request comes only from the authenticated Principal,
// never from the request body or URL.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Principal is who is calling: the tenant the request acts for, a stable
// subject for audit fields such as created_by, and the granted scopes.
type Principal struct {
	TenantID string
	Subject  string
	Scopes   []string
}

// HasScope reports whether the principal was granted scope.
func (p Principal) HasScope(scope string) bool { return slices.Contains(p.Scopes, scope) }

// Authenticator turns a request's credentials into a Principal.
//
// It returns an error that wraps ErrUnauthenticated when the credentials
// are missing or not valid; the HTTP layer answers 401. Any other error
// means authentication could not be decided (for example the database is
// down); the HTTP layer answers 500, or 503 for store.ErrPoolTimeout.
type Authenticator interface {
	Authenticate(ctx context.Context, r *http.Request) (Principal, error)
}

// ErrUnauthenticated is wrapped by every "credentials not valid" error.
var ErrUnauthenticated = errors.New("unauthenticated")

// Reasons a request is unauthenticated. They are logged, never sent to the
// client: the client always gets the same 401, so it cannot tell an unknown
// key from a revoked one.
const (
	ReasonMissing   = "missing"   // no Authorization header
	ReasonMalformed = "malformed" // not "Bearer <key>", or the key is not in Bahi's key format
	ReasonUnknown   = "unknown"   // well-formed key that matches no stored key
	ReasonRevoked   = "revoked"   // the key was revoked
)

// UnauthenticatedError says why a request is unauthenticated. It never
// holds the key itself.
type UnauthenticatedError struct{ Reason string }

func (e *UnauthenticatedError) Error() string { return "unauthenticated: " + e.Reason }

// Unwrap lets errors.Is(err, ErrUnauthenticated) match.
func (e *UnauthenticatedError) Unwrap() error { return ErrUnauthenticated }

// Scopes (design §11). recon:write arrives with reconciliation.
const (
	ScopeLedgerRead   = "ledger:read"
	ScopeLedgerWrite  = "ledger:write"
	ScopeLedgerClose  = "ledger:close"
	ScopeLedgerSystem = "ledger:system" // may post to SYSTEM_ONLY accounts (enforced later, design Q12)
)

// KnownScopes lists every scope, in a fixed order. The api_keys table has a
// CHECK with the same list.
var KnownScopes = []string{ScopeLedgerRead, ScopeLedgerWrite, ScopeLedgerClose, ScopeLedgerSystem}

// ParseScopes parses a comma-separated scope list such as
// "ledger:read,ledger:write". It rejects an empty list and unknown scopes,
// and drops duplicates. The result is in KnownScopes order.
func ParseScopes(s string) ([]string, error) {
	seen := map[string]bool{}
	for part := range strings.SplitSeq(s, ",") {
		scope := strings.TrimSpace(part)
		if scope == "" {
			continue
		}
		if !slices.Contains(KnownScopes, scope) {
			return nil, fmt.Errorf("unknown scope %q (known: %s)", scope, strings.Join(KnownScopes, ", "))
		}
		seen[scope] = true
	}
	if len(seen) == 0 {
		return nil, errors.New("at least one scope is required")
	}
	var out []string
	for _, scope := range KnownScopes {
		if seen[scope] {
			out = append(out, scope)
		}
	}
	return out, nil
}
