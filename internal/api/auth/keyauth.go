package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/store/db"
)

// KeyFinder looks up a stored key by its hash. *store.Store implements it.
// It returns store.ErrNotFound when no key has that hash.
type KeyFinder interface {
	APIKeyByHash(ctx context.Context, keyHash []byte) (db.ApiKey, error)
}

// KeyAuthenticator authenticates "Authorization: Bearer <key>" requests
// against the api_keys table.
type KeyAuthenticator struct {
	keys   KeyFinder
	pepper []byte
}

// NewKeyAuthenticator returns a KeyAuthenticator. pepper is the value of
// BAHI_KEY_PEPPER and must be the one the keys were created with.
func NewKeyAuthenticator(keys KeyFinder, pepper []byte) (*KeyAuthenticator, error) {
	if err := CheckPepper(pepper); err != nil {
		return nil, err
	}
	return &KeyAuthenticator{keys: keys, pepper: pepper}, nil
}

// Authenticate implements Authenticator.
//
// Steps:
//  1. Read exactly one Authorization header of the form "Bearer <key>"
//     (scheme case-insensitive, RFC 9110 §11.1). Else: missing or malformed.
//  2. Check the key's format (prefix, length, base64url). Else: malformed.
//     No database query is made for junk.
//  3. Hash it with the pepper and look the hash up. No row: unknown.
//  4. Compare the stored hash with ours in constant time. (The lookup
//     already matched it; this keeps the final decision free of an early
//     exit on the first differing byte.)
//  5. A revoked key is rejected: revoked.
//  6. Return the key's tenant, a subject naming the key, and its scopes.
func (a *KeyAuthenticator) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	key, reason := bearerKey(r)
	if reason != "" {
		return Principal{}, &UnauthenticatedError{Reason: reason}
	}

	hash := HashKey(a.pepper, key)
	k, err := a.keys.APIKeyByHash(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		return Principal{}, &UnauthenticatedError{Reason: ReasonUnknown}
	}
	if err != nil {
		return Principal{}, fmt.Errorf("auth: %w", err)
	}
	if subtle.ConstantTimeCompare(k.KeyHash, hash) != 1 {
		return Principal{}, &UnauthenticatedError{Reason: ReasonUnknown}
	}
	if k.RevokedAt.Valid {
		return Principal{}, &UnauthenticatedError{Reason: ReasonRevoked}
	}
	return Principal{
		TenantID: k.TenantID.String(),
		Subject:  "apikey:" + k.ID.String(),
		Scopes:   k.Scopes,
	}, nil
}

// bearerKey extracts the key from the Authorization header. It returns a
// non-empty reason when the header is missing or malformed.
func bearerKey(r *http.Request) (key, reason string) {
	values := r.Header.Values("Authorization")
	switch {
	case len(values) == 0:
		return "", ReasonMissing
	case len(values) > 1:
		return "", ReasonMalformed
	}
	scheme, key, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !wellFormed(key) {
		return "", ReasonMalformed
	}
	return key, ""
}
