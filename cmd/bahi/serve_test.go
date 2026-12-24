package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pixmania2/bahi/internal/testdb"
)

// lockedBuffer lets the server goroutine and the test share stderr.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestServeStartsAndShutsDown runs the real `bahi serve` wiring against the
// test database: /healthz and /readyz answer 200, /v1 needs a key, and
// cancelling the context (what SIGTERM does) shuts down with exit 0.
func TestServeStartsAndShutsDown(t *testing.T) {
	env := map[string]string{
		envAppDatabaseURL: testdb.URL(t, testdb.App),
		envKeyPepper:      testPepper,
		envHTTPAddr:       "127.0.0.1:0",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr lockedBuffer
	addrCh := make(chan string, 1)
	done := make(chan int, 1)
	go func() {
		done <- serve(ctx, func(k string) string { return env[k] }, &stderr, func(a string) { addrCh <- a })
	}()

	var addr string
	select {
	case addr = <-addrCh:
	case code := <-done:
		t.Fatalf("serve exited %d before listening: %s", code, stderr.String())
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not start")
	}

	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200, "/v1/entries": 401} {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, resp.StatusCode, want)
		}
	}

	// The business routes are wired: a key made by `bahi admin` creates a
	// ledger from the chart template.
	adminEnvironment := adminEnv(t)
	code, out, errOut := admin(adminEnvironment, "create-key", "--tenant", mustCreateTenant(t, adminEnvironment).String(),
		"--scopes", "ledger:write", "--label", "serve test")
	if code != exitOK {
		t.Fatalf("create-key exit %d: %s", code, errOut)
	}
	_, key := parseKeyOutput(t, out)
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/ledgers",
		strings.NewReader(`{"name":"Books","template":"in-smb-trading"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Idempotency-Key", "serve-test-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("POST /v1/ledgers: status %d, want 201", resp.StatusCode)
	}

	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("exit code %d, want 0; log:\n%s", code, stderr.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not shut down")
	}
	for _, msg := range []string{`"msg":"listening"`, `"msg":"shutting down"`, `"msg":"stopped"`} {
		if !strings.Contains(stderr.String(), msg) {
			t.Errorf("log has no %s", msg)
		}
	}
}

// With the database down the server still starts and /readyz says 503.
func TestServeReadyzWithoutDatabase(t *testing.T) {
	env := map[string]string{
		envAppDatabaseURL: "postgres://bahi_app@127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
		envKeyPepper:      testPepper,
		envHTTPAddr:       "127.0.0.1:0",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr lockedBuffer
	addrCh := make(chan string, 1)
	done := make(chan int, 1)
	go func() {
		done <- serve(ctx, func(k string) string { return env[k] }, &stderr, func(a string) { addrCh <- a })
	}()
	addr := <-addrCh
	resp, err := http.Get("http://" + addr + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d, want 503", resp.StatusCode)
	}
	cancel()
	if code := <-done; code != exitOK {
		t.Errorf("exit %d", code)
	}
}

// With a collector configured, the server sends its telemetry at the latest
// when it stops. The other tests run without one.
func TestServeSendsTelemetry(t *testing.T) {
	var received atomic.Bool
	collector := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v1/metrics" && bytes.Contains(body, []byte("bahi_http_request_duration_seconds")) {
			received.Store(true)
		}
	}))
	defer collector.Close()
	env := map[string]string{
		envAppDatabaseURL: testdb.URL(t, testdb.App),
		envKeyPepper:      testPepper,
		envHTTPAddr:       "127.0.0.1:0",
		envOTLPEndpoint:   collector.URL,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr lockedBuffer
	addrCh := make(chan string, 1)
	done := make(chan int, 1)
	go func() {
		done <- serve(ctx, func(k string) string { return env[k] }, &stderr, func(a string) { addrCh <- a })
	}()
	resp, err := http.Get("http://" + <-addrCh + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cancel()
	if code := <-done; code != exitOK {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
	if !received.Load() {
		t.Error("the collector did not receive the request metric")
	}
}

func TestServeConfigErrors(t *testing.T) {
	cases := map[string]map[string]string{
		"no database URL":  {envKeyPepper: testPepper},
		"short pepper":     {envAppDatabaseURL: "postgres://u@localhost/db", envKeyPepper: "short"},
		"unknown strategy": {envAppDatabaseURL: "postgres://u@localhost/db", envKeyPepper: testPepper, envStrategy: "optimistic"},
		"bad collector":    {envAppDatabaseURL: "postgres://u@localhost/db", envKeyPepper: testPepper, envOTLPEndpoint: "localhost:4318"},
		"bad address":      {envAppDatabaseURL: "postgres://u@localhost/db", envKeyPepper: testPepper, envHTTPAddr: "not an address"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			var stderr lockedBuffer
			code := serve(context.Background(), func(k string) string { return env[k] }, &stderr, nil)
			if code != exitError {
				t.Errorf("exit %d, want 1; log %s", code, stderr.String())
			}
		})
	}
}

func TestServeUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"serve", "extra"}, noEnv, &stdout, &stderr); code != exitUsage {
		t.Errorf("exit %d, want %d", code, exitUsage)
	}
}
