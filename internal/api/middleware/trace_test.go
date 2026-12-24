package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"

	"github.com/pixmania2/bahi/internal/api/reqinfo"
	"github.com/pixmania2/bahi/internal/telemetry"
	"github.com/pixmania2/bahi/internal/telemetry/telemetrytest"
)

const requests = "bahi_http_request_duration_seconds"

func labels(route, method string, status int) []attribute.KeyValue {
	return []attribute.KeyValue{attribute.String("route", route), attribute.String("method", method), attribute.Int("status", status)}
}

// traced serves one request with a handler at /things/{id} and returns the
// trace id that the handler saw.
func traced(tel *telemetry.Telemetry, method, path, traceparent string, handler http.HandlerFunc) string {
	var traceID string
	r := chi.NewRouter()
	r.Use(RequestInfo, Trace(tel))
	r.Get("/things/{id}", func(w http.ResponseWriter, r *http.Request) {
		traceID = reqinfo.From(r.Context()).TraceID
		handler(w, r)
	})
	req := httptest.NewRequest(method, path, nil)
	if traceparent != "" {
		req.Header.Set("traceparent", traceparent)
	}
	defer func() { _ = recover() }() // net/http would recover http.ErrAbortHandler
	r.ServeHTTP(httptest.NewRecorder(), req)
	return traceID
}

func answer(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
}

func TestTraceContinuesTheCallersTrace(t *testing.T) {
	const trace, parent = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	rec := telemetrytest.New(t)
	if got := traced(rec.Telemetry, "GET", "/things/1", "00-"+trace+"-"+parent+"-01", answer(200)); got != trace {
		t.Errorf("trace id in the request = %s, want the caller's", got)
	}
	spans := rec.Spans("GET /things/{id}")
	if len(spans) != 1 || spans[0].SpanContext().TraceID().String() != trace || spans[0].Parent().SpanID().String() != parent {
		t.Errorf("spans = %+v, want one below the caller's span", spans)
	}
	// Flags 00: the caller does not record this trace, so Bahi does not either.
	if got := traced(rec.Telemetry, "GET", "/things/1", "00-"+trace+"-"+parent+"-00", answer(200)); got != trace {
		t.Errorf("trace id of an unsampled request = %s, want the caller's", got)
	}
	if n := len(rec.Spans("")); n != 1 {
		t.Errorf("%d spans, want no second one", n)
	}
	if n := rec.Count(requests, labels("/things/{id}", "GET", 200)...); n != 2 {
		t.Errorf("%d requests measured, want 2: sampling is only for spans", n)
	}
}

// Without a traceparent the logs must show the trace id of the span.
func TestTraceIDIsTheSpans(t *testing.T) {
	rec := telemetrytest.New(t)
	got := traced(rec.Telemetry, "GET", "/things/1", "", answer(200))
	if spans := rec.Spans(""); len(spans) != 1 || spans[0].SpanContext().TraceID().String() != got {
		t.Errorf("trace id in the request = %s, spans %+v", got, spans)
	}
	if got := traced(telemetry.Off(), "GET", "/things/1", "", answer(200)); len(got) != 32 {
		t.Errorf("trace id without telemetry = %q, want a random one", got)
	}
}

// Nothing that a client chooses freely becomes a label.
func TestRequestLabelsAreBounded(t *testing.T) {
	rec := telemetrytest.New(t)
	traced(rec.Telemetry, "BREW", "/things/1", "", answer(200))
	traced(rec.Telemetry, "GET", "/secret/path", "", answer(200))
	if n := rec.Count(requests, labels("unmatched", "OTHER", 405)...); n != 1 {
		t.Errorf("unknown method: %+v", rec.Points())
	}
	if n := rec.Count(requests, labels("unmatched", "GET", 404)...); n != 1 {
		t.Errorf("unknown path: %+v", rec.Points())
	}
}

// An aborted response counts as a failure, although 200 was already sent.
func TestAbortedRequestCountsAsFailure(t *testing.T) {
	rec := telemetrytest.New(t)
	traced(rec.Telemetry, "GET", "/things/1", "", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
		panic(http.ErrAbortHandler)
	})
	if n := rec.Count(requests, labels("/things/{id}", "GET", 500)...); n != 1 {
		t.Errorf("points = %+v, want one with status 500", rec.Points())
	}
}
