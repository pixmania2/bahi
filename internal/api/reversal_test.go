package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
)

// W4-01 acceptance tests: reversals through the real handler and store.

const reverseBody = `{"effective_date":"2026-04-09"}`

func TestReverse(t *testing.T) {
	b := newBooks(t)
	p := b.mustPost("post", b.body(`"description":"Wrong party","external_ref":{"system":"munshi","id":"inv-1"},`,
		line("1000", "debit", 70), line("1000", "debit", 30), line("4000", "credit", 100)))

	r := b.mustAct(p.ID, "reverse", reverseBody)
	if r.Kind != "post" || r.Status != "posted" || r.EffectiveDate != "2026-04-09" || *r.Description != "Reversal of "+p.ID ||
		r.ReversesEntryID == nil || *r.ReversesEntryID != p.ID || r.ReversedBy != nil || r.ResolvesEntryID != nil || r.ExternalRef != nil {
		t.Errorf("reversal = %+v", r)
	}
	flipped := append([]entryLineResponse(nil), p.Lines...)
	for i := range flipped {
		flipped[i].Direction = map[string]string{"debit": "credit", "credit": "debit"}[flipped[i].Direction]
	}
	if !reflect.DeepEqual(r.Lines, flipped) {
		t.Errorf("reversal lines = %+v, want %+v", r.Lines, flipped)
	}
	b.wantEvent(r, "ledger.entry.posted.v1", 2, "1000", "4000")

	// Back to a net of zero, and both totals have grown: they never decrease.
	b.wantTotals("1000", 100, 100, 0, 0, 2)
	b.wantTotals("4000", 100, 100, 0, 0, 2)
	if got := b.asOf("1000", "2026-04-08").BalanceMinor; got != 100 {
		t.Errorf("balance before the reversal's date = %d, want 100", got)
	}
	if got := b.asOf("1000", "2026-04-09").BalanceMinor; got != 0 {
		t.Errorf("balance on the reversal's date = %d, want 0", got)
	}

	if got := b.get(r.ID); !reflect.DeepEqual(got, r) {
		t.Errorf("GET reversal = %+v, want %+v", got, r)
	}
	want := p // the original gains only what is derived from the reversal
	want.Status, want.ReversedBy = "reversed", &r.ID
	if got := b.get(p.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("GET original = %+v, want %+v", got, want)
	}
}

func TestReverseCommit(t *testing.T) {
	b := newBooks(t)
	p := b.mustReserve("1000", "4000", 5)
	c := b.mustAct(p.ID, "commit", commitBody)
	r := b.mustAct(c.ID, "reverse", `{"effective_date":"2026-04-10","description":"Settled twice"}`)
	if *r.ReversesEntryID != c.ID || *r.Description != "Settled twice" {
		t.Errorf("reversal = %+v", r)
	}
	b.wantTotals("1000", 5, 5, 0, 0, 3)
	if got := b.get(c.ID); got.Status != "reversed" || *got.ReversedBy != r.ID {
		t.Errorf("commit after its reversal = %+v", got)
	}
	if got := b.get(p.ID); got.Status != "committed" || got.ReversedBy != nil {
		t.Errorf("pending entry = %+v, want it still committed", got)
	}
}

func TestReversedOnce(t *testing.T) {
	b := newBooks(t)
	p, other := b.mustPost("p", b.transfer("1000", "4000", 5)), b.mustPost("o", b.transfer("1000", "4000", 5))
	created := b.act("k1", p.ID, "reverse", reverseBody)
	text := bodyText(t, created)
	var r entryResponse
	if err := json.Unmarshal([]byte(text), &r); err != nil || created.StatusCode != http.StatusCreated {
		t.Fatalf("%d: %s", created.StatusCode, text)
	}
	for _, replayed := range []bool{false, true} { // the refusal is remembered too
		resp := b.act("k2", p.ID, "reverse", reverseBody)
		if got := checkProblem(t, resp, problem.AlreadyReversed); got["reversed_by"] != r.ID || isReplay(resp) != replayed {
			t.Errorf("reversed_by = %v (replayed %v), want %s (%v)", got["reversed_by"], isReplay(resp), r.ID, replayed)
		}
	}
	if resp := b.act("k1", p.ID, "reverse", reverseBody); bodyText(t, resp) != text || !isReplay(resp) || resp.StatusCode != http.StatusCreated {
		t.Errorf("status %d, replayed %v, want the first response", resp.StatusCode, isReplay(resp))
	}
	// One key names one request: another entry or date is a mismatch.
	checkProblem(t, b.act("k1", other.ID, "reverse", reverseBody), problem.IdempotencyKeyReused)
	checkProblem(t, b.act("k1", p.ID, "reverse", `{"effective_date":"2026-04-10"}`), problem.IdempotencyKeyReused)
	if n, m := b.rows("entries"), b.rows("outbox"); n != 3 || m != 3 {
		t.Errorf("%d entries, %d events, want 3 and 3", n, m)
	}
}

