// Package fault holds the two tests of design §8.3 (issue W5-02): the database
// connection dies just before COMMIT, and the response is lost just after it.
// Each runs for posting, committing and reversing an entry, over real HTTP and
// a real PostgreSQL. In both cases the client does what the contract tells it
// to: it sends the same request again with the same Idempotency-Key.
package fault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api"
	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
	"github.com/pixmania2/bahi/internal/verify"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// operations are the requests under test. Each prepares what it needs without
// a fault and returns the path and body of the request that will meet one.
var operations = []struct {
	name    string
	prepare func(s *service) (path string, body map[string]any)
}{
	{"post", func(s *service) (string, map[string]any) {
		return "/v1/entries", s.entry("post")
	}},
	{"commit", func(s *service) (string, map[string]any) {
		pending := s.mustCreate("/v1/entries", "prepare", s.entry("pending"))
		return "/v1/entries/" + pending + "/commit", map[string]any{"effective_date": "2026-04-02"}
	}},
	{"reverse", func(s *service) (string, map[string]any) {
		posted := s.mustCreate("/v1/entries", "prepare", s.entry("post"))
		return "/v1/entries/" + posted + "/reverse", map[string]any{"effective_date": "2026-04-02"}
	}},
}

// Test A. The transaction's PostgreSQL process is terminated when everything
// is written and only COMMIT is missing. Nothing may remain, and the retry
// must do the work, once.
func TestDeathBeforeCommit(t *testing.T) {
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) {
			s := newService(t)
			path, body := op.prepare(s)
			before := s.stored()

			killed := false
			s.hooks.beforeCommit = func(ctx context.Context, pid uint32) {
				// With a timeout (milliseconds), pg_terminate_backend returns
				// true only once the process is gone, so COMMIT cannot win a
				// race against the signal.
				err := testdb.Pool(t, testdb.Superuser).QueryRow(ctx,
					`select pg_terminate_backend($1::int, 10000)`, pid).Scan(&killed)
				if err != nil {
					t.Errorf("terminate backend %d: %v", pid, err)
				}
			}
			first, err := s.send(path, "key", body)
			s.hooks.beforeCommit = nil
			if err != nil {
				t.Fatalf("first attempt: %v, want an HTTP answer", err)
			}
			if !killed {
				t.Fatal("the hook did not terminate the backend, so this test proves nothing")
			}
			if first.status < 500 {
				t.Fatalf("first attempt answered %d %s, want 5xx", first.status, first.raw)
			}
			if after := s.stored(); after != before {
				t.Fatalf("the failed attempt left something behind\nbefore %+v\n after %+v", before, after)
			}
			s.verify()

			retry := s.mustSend(path, "key", body)
			if retry.status != http.StatusCreated || retry.replayed {
				t.Fatalf("retry answered %d (replayed %t) %s, want a new 201", retry.status, retry.replayed, retry.raw)
			}
			s.wantOneMore(before, retry)
		})
	}
}

