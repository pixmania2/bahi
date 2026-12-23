package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
)

// W4-02 acceptance tests: closing a period through the real handler and store.
// How a close and a posting wait for each other is tested in internal/store.

func closeBody(date string) string { return `{"closed_through":"` + date + `"}` }

// close calls POST /v1/ledgers/{id}/close with a key that may only close.
func (b books) close(key, ledgerID, body string) *http.Response {
	b.t.Helper()
	return do(b.t, b.srv, http.MethodPost, "/v1/ledgers/"+ledgerID+"/close", body, map[string]string{
		"Authorization": "Bearer " + b.tenant.String() + "/ledger:close", "Idempotency-Key": key,
	})
}

// closeThrough closes the ledger and returns the response.
func (b books) closeThrough(date string) periodCloseResponse {
	b.t.Helper()
	resp := b.close(uuid.NewString(), b.ledger.String(), closeBody(date))
	text := bodyText(b.t, resp)
	if resp.StatusCode != http.StatusCreated {
		b.t.Fatalf("close through %s: status %d: %s", date, resp.StatusCode, text)
	}
	var c periodCloseResponse
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		b.t.Fatal(err)
	}
	return c
}

// watermark returns closed_through of GET /v1/ledgers/{id}, "" for null.
func (b books) watermark() string {
	b.t.Helper()
	l := ok[ledgerResponse](b.client, http.MethodGet, "/v1/ledgers/"+b.ledger.String(), "", http.StatusOK)
	if l.ClosedThrough == nil {
		return ""
	}
	return *l.ClosedThrough
}

// on is a transfer dated date.
func (b books) on(date string) string {
	return strings.Replace(b.transfer("1000", "4000", 1), "2026-04-01", date, 1)
}

func TestClosePeriod(t *testing.T) {
	b := newBooks(t)
	if got := b.watermark(); got != "" {
		t.Errorf("closed_through of a new ledger = %s, want null", got)
	}
	first := b.closeThrough("2026-02-28")
	if first.LedgerID != b.ledger || first.ClosedThrough != "2026-02-28" || first.PreviousClosedThrough != nil ||
		first.ClosedBy != "apikey:test" || first.ClosedAt.Location() != time.UTC || time.Since(first.ClosedAt).Abs() > time.Minute {
		t.Errorf("first close = %+v", first)
	}
	second := b.closeThrough("2026-03-31")
	if second.PreviousClosedThrough == nil || *second.PreviousClosedThrough != "2026-02-28" {
		t.Errorf("second close = %+v, want previous_closed_through 2026-02-28", second)
	}
	if got := b.watermark(); got != "2026-03-31" {
		t.Errorf("closed_through = %s, want 2026-03-31", got)
	}
	if n := count(t, `select count(*) from period_closes where ledger_id = $1 and closed_through = '2026-03-31' and closed_at = $2
		and closed_by = 'apikey:test'`, b.ledger, second.ClosedAt); n != 1 {
		t.Error("the stored close differs from the response")
	}

	if got := checkProblem(t, b.post("on", b.on("2026-03-31")), problem.PeriodClosed); got["closed_through"] != "2026-03-31" {
		t.Errorf("closed_through = %v", got["closed_through"])
	}
	b.mustPost("after", b.on("2026-04-01"))

	// Another ledger of the tenant stays open.
	if l := b.newLedger("Other", "").Ledger; l.ClosedThrough != nil {
		t.Errorf("new ledger is closed through %s", *l.ClosedThrough)
	}
}

func TestCloseNotForward(t *testing.T) {
	b := newBooks(t)
	created := b.close("k", b.ledger.String(), closeBody("2026-03-31"))
	text := bodyText(t, created)
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("status %d: %s", created.StatusCode, text)
	}
	for _, date := range []string{"2026-02-28", "2026-03-31"} {
		for _, replayed := range []bool{false, true} { // the refusal is remembered
			resp := b.close("new-"+date, b.ledger.String(), closeBody(date))
			if got := checkProblem(t, resp, problem.CloseNotForward); got["closed_through"] != "2026-03-31" || isReplay(resp) != replayed {
				t.Errorf("%s: closed_through = %v, replayed %v, want 2026-03-31, %v", date, got["closed_through"], isReplay(resp), replayed)
			}
		}
	}
	// The same key gives the first answer again, even after a later close.
	b.closeThrough("2026-04-30")
	if resp := b.close("k", b.ledger.String(), closeBody("2026-03-31")); bodyText(t, resp) != text || !isReplay(resp) || resp.StatusCode != http.StatusCreated {
		t.Errorf("status %d, replayed %v, want the first response", resp.StatusCode, isReplay(resp))
	}
	checkProblem(t, b.close("k", b.ledger.String(), closeBody("2026-05-31")), problem.IdempotencyKeyReused)
	if n, m := b.rows("period_closes"), b.rows("outbox"); n != 2 || m != 2 {
		t.Errorf("%d closes, %d events, want 2 and 2", n, m)
	}
}

func TestCloseInFuture(t *testing.T) {
	b := newBooks(t)
	// Two days ahead, so that the answer is the same if midnight passes.
	before := ledger.BusinessDate(time.Now()).String()
	got := checkProblem(t, b.close("k", b.ledger.String(), closeBody(ledger.BusinessDate(time.Now().AddDate(0, 0, 2)).String())), problem.CloseInFuture)
	if after := ledger.BusinessDate(time.Now()).String(); got["today"] != before && got["today"] != after {
		t.Errorf("today = %v, want %s", got["today"], after)
	}
	if w := b.watermark(); w != "" {
		t.Errorf("closed_through = %s after a refused close", w)
	}
	b.closeThrough(before) // today itself can be closed
}

