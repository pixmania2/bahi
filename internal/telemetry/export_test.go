package telemetry

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

var discard = slog.New(slog.DiscardHandler)

func record(tel *Telemetry) {
	ctx, span := tel.StartRequest(context.Background(), "GET", trace.SpanContext{})
	tel.EndRequest(ctx, span, "GET", "/healthz", 200, time.Millisecond)
}

// Without an endpoint nothing is recorded, and everything can be called.
func TestStartWithoutEndpoint(t *testing.T) {
	tel, shutdown, err := Start(context.Background(), "", "test", discard)
	if err != nil {
		t.Fatal(err)
	}
	record(tel)
	if _, span := tel.StartRequest(context.Background(), "GET", trace.SpanContext{}); span.IsRecording() {
		t.Error("a span is recorded although telemetry is off")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestStartRejectsBadEndpoint(t *testing.T) {
	for _, endpoint := range []string{"localhost:4318", "ftp://localhost", "http://", "http://user:secret@bad host"} {
		_, _, err := Start(context.Background(), endpoint, "test", discard)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: err = %v, want an error without the value", endpoint, err)
		}
	}
}

// Shutdown sends what was recorded to the collector's two OTLP paths.
func TestStartSendsToCollector(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{} // body by path
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Path] += string(body)
	}))
	defer srv.Close()

	tel, shutdown, err := Start(context.Background(), srv.URL, "test", discard)
	if err != nil {
		t.Fatal(err)
	}
	record(tel)
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	// Protobuf keeps text as it is, so a search finds it.
	for path, want := range map[string]string{"/v1/traces": "GET /healthz", "/v1/metrics": "bahi_http_request_duration_seconds"} {
		if !strings.Contains(got[path], want) {
			t.Errorf("%s received %q, want it to contain %q", path, got[path], want)
		}
	}
}

// A collector that is down delays shutdown at most until the deadline.
func TestShutdownWithoutCollector(t *testing.T) {
	tel, shutdown, err := Start(context.Background(), "http://127.0.0.1:1", "test", discard)
	if err != nil {
		t.Fatal(err)
	}
	record(tel)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := shutdown(ctx); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("shutdown returned %v after %v, want an error soon after 200ms", err, time.Since(start))
	}
}
