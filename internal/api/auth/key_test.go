package auth

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestGenerateKey(t *testing.T) {
	a, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two generated keys are equal")
	}
	for _, k := range []string{a, b} {
		if !strings.HasPrefix(k, KeyPrefix) || len(k) != len(KeyPrefix)+encodedLen {
			t.Errorf("key %q: wrong prefix or length", k)
		}
		if !wellFormed(k) {
			t.Errorf("generated key %q is not well-formed", k)
		}
	}
}

func TestWellFormed(t *testing.T) {
	good, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body := strings.TrimPrefix(good, KeyPrefix)
	bad := map[string]string{
		"empty":           "",
		"no prefix":       body,
		"wrong prefix":    "bahx_" + body,
		"short":           good[:len(good)-1],
		"long":            good + "A",
		"padding":         KeyPrefix + body[:42] + "=",
		"std alphabet":    KeyPrefix + strings.Repeat("+", 43),
		"non-canonical":   KeyPrefix + body[:42] + "B", // last char carries unused bits
		"whitespace":      KeyPrefix + body[:42] + " ",
		"prefix only":     KeyPrefix,
		"uppercase BAHI_": "BAHI_" + body,
	}
	for name, k := range bad {
		if wellFormed(k) {
			t.Errorf("%s: %q accepted", name, k)
		}
	}
}

func TestHashKey(t *testing.T) {
	p1 := bytes.Repeat([]byte("a"), MinPepperLen)
	p2 := bytes.Repeat([]byte("b"), MinPepperLen)
	h := HashKey(p1, "bahi_x")
	if len(h) != 32 {
		t.Fatalf("hash length = %d, want 32", len(h))
	}
	if !bytes.Equal(h, HashKey(p1, "bahi_x")) {
		t.Error("hash is not deterministic")
	}
	if bytes.Equal(h, HashKey(p2, "bahi_x")) {
		t.Error("pepper does not change the hash")
	}
	if bytes.Equal(h, HashKey(p1, "bahi_y")) {
		t.Error("key does not change the hash")
	}
}

func TestCheckPepper(t *testing.T) {
	if err := CheckPepper(bytes.Repeat([]byte("x"), MinPepperLen-1)); err == nil {
		t.Error("short pepper accepted")
	}
	if err := CheckPepper(bytes.Repeat([]byte("x"), MinPepperLen)); err != nil {
		t.Error(err)
	}
}

func TestParseScopes(t *testing.T) {
	got, err := ParseScopes(" ledger:write, ledger:read ,ledger:write,")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ledger:read", "ledger:write"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, bad := range []string{"", " , ", "ledger:admin", "ledger:read,recon:write", "LEDGER:READ"} {
		if _, err := ParseScopes(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestBearerKey(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		headers []string
		reason  string
	}{
		{"missing", nil, ReasonMissing},
		{"bearer", []string{"Bearer " + key}, ""},
		{"scheme case-insensitive", []string{"bearer " + key}, ""},
		{"empty", []string{""}, ReasonMalformed},
		{"no key", []string{"Bearer"}, ReasonMalformed},
		{"no key, space", []string{"Bearer "}, ReasonMalformed},
		{"basic", []string{"Basic " + key}, ReasonMalformed},
		{"two spaces", []string{"Bearer  " + key}, ReasonMalformed},
		{"trailing", []string{"Bearer " + key + " x"}, ReasonMalformed},
		{"not a bahi key", []string{"Bearer some-other-token"}, ReasonMalformed},
		{"two headers", []string{"Bearer " + key, "Bearer " + key}, ReasonMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, h := range tt.headers {
				r.Header.Add("Authorization", h)
			}
			got, reason := bearerKey(r)
			if reason != tt.reason {
				t.Fatalf("reason = %q, want %q", reason, tt.reason)
			}
			if reason == "" && got != key {
				t.Errorf("key = %q, want %q", got, key)
			}
		})
	}
}
