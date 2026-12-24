package middleware

import (
	"net/http"
	"time"

	"github.com/pixmania2/bahi/internal/api/reqinfo"
	"github.com/pixmania2/bahi/internal/telemetry"
)

// Trace records one span and one duration per request. It runs after
// RequestInfo: it continues the caller's trace if there was a traceparent
// header, and otherwise replaces the request's trace id with that of the new
// span, so that the logs and the problem responses name the same trace.
func Trace(tel *telemetry.Telemetry) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			info := reqinfo.From(r.Context())
			ctx, span := tel.StartRequest(r.Context(), r.Method, info.Parent())
			if id := span.SpanContext().TraceID(); id.IsValid() { // not valid without telemetry
				info.TraceID = id.String()
			}
			r = r.WithContext(ctx)
			rec := &statusRecorder{ResponseWriter: w}

			// If the handler panics to abort the connection, the client gets
			// no complete answer, whatever status was sent. That is a failure.
			status := http.StatusInternalServerError
			defer func() { tel.EndRequest(ctx, span, r.Method, route(r), status, time.Since(start)) }()
			next.ServeHTTP(rec, r)
			status = rec.status()
		})
	}
}
