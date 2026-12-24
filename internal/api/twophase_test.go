package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W3-03 acceptance tests: pending entries, commit and void through the real
// handler and store.

// reservation is a pending transfer dated 2026-04-01.
func (b books) reservation(debit, credit string, amount int) string {
	return asPending(b.transfer(debit, credit, amount))
}

// asPending turns the body of a post into that of a pending entry.
func asPending(body string) string {
	return strings.Replace(body, `"mode":"post"`, `"mode":"pending"`, 1)
}

// mustReserve creates a pending entry.
func (b books) mustReserve(debit, credit string, amount int) entryResponse {
	b.t.Helper()
	return b.mustPost(uuid.NewString(), b.reservation(debit, credit, amount))
}

// act calls /commit, /void or /reverse.
func (b books) act(key, id, action, body string) *http.Response {
	b.t.Helper()
	return resend(func() *http.Response {
		return do(b.t, b.srv, http.MethodPost, "/v1/entries/"+id+"/"+action, body, map[string]string{
			"Authorization": "Bearer " + b.tenant.String() + "/" + b.scopes, "Idempotency-Key": key,
		})
	})
}

func (b books) mustAct(id, action, body string) entryResponse {
	b.t.Helper()
	return readEntry(b.t, b.act(uuid.NewString(), id, action, body), http.StatusCreated)
}

func (b books) get(id string) entryResponse {
	b.t.Helper()
	return ok[entryResponse](b.client, http.MethodGet, "/v1/entries/"+id, "", http.StatusOK)
}

// wantTotals checks all four totals of an account and its version.
func (b books) wantTotals(code string, debits, credits, debitsPending, creditsPending, version int64) {
	b.t.Helper()
	g := b.balance(code)
	got := [5]int64{int64(g.DebitsPosted), int64(g.CreditsPosted), int64(g.DebitsPending), int64(g.CreditsPending), g.Version}
	if want := [5]int64{debits, credits, debitsPending, creditsPending, version}; got != want {
		b.t.Errorf("account %s: debits, credits, pending debits, pending credits, version = %v, want %v", code, got, want)
	}
}

// event returns the type and payload of the only event about an entry.
func (b books) event(entryID string) (typ string, payload map[string]any) {
	b.t.Helper()
	rows, err := testdb.Pool(b.t, testdb.Verify).Query(context.Background(),
		`select type, payload from outbox where tenant_id = $1 and subject = $2`, b.tenant, entryID)
	if err != nil {
		b.t.Fatal(err)
	}
	type row struct {
		Type    string
		Payload map[string]any
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[row])
	if err != nil {
		b.t.Fatal(err)
	}
	return r.Type, r.Payload
}

// wantEvent checks the event about e against the platform contract, member
// for member. It must list the accounts of these codes, in order, all at
// version.
func (b books) wantEvent(e entryResponse, typ string, version int, codes ...string) {
	b.t.Helper()
	gotType, payload := b.event(e.ID)
	if gotType != typ || payload["type"] != typ || payload["dataschema"] != "urn:bahi:schema:"+typ || payload["subject"] != e.ID {
		b.t.Errorf("event of %s: column %s, payload %v, want %s", e.Kind, gotType, payload, typ)
	}
	want := map[string]any{
		"entry_id": e.ID, "ledger_id": e.LedgerID, "kind": e.Kind, "effective_date": e.EffectiveDate, "description": e.Description,
		"external_ref": e.ExternalRef, "reverses_entry_id": e.ReversesEntryID, "resolves_entry_id": e.ResolvesEntryID, "created_at": e.CreatedAt,
	}
	var accounts, lines []any
	for _, code := range codes {
		accounts = append(accounts, map[string]any{"account_id": b.accounts[code], "version": version})
	}
	want["accounts"] = accounts
	for _, l := range e.Lines {
		lines = append(lines, map[string]any{"line_no": l.LineNo, "account_id": l.AccountID, "account_code": l.AccountCode,
			"asset": l.Asset, "direction": l.Direction, "amount_minor": l.AmountMinor})
	}
	if lines != nil { // ledger.entry.voided.v1 allows no lines member at all
		want["lines"] = lines
	}
	if got, want := toJSON(b.t, payload["data"]), toJSON(b.t, want); got != want {
		b.t.Errorf("event data\n got %s\nwant %s", got, want)
	}
}

