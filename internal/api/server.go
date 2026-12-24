package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/middleware"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/telemetry"
)

// ReadyTimeout bounds the readiness check's database round trip.
const ReadyTimeout = 2 * time.Second

// Config is what the HTTP handler needs from the outside.
type Config struct {
	// Logger receives the access log and error logs. Wrap its handler
	// with reqinfo.LogHandler so lines carry the request and trace ids.
	Logger *slog.Logger
	// Telemetry records a span and the duration of each request (nil:
	// nothing is recorded).
	Telemetry *telemetry.Telemetry
	// Auth authenticates every /v1 request.
	Auth auth.Authenticator
	// Ready reports whether the database is reachable (GET /readyz).
	Ready func(context.Context) error
	// Routes registers the business routes on the /v1 router, which has
	// already applied authentication and the Idempotency-Key check.
	// `bahi serve` passes Routes(store, logger).
	Routes func(v1 chi.Router)
}

// NewHandler returns the root HTTP handler.
//
// Order of the middleware, outermost first, and why:
//
//  1. RequestInfo: ids first, so everything after can log them.
//  2. Trace: before the log, which then shows the span's trace id.
//  3. AccessLog: sees the final status, including a recovered panic's 500.
//  4. Recover: inside the log, so a panic still gets its access-log line.
//
// Then, for /v1 only:
//
//  5. auth.Middleware: 401 before anything else looks at the request, so
//     an unauthenticated caller learns nothing (not even which routes exist).
//  6. RequireIdempotencyKey: 400 for a mutation without a valid key.
//
// Unknown routes answer 404 not-found and a wrong method on a known route
// answers 404 not-found too (the catalogue in design §7.3 has no 405 row;
// open question raised in the W2-02 pull request).
func NewHandler(cfg Config) http.Handler {
	log, tel := cfg.Logger, cfg.Telemetry
	if tel == nil {
		tel = telemetry.Off()
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestInfo, middleware.Trace(tel), middleware.AccessLog(log), middleware.Recover(log))
	r.NotFound(notFound)
	r.MethodNotAllowed(notFound)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), ReadyTimeout)
		defer cancel()
		if err := cfg.Ready(ctx); err != nil {
			log.WarnContext(r.Context(), "not ready", slog.String("error", err.Error()))
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	r.Route("/v1", func(v1 chi.Router) {
		v1.Use(auth.Middleware(cfg.Auth, log), middleware.RequireIdempotencyKey(log))
		v1.NotFound(notFound)
		v1.MethodNotAllowed(notFound)
		if cfg.Routes != nil {
			cfg.Routes(v1)
		}
		// chi runs a router's middleware only once it has a route; a router
		// with none sends everything straight to NotFound. This catch-all
		// makes sure an unknown /v1 path is authenticated first (401, not
		// 404, without a key) even before any business route exists.
		v1.HandleFunc("/*", notFound)
	})
	return r
}

func notFound(w http.ResponseWriter, r *http.Request) {
	problem.Write(w, r, problem.NotFound, "", nil)
}

// writeJSON sends v as an application/json response. no-store keeps ledger
// data out of shared caches.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