// Test B. The client's connection is closed when COMMIT has succeeded and the
// response is not sent yet. The entry must exist, and the retry must return
// it without doing the work again.
func TestLostResponseAfterCommit(t *testing.T) {
	for _, op := range operations {
		t.Run(op.name, func(t *testing.T) {
			s := newService(t)
			path, body := op.prepare(s)
			before := s.stored()

			// The client sees the broken connection while the hook is still
			// running, so the hook reports through a channel. It is never
			// cleared: a replay does not reach it.
			cut := make(chan error, 2)
			s.hooks.afterCommit = func(ctx context.Context) {
				conn, ok := ctx.Value(connKey{}).(net.Conn)
				if !ok {
					cut <- errors.New("no client connection in the request's context")
					return
				}
				cut <- conn.Close()
			}
			first, err := s.send(path, "key", body)
			if err == nil {
				t.Fatalf("the client got %d %s, want a broken connection", first.status, first.raw)
			}
			select {
			case hookErr := <-cut:
				if hookErr != nil {
					t.Fatalf("the hook did not close the connection: %v", hookErr)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the hook never ran, so this test proves nothing (client error: %v)", err)
			}
			committed := s.stored()
			if committed.Entries != before.Entries+1 {
				t.Fatalf("%d entries after the lost response, want %d", committed.Entries, before.Entries+1)
			}

			retry := s.mustSend(path, "key", body)
			if retry.status != http.StatusCreated || !retry.replayed {
				t.Fatalf("retry answered %d (replayed %t) %s, want a replayed 201", retry.status, retry.replayed, retry.raw)
			}
			if after := s.stored(); after != committed {
				t.Fatalf("the replay changed something\nbefore %+v\n after %+v", committed, after)
			}
			s.wantOneMore(before, retry)
		})
	}
}

// hooks implements store.Hooks. The fields change only while no request is
// running, so they need no lock.
type hooks struct {
	beforeCommit func(ctx context.Context, backendPID uint32)
	afterCommit  func(ctx context.Context)
}

func (h *hooks) BeforeCommit(ctx context.Context, pid uint32) {
	if h.beforeCommit != nil {
		h.beforeCommit(ctx, pid)
	}
}

func (h *hooks) AfterCommit(ctx context.Context) {
	if h.afterCommit != nil {
		h.afterCommit(ctx)
	}
}

// connKey is the context key of the client's network connection.
type connKey struct{}

// tenantAuth trusts the tenant id in "Bearer <tenant id>". Authentication has
// its own tests.
type tenantAuth struct{}

func (tenantAuth) Authenticate(_ context.Context, r *http.Request) (auth.Principal, error) {
	return auth.Principal{
		TenantID: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "),
		Subject:  "apikey:fault",
		Scopes:   []string{"ledger:read", "ledger:write"},
	}, nil
}

// service is the real handler and store behind an HTTP server, with a fresh
// tenant, a ledger and two accounts.
type service struct {
	t      *testing.T
	hooks  *hooks
	srv    *httptest.Server
	client *http.Client
	tenant uuid.UUID
	ledger string
}

func newService(t *testing.T) *service {
	t.Helper()
	h := &hooks{}
	st, err := store.New(testdb.Pool(t, testdb.App), store.Config{Strategy: store.Strategy(os.Getenv("BAHI_CONCURRENCY_STRATEGY")), Hooks: h})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	srv := httptest.NewUnstartedServer(api.NewHandler(api.Config{
		Logger: log, Auth: tenantAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: api.Routes(st, log),
	}))
	// The server puts each client connection in the context of its requests,
	// where the hook of test B finds it.
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		return context.WithValue(ctx, connKey{}, c)
	}
	srv.Start()
	t.Cleanup(srv.Close)
	s := &service{
		t: t, hooks: h, srv: srv, tenant: testdb.NewTenant(t),
		// Go's client may silently send a request with an Idempotency-Key
		// again when a reused connection breaks. The test must be the one to
		// retry, so every request gets its own connection.
		client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}},
	}
	s.mustCreate("/v1/assets", "asset", map[string]any{"code": "INR", "kind": "currency", "scale": 2})
	l := s.mustSend("/v1/ledgers", "ledger", map[string]any{"name": "fault"})
	ledger, _ := l.body["ledger"].(map[string]any)
	s.ledger, _ = ledger["id"].(string)
	s.mustCreate("/v1/accounts", "accounts", map[string]any{"ledger_id": s.ledger, "accounts": []map[string]any{
		{"code": "cash", "name": "Cash", "type": "asset", "asset": "INR", "flags": []string{}},
		{"code": "wallet", "name": "Wallet", "type": "liability", "asset": "INR", "flags": []string{}},
	}})
	return s
}

// entry is the body of a two-line entry of 1.00 INR in the given mode.
func (s *service) entry(mode string) map[string]any {
	return map[string]any{
		"ledger_id": s.ledger, "mode": mode, "effective_date": "2026-04-01",
		"lines": []map[string]any{
			{"account_code": "cash", "direction": "debit", "amount_minor": "100"},
			{"account_code": "wallet", "direction": "credit", "amount_minor": "100"},
		},
	}
}

// answer is an HTTP response as the client sees it.
type answer struct {
	status   int
	replayed bool
	raw      []byte
	body     map[string]any
}