// 20 requests with different keys race to reverse one entry.
func TestConcurrentReverse(t *testing.T) {
	b := newBooks(t)
	p := b.mustPost("p", b.transfer("1000", "4000", 100))
	var (
		mu      sync.Mutex
		winners []string
		losers  = map[string]int{} // by the reversed_by they were told
		wg      sync.WaitGroup
	)
	for i := range 20 {
		wg.Go(func() {
			resp := b.act(fmt.Sprint(i), p.ID, "reverse", reverseBody)
			text := bodyText(t, resp)
			var got struct {
				ID         string `json:"id"`
				Type       string `json:"type"`
				ReversedBy string `json:"reversed_by"`
			}
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case resp.StatusCode == http.StatusCreated:
				winners = append(winners, got.ID)
			case got.Type == problem.AlreadyReversed.Type():
				losers[got.ReversedBy]++
			default:
				t.Errorf("status %d: %s", resp.StatusCode, text)
			}
		})
	}
	wg.Wait()
	if len(winners) != 1 || losers[winners[0]] != 19 {
		t.Fatalf("winners %v, losers %v, want one winner that 19 losers were told about", winners, losers)
	}
	b.wantTotals("1000", 100, 100, 0, 0, 2)
	b.wantTotals("4000", 100, 100, 0, 0, 2)
}

func TestNotReversible(t *testing.T) {
	b := newBooks(t)
	pending := b.mustReserve("1000", "4000", 5)
	void := b.mustAct(b.mustReserve("1000", "4000", 5).ID, "void", "")
	committed := b.mustReserve("1000", "4000", 5)
	b.mustAct(committed.ID, "commit", commitBody)
	reversal := b.mustAct(b.mustPost("p", b.transfer("1000", "4000", 5)).ID, "reverse", reverseBody)
	before := b.rows("entries")
	for _, e := range []entryResponse{pending, void, committed, reversal} {
		checkProblem(t, b.act("r-"+e.ID, e.ID, "reverse", reverseBody), problem.NotReversible)
	}
	if !isReplay(b.act("r-"+void.ID, void.ID, "reverse", reverseBody)) {
		t.Error("not-reversible was not remembered")
	}
	if n := b.rows("entries"); n != before {
		t.Errorf("%d entries, want %d", n, before)
	}
}

func TestReverseAfterClose(t *testing.T) {
	b := newBooks(t)
	p := b.mustPost("p", b.transfer("1000", "4000", 5)) // dated 2026-04-01
	b.closeThrough("2026-04-09")
	for _, date := range []string{"2026-04-01", "2026-04-09"} {
		got := checkProblem(t, b.act(date, p.ID, "reverse", `{"effective_date":"`+date+`"}`), problem.PeriodClosed)
		if got["closed_through"] != "2026-04-09" {
			t.Errorf("closed_through = %v", got["closed_through"])
		}
	}
	if got := b.get(p.ID); got.Status != "posted" || got.ReversedBy != nil {
		t.Errorf("entry after refused reversals = %+v", got)
	}
	// The reversal's own date counts, not the original's.
	r := b.mustAct(p.ID, "reverse", `{"effective_date":"2026-04-10"}`)
	// Already reversed wins over a closed period.
	if got := checkProblem(t, b.act("late", p.ID, "reverse", reverseBody), problem.AlreadyReversed); got["reversed_by"] != r.ID {
		t.Errorf("reversed_by = %v, want %s", got["reversed_by"], r.ID)
	}
}

// X6, design Q4: a deposit that was already spent cannot be reversed.
func TestReverseObeysLimits(t *testing.T) {
	b := newBooks(t)
	deposit := b.mustPost("deposit", b.transfer("1000", "2000", 100))
	spend := b.mustPost("spend", b.transfer("2000", "4000", 60))
	got := checkProblem(t, b.act("k", deposit.ID, "reverse", reverseBody), problem.LimitExceeded)
	if got["account_id"] != b.accounts["2000"] || got["line_no"] != 2.0 {
		t.Errorf("account_id %v, line_no %v, want the wallet on line 2", got["account_id"], got["line_no"])
	}
	if got := b.get(deposit.ID); got.Status != "posted" || got.ReversedBy != nil {
		t.Errorf("deposit after the refusal = %+v", got)
	}
	b.wantTotals("2000", 60, 100, 0, 0, 2)

	// Once the money is back it can. The refused key keeps its answer.
	b.mustAct(spend.ID, "reverse", reverseBody)
	if !isReplay(b.act("k", deposit.ID, "reverse", reverseBody)) {
		t.Error("the refusal was not remembered")
	}
	b.mustAct(deposit.ID, "reverse", reverseBody)
	b.wantTotals("2000", 160, 160, 0, 0, 4)
}

