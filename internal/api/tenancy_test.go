package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W5-03: the journal cases of the cross-tenant attack suite, over HTTP. The
// cases below the API (rows, foreign keys, policies) are in
// internal/store/tenancy_test.go and journal_schema_test.go.

// sameProblem requires two responses to be the same problem, so that nobody
// can tell one cause from the other. Only the trace id may differ.
func sameProblem(t *testing.T, what string, p problem.Problem, foreign, missing *http.Response) {
	t.Helper()
	f, m := checkProblem(t, foreign, p), checkProblem(t, missing, p)
	delete(f, "instance")
	delete(m, "instance")
	if got, want := toJSON(t, f), toJSON(t, m); got != want {
		t.Errorf("%s: another tenant's id answers %s\nan unknown id answers %s", what, got, want)
	}
}

// Threat T1: tenant A knows B's ids, keys and references, and uses them. A
// learns nothing, not even that they exist, and B's books do not change.
func TestAttackJournal(t *testing.T) {
	a, b := newBooks(t), newBooks(t)
	const ref = `"external_ref":{"system":"munshi","id":"pay-1"},`
	bBody := b.body(ref, line("1000", "debit", 500), line("4000", "credit", 500))
	posted := b.mustPost("b-key", bBody)
	pending := b.mustReserve("1000", "4000", 70)

	t.Run("post a line to B's account", func(t *testing.T) {
		to := func(account string) string {
			return a.body("", line("1000", "debit", 1), `{"account_id":"`+account+`","direction":"credit","amount_minor":"1"}`)
		}
		sameProblem(t, "account", problem.UnknownAccount,
			a.post("acc-foreign", to(b.accounts["4000"])), a.post("acc-unknown", to(uuid.NewString())))
	})
	t.Run("post into B's ledger", func(t *testing.T) {
		into := func(ledger string) string {
			return strings.Replace(a.transfer("1000", "4000", 1), a.ledger.String(), ledger, 1)
		}
		sameProblem(t, "ledger", problem.UnknownAccount,
			a.post("led-foreign", into(b.ledger.String())), a.post("led-unknown", into(uuid.NewString())))
	})
	t.Run("read B's entries", func(t *testing.T) {
		for _, id := range []string{posted.ID, pending.ID} {
			sameProblem(t, "GET", problem.NotFound,
				a.call(http.MethodGet, "/v1/entries/"+id, ""), a.call(http.MethodGet, "/v1/entries/"+uuid.NewString(), ""))
		}
	})
	t.Run("act on B's entries", func(t *testing.T) {
		for _, c := range []struct{ action, id, body string }{
			{"commit", pending.ID, commitBody},
			{"void", pending.ID, ""},
			{"reverse", posted.ID, reverseBody},
		} {
			sameProblem(t, c.action, problem.NotFound,
				a.act(c.action+"-foreign", c.id, c.action, c.body), a.act(c.action+"-unknown", uuid.NewString(), c.action, c.body))
		}
	})
	t.Run("replay B's request with B's key", func(t *testing.T) {
		// The strongest form: the very bytes B sent. A must not be handed
		// B's stored response, nor be told that the key was used.
		resp := a.post("b-key", bBody)
		if isReplay(resp) {
			t.Error("B's response was replayed to A")
		}
		checkProblem(t, resp, problem.UnknownAccount)
	})
	t.Run("reuse B's key and external reference", func(t *testing.T) {
		b.mustPost("shared-key", b.transfer("1000", "4000", 1))
		resp := a.post("shared-key", a.body(ref, line("1000", "debit", 3), line("4000", "credit", 3)))
		if isReplay(resp) {
			t.Error("A's first use of the key is marked as a replay")
		}
		if e := readEntry(t, resp, http.StatusCreated); e.ID == posted.ID || e.LedgerID != a.ledger.String() {
			t.Errorf("entry %s in ledger %s, want a new one in A's ledger", e.ID, e.LedgerID)
		}
	})

	// B's side: two postings and one reservation, still open and unreversed.
	if n := b.rows("entries"); n != 3 {
		t.Errorf("B has %d entries, want 3", n)
	}
	if got := b.get(pending.ID).Status; got != "pending" {
		t.Errorf("B's reservation is %s, want pending", got)
	}
	if got := b.get(posted.ID); got.Status != "posted" || got.ReversedBy != nil {
		t.Errorf("B's entry is %s, reversed by %v", got.Status, got.ReversedBy)
	}
	b.wantTotals("1000", 501, 0, 70, 0, 3)
	// A's side: only its one successful posting.
	if n := a.rows("entries"); n != 1 {
		t.Errorf("A has %d entries, want 1", n)
	}
}