func TestPendingThenCommit(t *testing.T) {
	b := newBooks(t)
	b.mustPost("fund", b.transfer("1000", "2000", 100))
	p := b.mustReserve("2000", "1000", 100)
	if p.Kind != "pending" || p.Status != "pending" || p.ResolvedBy != nil || p.Lines[0].Book != "pending" || p.Lines[1].Book != "pending" {
		t.Errorf("pending entry = %+v", p)
	}
	b.wantEvent(p, "ledger.entry.pending.v1", 2, "2000", "1000")
	b.wantTotals("2000", 0, 100, 100, 0, 2)
	if got := b.balance("2000"); got.BalanceMinor != 100 || got.AvailableMinor != 0 {
		t.Errorf("wallet = %+v, want balance 100 and available 0", got)
	}
	// The reservation counts against the limit, in both modes.
	checkProblem(t, b.post("over", b.reservation("2000", "1000", 1)), problem.LimitExceeded)
	checkProblem(t, b.post("over-post", b.transfer("2000", "1000", 1)), problem.LimitExceeded)

	// The wallet is fully reserved, and the commit goes through.
	c := b.mustAct(p.ID, "commit", `{"effective_date":"2026-04-09","description":"Settled"}`)
	if c.Kind != "commit" || c.Status != "posted" || c.EffectiveDate != "2026-04-09" || *c.Description != "Settled" ||
		c.ResolvesEntryID == nil || *c.ResolvesEntryID != p.ID || c.ResolvedBy != nil || c.ExternalRef != nil {
		t.Errorf("commit = %+v", c)
	}
	copied := p.Lines
	for i := range copied {
		copied[i].Book = "posted"
	}
	if !reflect.DeepEqual(c.Lines, copied) {
		t.Errorf("commit lines = %+v, want the pending lines, posted: %+v", c.Lines, copied)
	}
	b.wantEvent(c, "ledger.entry.posted.v1", 3, "2000", "1000")
	b.wantTotals("2000", 100, 100, 0, 0, 3)
	b.wantTotals("1000", 100, 100, 0, 0, 3)
	if got := b.get(c.ID); !reflect.DeepEqual(got, c) {
		t.Errorf("GET commit = %+v, want %+v", got, c)
	}
	if got := b.get(p.ID); got.Status != "committed" || *got.ResolvedBy != c.ID || got.ContentHash != p.ContentHash {
		t.Errorf("pending entry after the commit = %+v", got)
	}
	if got := b.statement("2000", "from=2026-04-02&to=2026-04-30"); len(got.Lines) != 1 ||
		got.Lines[0].EntryID.String() != c.ID || got.Lines[0].EffectiveDate != "2026-04-09" || got.Lines[0].RunningBalanceMinor != 0 {
		t.Errorf("statement = %+v, want one line on the commit's date", got.Lines)
	}
}

