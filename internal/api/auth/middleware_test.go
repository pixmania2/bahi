package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W2-01 acceptance tests. The ones that need keys run against the real
// database (Testcontainers) through store.Store, as bahi_app.

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

var testPepper = []byte("test-pepper-0123456789abcdefghijklmnop")

// issueKey stores a new key for tenant with the given scopes, as the admin
// command would (as bahi_owner), and returns the plaintext key.
func issueKey(t *testing.T, tenant uuid.UUID, scopes ...string) (key string, id uuid.UUID) {
	t.Helper()
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	id = uuid.Must(uuid.NewV7())
	_, err = testdb.Pool(t, testdb.Owner).Exec(context.Background(),
		`insert into api_keys (id, tenant_id, key_hash, scopes, label) values ($1, $2, $3, $4, 'test')`,
		id, tenant, HashKey(testPepper, key), scopes)
	if err != nil {
		t.Fatal(err)
	}
	return key, id
}

// server is a handler behind Middleware and RequireScope(scope) that
// answers 200 with the principal as JSON. Log output goes to logs.
func server(t *testing.T, scope string, logs *bytes.Buffer) http.Handler {
	t.Helper()
	s, err := store.New(testdb.Pool(t, testdb.App), store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewKeyAuthenticator(s, testPepper)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := FromContext(r.Context())
		if !ok {
			t.Error("handler ran without a principal")
		}
		_ = json.NewEncoder(w).Encode(p)
	})
	return Middleware(a, log)(RequireScope(scope, log)(final))
}

func do(h http.Handler, authorization string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/v1/ledgers", nil)
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// wantProblem checks the status, content type and problem type.
func wantProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, slug string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var body struct{ Type string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if want := "urn:bahi:problem:" + slug; body.Type != want {
		t.Errorf("type = %q, want %q", body.Type, want)
	}
}

func TestUnauthenticated(t *testing.T) {
	tenant := testdb.NewTenant(t)
	revoked, revokedID := issueKey(t, tenant, ScopeLedgerRead)
	if _, err := testdb.Pool(t, testdb.Owner).Exec(context.Background(),
		`update api_keys set revoked_at = now() where id = $1`, revokedID); err != nil {
		t.Fatal(err)
	}
	unknown, err := GenerateKey() // well-formed, never stored
	if err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	h := server(t, ScopeLedgerRead, &logs)
	cases := map[string]struct{ header, reason string }{
		"no header":        {"", ReasonMissing},
		"malformed header": {"Token abc", ReasonMalformed},
		"malformed key":    {"Bearer bahi_short", ReasonMalformed},
		"unknown key":      {"Bearer " + unknown, ReasonUnknown},
		"revoked key":      {"Bearer " + revoked, ReasonRevoked},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			rec := do(h, c.header)
			wantProblem(t, rec, http.StatusUnauthorized, "unauthenticated")
			if got := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
				t.Errorf("WWW-Authenticate = %q", got)
			}
			if !strings.Contains(logs.String(), `"reason":"`+c.reason+`"`) {
				t.Errorf("log does not record reason %q: %s", c.reason, logs.String())
			}
		})
	}
}

// Every 401 body is identical, so a caller cannot tell an unknown key from
// a revoked one.
func TestUnauthenticatedBodiesAreIdentical(t *testing.T) {
	tenant := testdb.NewTenant(t)
	revoked, revokedID := issueKey(t, tenant, ScopeLedgerRead)
	if _, err := testdb.Pool(t, testdb.Owner).Exec(context.Background(),
		`update api_keys set revoked_at = now() where id = $1`, revokedID); err != nil {
		t.Fatal(err)
	}
	unknown, _ := GenerateKey()
	h := server(t, ScopeLedgerRead, &bytes.Buffer{})
	first := do(h, "").Body.String()
	for _, header := range []string{"Bearer x", "Bearer " + unknown, "Bearer " + revoked} {
		if got := do(h, header).Body.String(); got != first {
			t.Errorf("%q: body %s differs from %s", header, got, first)
		}
	}
}

func TestForbiddenWithoutScope(t *testing.T) {
	tenant := testdb.NewTenant(t)
	key, _ := issueKey(t, tenant, ScopeLedgerRead)
	rec := do(server(t, ScopeLedgerWrite, &bytes.Buffer{}), "Bearer "+key)
	wantProblem(t, rec, http.StatusForbidden, "forbidden")
}

