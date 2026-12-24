package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/api/reqinfo"
	"github.com/pixmania2/bahi/internal/store"
)

// contextKey is unexported so no other package can read or overwrite the
// principal by using the same key.
type contextKey struct{}

// WithPrincipal returns a copy of ctx that carries p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// FromContext returns the principal Middleware stored, if any.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(contextKey{}).(Principal)
	return p, ok
}

// The same detail for every 401, whatever the reason, so a caller cannot
// learn whether a key exists or was revoked.
const unauthenticatedDetail = "Missing or invalid API key."

// Middleware authenticates every request with a. On success the next
// handler runs with the Principal in the request context. Otherwise it
// answers 401 unauthenticated and next does not run. If authentication could
// not be decided it answers 500 internal, or 503 if no database connection was
// free.
//
// It logs the reason for a failure, never the key or the header.
func Middleware(a Authenticator, log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, err := a.Authenticate(r.Context(), r)
			if err != nil {
				var ue *UnauthenticatedError
				if errors.As(err, &ue) {
					log.InfoContext(r.Context(), "authentication failed", slog.String("reason", ue.Reason))
					writeUnauthenticated(w, r)
					return
				}
				if errors.Is(err, store.ErrPoolTimeout) {
					log.WarnContext(r.Context(), "no database connection was free", slog.String("op", "authenticate"), slog.String("error", err.Error()))
					problem.WriteBusy(w, r, "The ledger is busy. Nothing was stored. Retry later.")
					return
				}
				log.ErrorContext(r.Context(), "authentication error", slog.String("error", err.Error()))
				problem.Write(w, r, problem.Internal, "", nil)
				return
			}
			reqinfo.SetTenant(r.Context(), p.TenantID) // for the access log
			next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
		})
	}
}

// RequireScope lets a request through only if its principal has scope:
// 403 forbidden otherwise. With no principal in the context (Middleware did
// not run) it fails closed with 401.
func RequireScope(scope string, log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := FromContext(r.Context())
			if !ok {
				log.ErrorContext(r.Context(), "scope check without a principal", slog.String("scope", scope))
				writeUnauthenticated(w, r)
				return
			}
			if !p.HasScope(scope) {
				log.InfoContext(r.Context(), "authorization failed",
					slog.String("subject", p.Subject), slog.String("scope", scope))
				problem.Write(w, r, problem.Forbidden, "This API key lacks the scope "+scope+".", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// writeUnauthenticated sends 401 with the challenge header RFC 6750 §3 asks
// for.
func writeUnauthenticated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="bahi"`)
	problem.Write(w, r, problem.Unauthenticated, unauthenticatedDetail, nil)
}
