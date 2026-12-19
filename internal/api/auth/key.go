package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// Key format: "bahi_" followed by 32 random bytes in unpadded base64url
// (43 characters), 48 characters in all. The prefix makes a leaked key easy
// to recognise (secret scanners, log reviews).
const (
	KeyPrefix    = "bahi_"
	keyBytes     = 32
	encodedLen   = 43 // base64.RawURLEncoding.EncodedLen(32)
	MinPepperLen = 32
)

// GenerateKey returns a new random API key. It is shown to the operator
// once and never stored: only HashKey's result is.
func GenerateKey() (string, error) {
	b := make([]byte, keyBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("auth: generate key: %w", err)
	}
	return KeyPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// wellFormed reports whether key has Bahi's key format. Checking the format
// first means junk is rejected without a database query.
func wellFormed(key string) bool {
	rest, ok := strings.CutPrefix(key, KeyPrefix)
	if !ok || len(rest) != encodedLen {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	return err == nil && len(b) == keyBytes
}

// HashKey returns SHA-256(pepper || key), the value stored in
// api_keys.key_hash.
//
// A fast hash is enough here because the key is 256 bits from a CSPRNG:
// there is nothing to guess, so slowing down each guess buys nothing. It
// would NOT be enough for passwords, which are low-entropy and need a slow,
// salted hash (argon2id, bcrypt). The pepper lives only in the environment,
// so a copy of the table alone cannot even be used to check a candidate key.
func HashKey(pepper []byte, key string) []byte {
	h := sha256.New()
	h.Write(pepper)
	h.Write([]byte(key))
	return h.Sum(nil)
}

// CheckPepper rejects a pepper that is too short to be a secret.
func CheckPepper(pepper []byte) error {
	if len(pepper) < MinPepperLen {
		return fmt.Errorf("auth: BAHI_KEY_PEPPER must be at least %d bytes (got %d)", MinPepperLen, len(pepper))
	}
	return nil
}