func TestReverseNotFound(t *testing.T) {
	b, foreign := newBooks(t), newBooks(t)
	theirs := foreign.mustPost("p", foreign.transfer("1000", "4000", 5))
	for _, id := range []string{uuid.NewString(), uuid.Nil.String(), "x", theirs.ID} {
		for range 2 { // not remembered: the second is not a replay either
			resp := b.act("k"+id, id, "reverse", reverseBody)
			checkProblem(t, resp, problem.NotFound)
			if isReplay(resp) {
				t.Errorf("%s: 404 was replayed", id)
			}
		}
	}
	if got := foreign.get(theirs.ID); got.Status != "posted" {
		t.Errorf("the other tenant's entry is %s", got.Status)
	}
}

func TestReverseValidation(t *testing.T) {
	b := newBooks(t)
	p := b.mustPost("p", b.transfer("1000", "4000", 5))
	for body, pointers := range map[string][]string{
		``:   {""},
		`{}`: {"/effective_date"},
		`{"effective_date":"2026-02-29","description":"` + strings.Repeat("x", 501) + `"}`: {"/effective_date", "/description"},
		`{"effective_date":"2026-04-09","lines":[]}`:                                       {"/lines"},
	} {
		wantPointers(t, b.act("k", p.ID, "reverse", body), pointers...)
	}
	if n := b.rows("idempotency_keys"); n != 1 {
		t.Errorf("%d idempotency rows, want 1: a 400 must not use up a key", n)
	}
	reader := b
	reader.scopes = "ledger:read"
	checkProblem(t, reader.act("r", p.ID, "reverse", reverseBody), problem.Forbidden)
}

// The cheque-bounce sequence of docs/reference/from-accounting-product.md §3,
// on the real chart template: a bill, a cheque that settles it with a
// discount, and the bounce, which reverses the receipt on the bounce date.
func TestChequeBounce(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	created := c.newLedger("Trading", "in-smb-trading")
	b := books{client: c, ledger: created.Ledger.ID, accounts: map[string]string{}}
	for _, a := range created.Accounts {
		b.accounts[a.Code] = a.ID.String()
	}
	for _, a := range ok[createAccountsResponse](c, http.MethodPost, "/v1/accounts",
		accountsBody(b.ledger, acct("1400:p1")), http.StatusCreated).Accounts {
		b.accounts[a.Code] = a.ID.String()
	}
	const party, bank, discount, sales = "1400:p1", "1010", "5200", "4000"

	b.mustPost("bill", b.transfer(party, sales, 10_000)) // 2026-04-01
	receipt := b.mustPost("receipt", strings.Replace(
		b.body("", line(bank, "debit", 9_800), line(discount, "debit", 200), line(party, "credit", 10_000)),
		"2026-04-01", "2026-04-05", 1))
	b.mustAct(receipt.ID, "reverse", `{"effective_date":"2026-04-12","description":"Cheque bounced"}`)

	for date, want := range map[string]map[string]int64{
		"2026-04-01": {party: 10_000, bank: 0, discount: 0, sales: 10_000},
		"2026-04-05": {party: 0, bank: 9_800, discount: 200, sales: 10_000},
		"2026-04-11": {party: 0, bank: 9_800, discount: 200, sales: 10_000},
		"2026-04-12": {party: 10_000, bank: 0, discount: 0, sales: 10_000},
	} {
		for code, balance := range want {
			if got := int64(b.asOf(code, date).BalanceMinor); got != balance {
				t.Errorf("%s on %s = %d, want %d", code, date, got, balance)
			}
		}
	}
	// The party's statement shows the bill, the receipt and the bounce.
	var running []int64
	for _, l := range b.statement(party, "from=2026-04-01&to=2026-04-30").Lines {
		running = append(running, int64(l.RunningBalanceMinor))
	}
	if want := []int64{10_000, 0, 10_000}; !reflect.DeepEqual(running, want) {
		t.Errorf("running balances = %v, want %v", running, want)
	}
}

// Like TestRequestHash, for the canonical request of this file.
func TestReverseRequestHash(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/entries/0193f2a0-7c1e-7a00-8000-000000000001/reverse", nil)
	got, err := idempotency(r, uuid.New(), reverseEntryRequest{EffectiveDate: "2026-12-18"})
	if err != nil {
		t.Fatal(err)
	}
	if h := fmt.Sprintf("%x", got.Hash); h != "404efb52809446c9f680732c56510ff0b81c9104b5277a9971f4595925f85e61" {
		t.Errorf("hash = %s", h)
	}
}