func TestPendingThenVoid(t *testing.T) {
	b := newBooks(t)
	b.mustPost("fund", b.transfer("1000", "2000", 100))
	// Two lines on one account: one version step each time.
	p := b.mustPost("hold", strings.Replace(b.body("", line("2000", "debit", 60), line("2000", "debit", 40), line("1000", "credit", 100)),
		`"mode":"post"`, `"mode":"pending"`, 1))
	b.wantTotals("2000", 0, 100, 100, 0, 2)

	v := b.mustAct(p.ID, "void", "") // the body is optional
	if v.Kind != "void" || v.Status != "void" || v.EffectiveDate != p.EffectiveDate || v.Lines == nil || len(v.Lines) != 0 ||
		v.Description != nil || v.ResolvesEntryID == nil || *v.ResolvesEntryID != p.ID {
		t.Errorf("void = %+v", v)
	}
	b.wantEvent(v, "ledger.entry.voided.v1", 3, "2000", "1000")
	b.wantTotals("2000", 0, 100, 0, 0, 3)
	b.wantTotals("1000", 100, 0, 0, 0, 3)
	if got := b.balance("2000").AvailableMinor; got != 100 {
		t.Errorf("available = %d, want 100 again", got)
	}
	if got := b.get(v.ID); !reflect.DeepEqual(got, v) {
		t.Errorf("GET void = %+v, want %+v", got, v)
	}
	if got := b.get(p.ID); got.Status != "voided" || *got.ResolvedBy != v.ID {
		t.Errorf("pending entry after the void = %+v", got)
	}
	if got := b.statement("2000", "from=2026-04-01&to=2026-04-30"); len(got.Lines) != 1 {
		t.Errorf("statement = %+v, want only the funding", got.Lines)
	}
}

const commitBody = `{"effective_date":"2026-04-09"}`

func TestResolvedOnce(t *testing.T) {
	for _, first := range []string{"commit", "void"} {
		for _, second := range []string{"commit", "void"} {
			t.Run(first+" then "+second, func(t *testing.T) {
				b := newBooks(t)
				bodies := map[string]string{"commit": commitBody, "void": `{"description":"Cancelled"}`}
				p := b.mustReserve("1000", "4000", 5)
				created := b.act("k1", p.ID, first, bodies[first])
				text := bodyText(t, created)
				var r entryResponse
				if err := json.Unmarshal([]byte(text), &r); err != nil || created.StatusCode != http.StatusCreated {
					t.Fatalf("%d: %s", created.StatusCode, text)
				}
				for _, replayed := range []bool{false, true} { // the refusal is remembered too
					resp := b.act("k2", p.ID, second, bodies[second])
					if got := checkProblem(t, resp, problem.AlreadyResolved); got["resolved_by"] != r.ID || isReplay(resp) != replayed {
						t.Errorf("resolved_by = %v (replayed %v), want %s (%v)", got["resolved_by"], isReplay(resp), r.ID, replayed)
					}
				}
				// The first key still gives the first answer. The case of the
				// id in the path makes no difference (ADR-0003).
				for _, id := range []string{p.ID, strings.ToUpper(p.ID)} {
					if resp := b.act("k1", id, first, bodies[first]); bodyText(t, resp) != text || !isReplay(resp) || resp.StatusCode != http.StatusCreated {
						t.Errorf("status %d, replayed %v, want the first response", resp.StatusCode, isReplay(resp))
					}
				}
				if n, m := b.rows("entries"), b.rows("outbox"); n != 2 || m != 2 {
					t.Errorf("%d entries, %d events, want 2 and 2", n, m)
				}
			})
		}
	}
}

// One key names one request: another action, entry or body is a mismatch.
func TestResolveKeyReused(t *testing.T) {
	b := newBooks(t)
	p, other := b.mustReserve("1000", "4000", 5), b.mustReserve("1000", "4000", 5)
	readEntry(t, b.act("k", p.ID, "commit", commitBody), http.StatusCreated)
	checkProblem(t, b.act("k", p.ID, "void", ""), problem.IdempotencyKeyReused)
	checkProblem(t, b.act("k", other.ID, "commit", commitBody), problem.IdempotencyKeyReused)
	checkProblem(t, b.act("k", p.ID, "commit", `{"effective_date":"2026-04-10"}`), problem.IdempotencyKeyReused)
	if got := b.get(other.ID).Status; got != "pending" {
		t.Errorf("the other entry is %s, want pending", got)
	}
}

