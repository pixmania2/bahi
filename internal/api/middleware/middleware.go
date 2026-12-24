// Package middleware holds the HTTP middleware every Bahi request passes
// through: request info (ids), the trace span, the access log, panic recovery and the
// Idempotency-Key check.
//
// A middleware is a func(http.Handler) http.Handler: it receives the next
// handler and returns a handler that does its own work before and/or after
// calling next.
package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/api/reqinfo"
)

// HeaderRequestID is the response header that carries the request id.
const HeaderRequestID = "X-Request-Id"

// RequestInfo starts every request: it reads the W3C traceparent header
// (a valid one gives the trace id, otherwise a fresh trace id is made),
// makes a fresh request id, stores both in the context and sends the
// request id back in X-Request-Id.
//
// A client-sent X-Request-Id is ignored so that log lines can never carry
// an id chosen by the caller.
func RequestInfo(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := &reqinfo.Info{RequestID: uuid.NewString()}
		if h := r.Header.Values("traceparent"); len(h) == 1 {
			if id, ok := reqinfo.ParseTraceparent(h[0]); ok {
				info.TraceID, info.Traceparent = id, h[0]
			}
		}
		if info.TraceID == "" {
			info.TraceID = reqinfo.NewTraceID()
		}
		w.Header().Set(HeaderRequestID, info.RequestID)
		next.ServeHTTP(w, r.WithContext(reqinfo.With(r.Context(), info)))
	})
}

// AccessLog writes one log line per request after it finishes: method,
// route pattern, status, duration, and (through reqinfo.LogHandler) the
// request id, trace id and tenant id. It logs the route pattern, such as
// /v1/entries/{entry_id}, not the path, and nothing from the body, query or
// headers.
//
// It must run inside a chi router so the route pattern is known.
func AccessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)

			level := slog.LevelInfo
			if rec.status() >= 500 {
				level = slog.LevelError
			}
			log.LogAttrs(r.Context(), level, "request",
				slog.String("method", r.Method),
				slog.String("route", route(r)),
				slog.Int("status", rec.status()),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			)
		})
	}
}

// route returns the pattern of the route that served r, once it has run.
func route(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
		return rc.RoutePattern()
	}
	return "unmatched" // never the raw path: it may hold ids
}

// Recover turns a panic in a handler into 500 internal. The panic value
// and stack go to the log (with the trace id); the response body carries
// only the standard problem members, so no internals leak.
//
// http.ErrAbortHandler is re-raised: it is how a handler asks net/http to
// abort the response on purpose.
func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &statusRecorder{ResponseWriter: w}
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler {
					panic(v)
				}
				log.ErrorContext(r.Context(), "panic",
					slog.String("panic", fmt.Sprint(v)),
					slog.String("stack", string(debug.Stack())))
				if rec.code == 0 {
					problem.Write(rec, r, problem.Internal, "", nil)
					return
				}
				// The status line was already sent; a problem body now would
				// corrupt the response. Abort the connection instead so the
				// client sees a failure, not a truncated success.
				panic(http.ErrAbortHandler)
			}()
			next.ServeHTTP(rec, r)
		})
	}
}

// statusRecorder remembers the status code a handler sent.
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK // net/http sends 200 on the first Write
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer (for Flush,
// deadlines and so on).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusRecorder) status() int {
	if s.code == 0 {
		return http.StatusOK
	}
	return s.code
}