func TestPendingAcrossClose(t *testing.T) {
	b := newBooks(t)
	p := b.mustPost("hold", strings.Replace(b.on("2026-03-10"), `"mode":"post"`, `"mode":"pending"`, 1))
	b.closeThrough("2026-03-31") // an open pending entry does not block it
	checkProblem(t, b.act("late", p.ID, "commit", `{"effective_date":"2026-03-30"}`), problem.PeriodClosed)
	if c := b.mustAct(p.ID, "commit", `{"effective_date":"2026-04-02"}`); c.EffectiveDate != "2026-04-02" {
		t.Errorf("commit = %+v", c)
	}
}

// The event is what the platform contract's envelope and
// ledger.period.closed.v1 say, member for member.
func TestCloseEvent(t *testing.T) {
	b := newBooks(t)
	const trace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	for _, tc := range []struct{ date, previous string }{{"2026-02-28", "null"}, {"2026-03-31", `"2026-02-28"`}} {
		resp := do(t, b.srv, http.MethodPost, "/v1/ledgers/"+b.ledger.String()+"/close", closeBody(tc.date), map[string]string{
			"Authorization": "Bearer " + b.tenant.String() + "/ledger:close", "Idempotency-Key": tc.date, "traceparent": trace,
		})
		var c periodCloseResponse
		if err := json.NewDecoder(resp.Body).Decode(&c); err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("status %d, %v", resp.StatusCode, err)
		}
		if n := count(t, `select count(*) from outbox where tenant_id = $1 and topic = 'ledger.entries.v1' and partition_key = $2
			and type = 'ledger.period.closed.v1' and subject = $2 and traceparent = $3 and event_id::text = payload->>'id'
			and payload - 'id' = $4::jsonb`, b.tenant, b.ledger.String(), trace, fmt.Sprintf(`{
				"specversion":"1.0","source":"urn:bahi:ledger:%[1]s","type":"ledger.period.closed.v1","subject":"%[1]s","time":%[2]s,
				"datacontenttype":"application/json","dataschema":"urn:bahi:schema:ledger.period.closed.v1",
				"partitionkey":"%[1]s","tenantid":"%[3]s","traceparent":"%[4]s",
				"data":{"ledger_id":"%[1]s","closed_through":"%[5]s","previous_closed_through":%[6]s,"closed_at":%[2]s}}`,
			b.ledger, toJSON(t, c.ClosedAt), b.tenant, trace, tc.date, tc.previous)); n != 1 {
			t.Errorf("%d events match the contract for the close through %s, want 1", n, tc.date)
		}
	}
}

func TestCloseRejects(t *testing.T) {
	b, foreign := newBooks(t), newBooks(t)
	own := b.ledger.String()
	for body, pointer := range map[string]string{
		``:                        "",
		`{}`:                      "/closed_through",
		closeBody("2026-02-29"):   "/closed_through",
		`{"closed_through":null}`: "/closed_through",
		`{"closed_through":"2026-03-31","ledger_id":"x"}`: "/ledger_id",
	} {
		wantPointers(t, b.close("k", own, body), pointer)
	}
	if n := b.rows("idempotency_keys"); n != 0 {
		t.Errorf("%d idempotency rows, want 0: a 400 must not use up a key", n)
	}
	for _, id := range []string{uuid.NewString(), uuid.Nil.String(), "x", foreign.ledger.String()} {
		for range 2 { // not remembered: the second is not a replay either
			resp := b.close("404-"+id, id, closeBody("2026-03-31"))
			checkProblem(t, resp, problem.NotFound)
			if isReplay(resp) {
				t.Errorf("%s: 404 was replayed", id)
			}
		}
	}
	// After a 404 the key is unused: a different request may have it (E2).
	b.close("after-404", uuid.NewString(), closeBody("2026-03-31"))
	readEntry(t, b.post("after-404", b.transfer("1000", "4000", 100)), http.StatusCreated)
	checkProblem(t, b.close("after-404", uuid.NewString(), closeBody("2026-03-31")), problem.IdempotencyKeyReused)

	if got := foreign.watermark(); got != "" {
		t.Errorf("the other tenant's ledger is closed through %s", got)
	}
	// ledger:read and ledger:write are not enough.
	checkProblem(t, b.call(http.MethodPost, "/v1/ledgers/"+own+"/close", closeBody("2026-03-31")), problem.Forbidden)
	if got := b.watermark(); got != "" {
		t.Errorf("closed_through = %s, want null", got)
	}
}

// Like TestRequestHash, for the canonical request of a close.
func TestCloseRequestHash(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/ledgers/0193f2a0-7c1e-7a00-8000-000000000001/close", nil)
	got, err := idempotency(r, uuid.New(), closePeriodRequest{ClosedThrough: "2026-03-31"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "24c4bccaeebabaf021706eec69a6485020d58eb040eac182625c33694cd73679"; fmt.Sprintf("%x", got.Hash) != want {
		t.Errorf("hash = %x, want %s", got.Hash, want)
	}
}