func TestResolveAfterClose(t *testing.T) {
	b := newBooks(t)
	p, q := b.mustReserve("1000", "4000", 5), b.mustReserve("1000", "4000", 7) // dated 2026-04-01
	b.closeThrough("2026-04-09")

	for _, date := range []string{"2026-04-01", "2026-04-09"} {
		got := checkProblem(t, b.act(date, p.ID, "commit", `{"effective_date":"`+date+`"}`), problem.PeriodClosed)
		if got["closed_through"] != "2026-04-09" {
			t.Errorf("closed_through = %v", got["closed_through"])
		}
	}
	if got := b.get(p.ID); got.Status != "pending" || got.ResolvedBy != nil {
		t.Errorf("entry after refused commits = %+v, want it still pending", got)
	}
	b.wantTotals("1000", 0, 0, 12, 0, 2)

	// The commit's own date counts, not the pending entry's.
	c := b.mustAct(p.ID, "commit", `{"effective_date":"2026-04-10"}`)
	// A void keeps the pending entry's date, though that is now closed.
	if v := b.mustAct(q.ID, "void", ""); v.EffectiveDate != "2026-04-01" {
		t.Errorf("void is dated %s", v.EffectiveDate)
	}
	b.wantTotals("1000", 5, 0, 0, 0, 4)

	// Already resolved wins over a closed period.
	if got := checkProblem(t, b.act("late", p.ID, "commit", commitBody), problem.AlreadyResolved); got["resolved_by"] != c.ID {
		t.Errorf("resolved_by = %v, want %s", got["resolved_by"], c.ID)
	}
}

func TestResolveNotPending(t *testing.T) {
	b := newBooks(t)
	post := b.mustPost("post", b.transfer("1000", "4000", 5))
	commit := b.mustAct(b.mustReserve("1000", "4000", 5).ID, "commit", commitBody)
	void := b.mustAct(b.mustReserve("1000", "4000", 5).ID, "void", "{}")
	before := b.rows("entries")
	for _, e := range []entryResponse{post, commit, void} {
		checkProblem(t, b.act("commit-"+e.ID, e.ID, "commit", commitBody), problem.NotPending)
		checkProblem(t, b.act("void-"+e.ID, e.ID, "void", ""), problem.NotPending)
	}
	if !isReplay(b.act("void-"+post.ID, post.ID, "void", "")) {
		t.Error("not-pending was not remembered")
	}
	if n := b.rows("entries"); n != before {
		t.Errorf("%d entries, want %d", n, before)
	}
}

func TestResolveNotFound(t *testing.T) {
	b, foreign := newBooks(t), newBooks(t)
	theirs := foreign.mustReserve("1000", "4000", 5)
	for _, id := range []string{uuid.NewString(), uuid.Nil.String(), "x", theirs.ID} {
		for action, body := range map[string]string{"commit": commitBody, "void": ""} {
			for range 2 { // not remembered: the second is not a replay either
				resp := b.act(action+id, id, action, body)
				checkProblem(t, resp, problem.NotFound)
				if isReplay(resp) {
					t.Errorf("%s %s: 404 was replayed", action, id)
				}
			}
		}
	}
	if got := foreign.get(theirs.ID).Status; got != "pending" {
		t.Errorf("the other tenant's entry is %s, want pending", got)
	}
}