// Threat T4: the client supplies the tenant. No endpoint takes one, so a
// member called tenant_id or tenant, in any object of any body, is an unknown
// field. The value used is another real tenant's id.
func TestTenantInBodyIsRejected(t *testing.T) {
	b := newBooks(t)
	victim := testdb.NewTenant(t).String()
	pending := b.mustReserve("1000", "4000", 5)
	all := b.client
	all.scopes = "ledger:write,ledger:close"

	// One valid body for each POST route. {id} in the path is replaced.
	bodies := map[string]struct{ id, body string }{
		"/v1/assets":                    {"", `{"code":"USD","kind":"currency","scale":2}`},
		"/v1/ledgers":                   {"", `{"name":"Second"}`},
		"/v1/ledgers/{ledger_id}/close": {b.ledger.String(), closeBody("2026-03-31")},
		"/v1/accounts":                  {"", accountsBody(b.ledger, acct("5000"))},
		"/v1/entries": {"", b.body(`"external_ref":{"system":"munshi","id":"t4"},`,
			line("1000", "debit", 1), line("4000", "credit", 1))},
		"/v1/entries/{entry_id}/commit":  {pending.ID, commitBody},
		"/v1/entries/{entry_id}/void":    {pending.ID, `{"description":"x"}`},
		"/v1/entries/{entry_id}/reverse": {pending.ID, reverseBody},
	}
	for _, route := range postRoutes(t) {
		if _, ok := bodies[route]; !ok {
			t.Errorf("no body for POST %s; add one", route)
		}
	}

	keys, entries := b.rows("idempotency_keys"), b.rows("entries")
	for route, tc := range bodies {
		path := route
		if i, j := strings.Index(path, "{"), strings.Index(path, "}"); i >= 0 {
			path = path[:i] + tc.id + path[j+1:]
		}
		for _, name := range []string{"tenant_id", "tenant"} {
			for _, planted := range plantMember(t, tc.body, name, victim) {
				t.Run(route+" "+planted.pointer, func(t *testing.T) {
					wantPointers(t, all.call(http.MethodPost, path, planted.body), planted.pointer)
				})
			}
		}
	}
	if k, e := b.rows("idempotency_keys"), b.rows("entries"); k != keys || e != entries {
		t.Errorf("%d keys and %d entries, want %d and %d: a rejected body stored something", k, e, keys, entries)
	}
	if n := count(t, `select (select count(*) from ledgers where tenant_id = $1) + (select count(*) from assets where tenant_id = $1)
		+ (select count(*) from accounts where tenant_id = $1)`, victim); n != 0 {
		t.Errorf("%d rows were created for the other tenant", n)
	}
}

// postRoutes lists the path pattern of every POST endpoint, from the router.
func postRoutes(t *testing.T) []string {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	st, err := store.New(testdb.Pool(t, testdb.App), store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(Config{
		Logger: log, Auth: chartAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: Routes(st, log),
	})
	var routes []string
	err = chi.Walk(h.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodPost && !strings.HasSuffix(route, "/*") {
			routes = append(routes, route)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) == 0 {
		t.Fatal("no POST routes found")
	}
	return routes
}

type plantedBody struct{ pointer, body string }

// plantMember returns one copy of the JSON object body for each object in it,
// at any depth, with the member name added to that object, and the JSON
// pointer of the added member.
func plantMember(t *testing.T, body, name, value string) []plantedBody {
	t.Helper()
	var root any
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	var out []plantedBody
	var visit func(v any, pointer string)
	visit = func(v any, pointer string) {
		switch v := v.(type) {
		case map[string]any:
			v[name] = value
			out = append(out, plantedBody{pointer + "/" + name, toJSON(t, root)})
			delete(v, name)
			for k, child := range v {
				visit(child, pointer+"/"+k)
			}
		case []any:
			for i, child := range v {
				visit(child, pointer+"/"+strconv.Itoa(i))
			}
		}
	}
	visit(root, "")
	slices.SortFunc(out, func(x, y plantedBody) int { return strings.Compare(x.pointer, y.pointer) })
	return out
}