func TestValidKeyGivesTenant(t *testing.T) {
	tenantA, tenantB := testdb.NewTenant(t), testdb.NewTenant(t)
	keyA, idA := issueKey(t, tenantA, ScopeLedgerRead, ScopeLedgerWrite)
	keyB, idB := issueKey(t, tenantB, ScopeLedgerRead)
	h := server(t, ScopeLedgerRead, &bytes.Buffer{})

	for _, c := range []struct {
		key    string
		tenant uuid.UUID
		id     uuid.UUID
		scopes int
	}{{keyA, tenantA, idA, 2}, {keyB, tenantB, idB, 1}} {
		rec := do(h, "Bearer "+c.key)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d; body %s", rec.Code, rec.Body)
		}
		var p Principal
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.TenantID != c.tenant.String() {
			t.Errorf("tenant = %s, want %s", p.TenantID, c.tenant)
		}
		if p.Subject != "apikey:"+c.id.String() {
			t.Errorf("subject = %s", p.Subject)
		}
		if len(p.Scopes) != c.scopes {
			t.Errorf("scopes = %v", p.Scopes)
		}
	}
}

// The plaintext key never reaches the logs, on any path.
func TestKeyNotLogged(t *testing.T) {
	tenant := testdb.NewTenant(t)
	readKey, _ := issueKey(t, tenant, ScopeLedgerRead)
	revoked, revokedID := issueKey(t, tenant, ScopeLedgerRead)
	if _, err := testdb.Pool(t, testdb.Owner).Exec(context.Background(),
		`update api_keys set revoked_at = now() where id = $1`, revokedID); err != nil {
		t.Fatal(err)
	}
	unknown, _ := GenerateKey()

	var logs bytes.Buffer
	for _, scope := range []string{ScopeLedgerRead, ScopeLedgerWrite} { // 200 and 403
		h := server(t, scope, &logs)
		for _, k := range []string{readKey, revoked, unknown, "bahi_not-a-real-key"} {
			do(h, "Bearer "+k)
		}
	}
	if logs.Len() == 0 {
		t.Fatal("nothing was logged; the test would prove nothing")
	}
	for _, k := range []string{readKey, revoked, unknown, "bahi_not-a-real-key"} {
		if strings.Contains(logs.String(), k) {
			t.Errorf("log contains key %q:\n%s", k, logs.String())
		}
		if strings.Contains(logs.String(), strings.TrimPrefix(k, KeyPrefix)) {
			t.Errorf("log contains the body of key %q", k)
		}
	}
}

// A lookup that fails (here: the request was cancelled before the query)
// is a 500, not a 401: "could not decide" is not "not valid".
func TestLookupErrorIs500(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // every query fails at once
	s, err := store.New(testdb.Pool(t, testdb.App), store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewKeyAuthenticator(s, testPepper)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := GenerateKey()
	var logs bytes.Buffer
	h := Middleware(a, slog.New(slog.NewJSONHandler(&logs, nil)))(http.NotFoundHandler())
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	wantProblem(t, rec, http.StatusInternalServerError, "internal")
	if strings.Contains(logs.String(), key) {
		t.Errorf("log contains the key")
	}
}

// No free database connection is a 503 with Retry-After: the key was never
// looked at, so the client should ask again.
func TestLookupPoolTimeoutIs503(t *testing.T) {
	cfg := testdb.PoolConfig(t, testdb.App)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	held, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release() // before pool.Close, which waits for it
	s, err := store.New(pool, store.Config{AcquireTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewKeyAuthenticator(s, testPepper)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := GenerateKey()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	Middleware(a, slog.New(slog.DiscardHandler))(http.NotFoundHandler()).ServeHTTP(rec, r)
	wantProblem(t, rec, http.StatusServiceUnavailable, "retry-exhausted")
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}
}

func TestRequireScopeWithoutPrincipal(t *testing.T) {
	h := RequireScope(ScopeLedgerRead, slog.New(slog.DiscardHandler))(http.NotFoundHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	wantProblem(t, rec, http.StatusUnauthorized, "unauthenticated")
}

func TestNewKeyAuthenticatorRejectsShortPepper(t *testing.T) {
	if _, err := NewKeyAuthenticator(nil, []byte("short")); err == nil {
		t.Error("short pepper accepted")
	}
}

func TestUnauthenticatedErrorWraps(t *testing.T) {
	var err error = &UnauthenticatedError{Reason: ReasonRevoked}
	if !errors.Is(err, ErrUnauthenticated) {
		t.Error("errors.Is(ErrUnauthenticated) is false")
	}
}