func TestResolveValidation(t *testing.T) {
	b := newBooks(t)
	p := b.mustReserve("1000", "4000", 5)
	keys := b.rows("idempotency_keys")
	long := strings.Repeat("x", 501)
	for _, tc := range []struct {
		action, body string
		pointers     []string
	}{
		{"commit", ``, []string{""}},
		{"commit", `{}`, []string{"/effective_date"}},
		{"commit", `{"effective_date":"2026-02-29","description":"` + long + `"}`, []string{"/effective_date", "/description"}},
		{"commit", `{"effective_date":"2026-04-09","amount_minor":"3"}`, []string{"/amount_minor"}},
		{"void", `{"effective_date":"2026-04-09"}`, []string{"/effective_date"}},
		{"void", `{"description":"` + long + `"}`, []string{"/description"}},
	} {
		wantPointers(t, b.act("k", p.ID, tc.action, tc.body), tc.pointers...)
	}
	if n := b.rows("idempotency_keys"); n != keys {
		t.Errorf("%d idempotency rows, want %d: a 400 must not use up a key", n, keys)
	}
	reader := b
	reader.scopes = "ledger:read"
	checkProblem(t, reader.act("r", p.ID, "commit", commitBody), problem.Forbidden)
	checkProblem(t, reader.act("r", p.ID, "void", ""), problem.Forbidden)
	if got := b.get(p.ID).Status; got != "pending" {
		t.Errorf("entry is %s, want pending", got)
	}
}

// Invariant 5: 10 commits and 10 voids race for one pending entry.
func TestConcurrentResolve(t *testing.T) {
	b := newBooks(t)
	b.mustPost("fund", b.transfer("1000", "2000", 100))
	p := b.mustReserve("2000", "1000", 100)
	var (
		mu      sync.Mutex
		winners []entryResponse
		losers  = map[string]int{} // by the resolved_by they were told
		wg      sync.WaitGroup
	)
	for i := range 20 {
		wg.Go(func() {
			action, body := "commit", commitBody
			if i%2 == 1 {
				action, body = "void", ""
			}
			resp := b.act(fmt.Sprint(i), p.ID, action, body)
			text := bodyText(t, resp)
			mu.Lock()
			defer mu.Unlock()
			if resp.StatusCode == http.StatusCreated {
				var e entryResponse
				if err := json.Unmarshal([]byte(text), &e); err != nil {
					t.Error(err)
				}
				winners = append(winners, e)
				return
			}
			var refusal struct {
				Type       string `json:"type"`
				ResolvedBy string `json:"resolved_by"`
			}
			if err := json.Unmarshal([]byte(text), &refusal); err != nil || refusal.Type != problem.AlreadyResolved.Type() {
				t.Errorf("status %d: %s", resp.StatusCode, text)
			}
			losers[refusal.ResolvedBy]++
		})
	}
	wg.Wait()
	if len(winners) != 1 || losers[winners[0].ID] != 19 {
		t.Fatalf("winners %+v, losers %v, want one winner that 19 losers were told about", winners, losers)
	}
	w := winners[0]
	if n, m := b.rows("entries"), b.rows("outbox"); n != 3 || m != 3 {
		t.Errorf("%d entries, %d events, want 3 and 3", n, m)
	}
	spent := int64(0)
	if w.Kind == "commit" {
		spent = 100
	}
	b.wantTotals("2000", spent, 100, 0, 0, 3)
	b.wantTotals("1000", 100, spent, 0, 0, 3)
	if got := b.get(p.ID); *got.ResolvedBy != w.ID {
		t.Errorf("resolved by %s, want %s", *got.ResolvedBy, w.ID)
	}
}

// Like TestRequestHash, for the two canonical requests of this file.
func TestResolveRequestHash(t *testing.T) {
	const path = "/v1/entries/0193f2a0-7c1e-7a00-8000-000000000001/"
	for _, tc := range []struct {
		action, want string
		canonical    any
	}{
		{"commit", "5c474e8c4a8ae34b620a8072cdbf96939c6762d796829186a4a2c8777d5a6f54", commitEntryRequest{EffectiveDate: "2026-12-18"}},
		{"void", "0e3bf2ff3ecaa0868bf0ed2120b8256a2b5ee905657c08508cb4d08aee710aeb", voidEntryRequest{}},
	} {
		got, err := idempotency(httptest.NewRequest(http.MethodPost, path+tc.action, nil), uuid.New(), tc.canonical)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%x", got.Hash) != tc.want {
			t.Errorf("%s: hash = %x, want %s", tc.action, got.Hash, tc.want)
		}
	}
}
