package middleware

import (
	"log/slog"
	"net/http"

	"github.com/pixmania2/bahi/internal/api/problem"
)

// HeaderIdempotencyKey is the request header every mutating call carries
// (ADR-0003, design §7.1).
const HeaderIdempotencyKey = "Idempotency-Key"

// ValidIdempotencyKey reports whether key has the contract's format:
// 1 to 255 visible ASCII characters (0x21 to 0x7E), so no spaces, control
// characters or non-ASCII (open question Q10 as decided: opaque, at most
// 255). The format lives only here so a change is one edit.
func ValidIdempotencyKey(key string) bool {
	if len(key) < 1 || len(key) > 255 {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7E {
			return false
		}
	}
	return true
}

// RequireIdempotencyKey answers 400 idempotency-key-missing when a
// mutating request (any method other than GET, HEAD and OPTIONS) has no
// valid Idempotency-Key header: absent, empty, sent twice, or not in the
// format ValidIdempotencyKey accepts. Read-only requests pass through.
//
// The server applies it to the whole /v1 router rather than route by
// route, so a new POST route cannot forget it.
func RequireIdempotencyKey(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			values := r.Header.Values(HeaderIdempotencyKey)
			if len(values) != 1 || !ValidIdempotencyKey(values[0]) {
				// The key itself is not logged: it is client-chosen text.
				log.InfoContext(r.Context(), "idempotency key missing or malformed",
					slog.Int("header_count", len(values)))
				problem.Write(w, r, problem.IdempotencyKeyMissing,
					"Mutating requests need one Idempotency-Key header of 1 to 255 visible ASCII characters.", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