// send sends one POST. The error is a transport error: no complete answer.
func (s *service) send(path, key string, body any) (answer, error) {
	s.t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, s.srv.URL+path, bytes.NewReader(payload))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.tenant.String())
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return answer{}, err
	}
	a := answer{status: res.StatusCode, replayed: res.Header.Get("Idempotent-Replayed") == "true", raw: raw}
	if err := json.Unmarshal(raw, &a.body); err != nil {
		s.t.Fatalf("POST %s answered %d with a body that is not JSON: %q", path, a.status, raw)
	}
	return a, nil
}

// mustSend is send for a request that must get an answer.
func (s *service) mustSend(path, key string, body any) answer {
	s.t.Helper()
	a, err := s.send(path, key, body)
	if err != nil {
		s.t.Fatalf("POST %s: %v", path, err)
	}
	return a
}

// mustCreate sends a request that must answer 201 and returns the "id" of the
// created object, if it has one.
func (s *service) mustCreate(path, key string, body any) string {
	s.t.Helper()
	a := s.mustSend(path, key, body)
	if a.status != http.StatusCreated {
		s.t.Fatalf("POST %s answered %d %s, want 201", path, a.status, a.raw)
	}
	id, _ := a.body["id"].(string)
	return id
}

// state is everything a mutation writes for the tenant, as counts and sums. A
// struct of plain values can be compared with ==.
type state struct {
	Entries, Lines, Events int64
	Outcomes               int64 // keys with a stored response
	Posted, Pending        int64 // sum of all account totals
	Versions               int64 // sum of the balance row versions
}

func (s *service) stored() state {
	s.t.Helper()
	var st state
	// The superuser sees every row, whatever row-level security says.
	err := testdb.Pool(s.t, testdb.Superuser).QueryRow(context.Background(), `
		select (select count(*) from entries          where tenant_id = $1),
		       (select count(*) from entry_lines      where tenant_id = $1),
		       (select count(*) from outbox           where tenant_id = $1),
		       (select count(*) from idempotency_keys where tenant_id = $1 and status = 'completed'),
		       coalesce(sum(debits_posted + credits_posted), 0)::bigint,
		       coalesce(sum(debits_pending + credits_pending), 0)::bigint,
		       coalesce(sum(version), 0)::bigint
		from account_balances where tenant_id = $1`, s.tenant).
		Scan(&st.Entries, &st.Lines, &st.Events, &st.Outcomes, &st.Posted, &st.Pending, &st.Versions)
	if err != nil {
		s.t.Fatal(err)
	}
	return st
}

// wantOneMore checks the end of a test: since before, exactly one entry, its
// event and its stored response were added, the entry is the one the retry
// returned, and verify finds nothing wrong.
func (s *service) wantOneMore(before state, retry answer) {
	s.t.Helper()
	after := s.stored()
	if after.Entries != before.Entries+1 || after.Events != before.Events+1 || after.Outcomes != before.Outcomes+1 {
		s.t.Errorf("want one more entry, event and stored response\nbefore %+v\n after %+v", before, after)
	}
	var entry string
	err := testdb.Pool(s.t, testdb.Superuser).QueryRow(context.Background(),
		`select entry_id::text from idempotency_keys where tenant_id = $1 and key = 'key'`, s.tenant).Scan(&entry)
	if err != nil {
		s.t.Fatal(err)
	}
	if retry.body["id"] != entry {
		s.t.Errorf("the retry returned entry %v, the key belongs to entry %s", retry.body["id"], entry)
	}
	s.verify()
}

// verify runs `bahi verify` in-process on the tenant.
func (s *service) verify() {
	s.t.Helper()
	r, err := verify.Run(context.Background(), testdb.Pool(s.t, testdb.Verify), s.tenant)
	if err != nil {
		s.t.Fatal(err)
	}
	if r.Clean {
		return
	}
	for _, c := range r.Checks {
		for _, v := range c.Rows {
			s.t.Errorf("verify: invariant %d (%s): %s: %s", c.Invariant, c.Name, v.Subject, v.Detail)
		}
	}
}
