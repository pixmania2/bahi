package api

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// With no free database connection every operation answers 503 and says when
// to retry (design §10).
func TestNoFreeConnectionIs503(t *testing.T) {
	b := newBooks(t)
	b.scopes += ",ledger:close"
	e := b.mustPost("first", b.transfer("1000", "4000", 100))

	cfg := testdb.PoolConfig(t, testdb.App)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st, err := store.New(pool, store.Config{AcquireTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	b.srv = httptest.NewServer(NewHandler(Config{
		Logger: log, Auth: chartAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: Routes(st, log),
	}))
	t.Cleanup(b.srv.Close) // runs before pool.Close
	held, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	ledger, account, entry := "/v1/ledgers/"+b.ledger.String(), "/v1/accounts/"+b.accounts["1000"], "/v1/entries/"+e.ID
	for _, r := range [][3]string{
		{http.MethodPost, "/v1/assets", `{"code":"USD","scale":2,"kind":"currency"}`},
		{http.MethodPost, "/v1/ledgers", `{"name":"More books"}`},
		{http.MethodGet, ledger, ""},
		{http.MethodPost, ledger + "/close", `{"closed_through":"2026-04-30"}`},
		{http.MethodPost, "/v1/accounts", accountsBody(b.ledger, acct("5000"))},
		{http.MethodGet, account, ""},
		{http.MethodGet, account + "/balance", ""},
		{http.MethodGet, account + "/balance?as_of=2026-04-30", ""},
		{http.MethodGet, account + "/statement?from=2026-04-01&to=2026-04-30", ""},
		{http.MethodPost, "/v1/entries", b.transfer("1000", "4000", 100)},
		{http.MethodGet, entry, ""},
		{http.MethodPost, entry + "/commit", `{"effective_date":"2026-04-02"}`},
		{http.MethodPost, entry + "/void", `{}`},
		{http.MethodPost, entry + "/reverse", `{"effective_date":"2026-04-02"}`},
	} {
		t.Run(r[0]+" "+r[1], func(t *testing.T) {
			resp := do(t, b.srv, r[0], r[1], r[2], map[string]string{
				"Authorization": "Bearer " + b.tenant.String() + "/" + b.scopes, "Idempotency-Key": r[0] + r[1],
			})
			if got := resp.Header.Get("Retry-After"); got != "1" {
				t.Errorf("Retry-After = %q, want 1", got)
			}
			checkProblem(t, resp, problem.RetryExhausted)
		})
	}

	held.Release()
	b.mustPost("POST/v1/entries", b.transfer("1000", "4000", 100)) // the same key as above
}
