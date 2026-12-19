package middleware

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestValidIdempotencyKey(t *testing.T) {
	valid := []string{"a", "!", "~", strings.Repeat("x", 255), "0193b2c4-aaaa-7bbb-8ccc-123456789abc"}
	invalid := []string{"", " ", "a b", "a\tb", "\x7f", "é", strings.Repeat("x", 256), "a\nb"}
	for _, k := range valid {
		if !ValidIdempotencyKey(k) {
			t.Errorf("rejected %q", k)
		}
	}
	for _, k := range invalid {
		if ValidIdempotencyKey(k) {
			t.Errorf("accepted %q", k)
		}
	}
}

// A panic after the handler already sent its status cannot become a
// problem response; Recover aborts the connection instead.
func TestRecoverAfterHeadersAborts(t *testing.T) {
	h := Recover(discard)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic("late")
	}))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler", v)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestRecoverPassesAbortHandlerThrough(t *testing.T) {
	h := Recover(discard)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler", v)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestRequestInfoIgnoresClientRequestID(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(HeaderRequestID, "chosen-by-client")
	RequestInfo(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, req)
	if got := rec.Header().Get(HeaderRequestID); got == "" || got == "chosen-by-client" {
		t.Errorf("X-Request-Id = %q", got)
	}
}
