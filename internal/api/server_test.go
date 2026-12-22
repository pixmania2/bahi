package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/api/reqinfo"
)

// fakeAuth accepts "Bearer good" as tenant t1 with every scope.
type fakeAuth struct{}

func (fakeAuth) Authenticate(_ context.Context, r *http.Request) (auth.Principal, error) {
	if r.Header.Get("Authorization") == "Bearer good" {
		return auth.Principal{TenantID: "t1", Subject: "apikey:test", Scopes: auth.KnownScopes}, nil
	}
	return auth.Principal{}, &auth.UnauthenticatedError{Reason: auth.ReasonMissing}
}

// syncBuffer is a bytes.Buffer safe for the server goroutine and the test
// to share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// lines returns the JSON log records written so far.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(b.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		out = append(out, m)
	}
	return out
}

type amountBody struct {
	AmountMinor decode.Amount `json:"amount_minor"`
}

// newTestServer returns a server with test routes on /v1 and the log
// buffer. readyErr is what the readiness check returns.
func newTestServer(t *testing.T, readyErr error) (*httptest.Server, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	log := slog.New(reqinfo.LogHandler(slog.NewJSONHandler(logs, nil)))
	h := NewHandler(Config{
		Logger: log,
		Auth:   fakeAuth{},
		Ready:  func(context.Context) error { return readyErr },
		Routes: func(v1 chi.Router) {
			v1.Get("/things/{id}", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{}`))
			})
			v1.Post("/things", func(w http.ResponseWriter, r *http.Request) {
				var b amountBody
				if !decode.Body(w, r, &b) {
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(b)
			})
			v1.Get("/panic", func(http.ResponseWriter, *http.Request) {
				panic("secret internal detail")
			})
		},
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, logs
}

func do(t *testing.T, srv *httptest.Server, method, path, body string, header map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// checkProblem asserts the response is a problem of type p with the five
// standard members, and returns the decoded body.
func checkProblem(t *testing.T, resp *http.Response, p problem.Problem) map[string]any {
	t.Helper()
	if resp.StatusCode != p.Status {
		t.Errorf("status = %d, want %d", resp.StatusCode, p.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != problem.ContentType {
		t.Errorf("Content-Type = %q, want %q", ct, problem.ContentType)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("problem body: %v", err)
	}
	for _, m := range []string{"type", "title", "status", "detail", "instance"} {
		if _, ok := body[m]; !ok {
			t.Errorf("member %q missing from %v", m, body)
		}
	}
	if body["type"] != p.Type() {
		t.Errorf("type = %v, want %s", body["type"], p.Type())
	}
	if inst, _ := body["instance"].(string); !strings.HasPrefix(inst, problem.InstancePrefix) || len(inst) != len(problem.InstancePrefix)+32 {
		t.Errorf("instance = %q, want urn:trace:<32 hex>", inst)
	}
	return body
}

var authed = map[string]string{"Authorization": "Bearer good"}

func withKey(key string) map[string]string {
	return map[string]string{"Authorization": "Bearer good", "Idempotency-Key": key}
}

func TestHealthz(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	resp := do(t, srv, http.MethodGet, "/healthz", "", nil)
	if resp.StatusCode != 200 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestReadyz(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	if resp := do(t, srv, http.MethodGet, "/readyz", "", nil); resp.StatusCode != 200 {
		t.Errorf("ready: status %d", resp.StatusCode)
	}
	down, logs := newTestServer(t, errors.New("connection refused"))
	if resp := do(t, down, http.MethodGet, "/readyz", "", nil); resp.StatusCode != 503 {
		t.Errorf("not ready: status %d", resp.StatusCode)
	}
	found := false
	for _, l := range logs.lines(t) {
		if l["msg"] == "not ready" && l["error"] == "connection refused" {
			found = true
		}
	}
	if !found {
		t.Error("no 'not ready' log line")
	}
}

// Acceptance: a handler that panics gives 500 with no stack trace or panic
// text in the body, and the log line has the trace id.
func TestPanicGives500(t *testing.T) {
	srv, logs := newTestServer(t, nil)
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	resp := do(t, srv, http.MethodGet, "/v1/panic", "", map[string]string{
		"Authorization": "Bearer good",
		"traceparent":   "00-" + trace + "-00f067aa0ba902b7-01",
	})
	body := checkProblem(t, resp, problem.Internal)
	if body["instance"] != "urn:trace:"+trace {
		t.Errorf("instance = %v, want the incoming trace id", body["instance"])
	}
	raw, _ := json.Marshal(body)
	for _, leak := range []string{"secret internal detail", "goroutine", ".go:"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("body leaks %q: %s", leak, raw)
		}
	}

	var panicLine, accessLine map[string]any
	for _, l := range logs.lines(t) {
		switch l["msg"] {
		case "panic":
			panicLine = l
		case "request":
			accessLine = l
		}
	}
	if panicLine == nil || panicLine["trace_id"] != trace || !strings.Contains(panicLine["stack"].(string), "goroutine") {
		t.Errorf("panic log line = %v", panicLine)
	}
	if accessLine == nil || accessLine["status"] != float64(500) || accessLine["trace_id"] != trace {
		t.Errorf("access log line = %v", accessLine)
	}
}

// Acceptance: a mutating route without the header → 400
// idempotency-key-missing. Also malformed keys, and that GET needs none.
func TestIdempotencyKeyRequired(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	for name, h := range map[string]map[string]string{
		"absent":    authed,
		"empty":     withKey(""),
		"space":     withKey("a b"),
		"non-ascii": withKey("ключ"),
		"too long":  withKey(strings.Repeat("k", 256)),
	} {
		t.Run(name, func(t *testing.T) {
			checkProblem(t, do(t, srv, http.MethodPost, "/v1/things", `{"amount_minor":"1"}`, h), problem.IdempotencyKeyMissing)
		})
	}
	if resp := do(t, srv, http.MethodPost, "/v1/things", `{"amount_minor":"1"}`, withKey(strings.Repeat("k", 255))); resp.StatusCode != 201 {
		t.Errorf("255-character key: status %d", resp.StatusCode)
	}
	if resp := do(t, srv, http.MethodGet, "/v1/things/1", "", authed); resp.StatusCode != 200 {
		t.Errorf("GET without key: status %d", resp.StatusCode)
	}
}

// Two Idempotency-Key headers are ambiguous and rejected.
func TestIdempotencyKeyTwice(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/things", strings.NewReader(`{"amount_minor":"1"}`))
	req.Header.Set("Authorization", "Bearer good")
	req.Header.Add("Idempotency-Key", "a")
	req.Header.Add("Idempotency-Key", "b")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	checkProblem(t, resp, problem.IdempotencyKeyMissing)
}

// Authentication runs before the key check and before routing.
func TestUnauthenticatedFirst(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	checkProblem(t, do(t, srv, http.MethodPost, "/v1/things", `{}`, nil), problem.Unauthenticated)
	checkProblem(t, do(t, srv, http.MethodGet, "/v1/no-such-route", "", nil), problem.Unauthenticated)
}

// Acceptance (through HTTP): decoding errors are validation-failed.
func TestValidationThroughServer(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	cases := map[string]string{
		`{"amount_minor":"1","extra":1}`: "/extra",
		`{"amount_minor":1.5}`:           "/amount_minor",
		`{"amount_minor":"1"}{}`:         "",
	}
	for body, ptr := range cases {
		resp := do(t, srv, http.MethodPost, "/v1/things", body, withKey("k1"))
		got := checkProblem(t, resp, problem.ValidationFailed)
		errs, _ := got["errors"].([]any)
		if len(errs) != 1 || errs[0].(map[string]any)["pointer"] != ptr {
			t.Errorf("%s: errors %v, want pointer %q", body, got["errors"], ptr)
		}
	}
	big := `{"amount_minor":"` + strings.Repeat("1", decode.MaxBodyBytes) + `"}`
	checkProblem(t, do(t, srv, http.MethodPost, "/v1/things", big, withKey("k2")), problem.ValidationFailed)

	resp := do(t, srv, http.MethodPost, "/v1/things", `{"amount_minor":"9223372036854775807"}`, withKey("k3"))
	if resp.StatusCode != 201 {
		t.Errorf("valid body: status %d", resp.StatusCode)
	}
}

func TestNotFoundAndWrongMethod(t *testing.T) {
	srv, _ := newTestServer(t, nil)
	checkProblem(t, do(t, srv, http.MethodGet, "/nope", "", nil), problem.NotFound)
	checkProblem(t, do(t, srv, http.MethodGet, "/v1/nope", "", authed), problem.NotFound)
	checkProblem(t, do(t, srv, http.MethodDelete, "/v1/things/1", "", withKey("k")), problem.NotFound)
	checkProblem(t, do(t, srv, http.MethodPost, "/healthz", "", nil), problem.NotFound)
}

// The access log has the fields the issue lists and nothing from the body,
// path or headers.
func TestAccessLog(t *testing.T) {
	srv, logs := newTestServer(t, nil)
	resp := do(t, srv, http.MethodPost, "/v1/things", `{"amount_minor":"424242"}`, withKey("idem-secret-key"))
	if resp.StatusCode != 201 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Request-Id") == "" {
		t.Error("no X-Request-Id header")
	}
	do(t, srv, http.MethodGet, "/v1/things/0193b2c4-aaaa-7bbb-8ccc-123456789abc", "", authed)

	var access []map[string]any
	for _, l := range logs.lines(t) {
		if l["msg"] == "request" {
			access = append(access, l)
		}
	}
	if len(access) != 2 {
		t.Fatalf("%d access lines, want 2", len(access))
	}
	post := access[0]
	want := map[string]any{"method": "POST", "route": "/v1/things", "status": float64(201), "tenant_id": "t1"}
	for k, v := range want {
		if post[k] != v {
			t.Errorf("%s = %v, want %v", k, post[k], v)
		}
	}
	for _, k := range []string{"request_id", "trace_id", "duration_ms"} {
		if _, ok := post[k]; !ok {
			t.Errorf("access line has no %s: %v", k, post)
		}
	}
	if post["request_id"] != resp.Header.Get("X-Request-Id") {
		t.Errorf("request_id %v != header %q", post["request_id"], resp.Header.Get("X-Request-Id"))
	}
	if access[1]["route"] != "/v1/things/{id}" {
		t.Errorf("route = %v, want the pattern", access[1]["route"])
	}
	all, _ := json.Marshal(logs.lines(t))
	for _, leak := range []string{"424242", "idem-secret-key", "Bearer", "0193b2c4"} {
		if strings.Contains(string(all), leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
}

func TestTraceparent(t *testing.T) {
	srv, logs := newTestServer(t, nil)
	// Invalid header (all-zero trace id) → a fresh trace id, not the zeros.
	resp := do(t, srv, http.MethodGet, "/nope", "", map[string]string{
		"traceparent": "00-00000000000000000000000000000000-00f067aa0ba902b7-01"})
	body := checkProblem(t, resp, problem.NotFound)
	if strings.Contains(body["instance"].(string), "0000000000000000") {
		t.Errorf("instance = %v, want a fresh trace id", body["instance"])
	}
	lines := logs.lines(t)
	if last := lines[len(lines)-1]; last["route"] != "unmatched" {
		t.Errorf("route of an unmatched request = %v", last["route"])
	}
}

// Without any business routes, /v1 still authenticates first.
func TestNoRoutesStillAuthenticates(t *testing.T) {
	h := NewHandler(Config{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:   fakeAuth{},
		Ready:  func(context.Context) error { return nil },
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	checkProblem(t, do(t, srv, http.MethodGet, "/v1/anything", "", nil), problem.Unauthenticated)
	checkProblem(t, do(t, srv, http.MethodPost, "/v1/anything", "", authed), problem.IdempotencyKeyMissing)
	checkProblem(t, do(t, srv, http.MethodGet, "/v1/anything", "", authed), problem.NotFound)
}
