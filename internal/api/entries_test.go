package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
	"github.com/pixmania2/bahi/internal/verify"
)

// W3-01 acceptance tests: POST and GET /v1/entries through the real handler
// and store.

// books is a client with a ledger of three INR accounts: 1000 (asset), 4000
// (income) and 2000, a liability whose debits must not exceed its credits.
type books struct {
	client
	ledger   uuid.UUID
	accounts map[string]string // id by code
	damaged  *bool             // set by a test that writes impossible rows on purpose
	setup    int               // idempotency keys that newBooks used
}

func newBooks(t *testing.T) books {
	t.Helper()
	c := newChartClient(t)
	c.registerINR()
	b := books{client: c, ledger: c.newLedger("Books", "").Ledger.ID, accounts: map[string]string{}, damaged: new(bool)}
	// Whatever a test does through the API, no invariant may be broken when
	// it ends (W4-03).
	t.Cleanup(func() {
		if *b.damaged {
			return
		}
		r, err := verify.Run(context.Background(), testdb.Pool(t, testdb.Verify), c.tenant)
		if err != nil || !r.Clean {
			t.Errorf("bahi verify after the test: %v, %+v", err, r)
		}
	})
	for _, a := range ok[createAccountsResponse](c, http.MethodPost, "/v1/accounts", accountsBody(b.ledger,
		acct("1000"), `{"code":"4000","name":"Sales","type":"income","asset":"INR"}`,
		`{"code":"2000","name":"Wallet","type":"liability","asset":"INR","flags":["DEBITS_MUST_NOT_EXCEED_CREDITS"]}`,
	), http.StatusCreated).Accounts {
		b.accounts[a.Code] = a.ID.String()
	}
	b.setup = b.rows("idempotency_keys")
	return b
}

func line(code, direction string, amount int) string {
	return fmt.Sprintf(`{"account_code":"%s","direction":"%s","amount_minor":"%d"}`, code, direction, amount)
}

// body is a request of the given lines. extra is more members, each
// followed by a comma.
func (b books) body(extra string, lines ...string) string {
	return `{` + extra + `"ledger_id":"` + b.ledger.String() + `","mode":"post","effective_date":"2026-04-01","lines":[` +
		strings.Join(lines, ",") + `]}`
}

// transfer debits one account and credits another.
func (b books) transfer(debit, credit string, amount int) string {
	return b.body("", line(debit, "debit", amount), line(credit, "credit", amount))
}

// resend sends a request as a client would (spec W5-01, R9): after 503
// retry-exhausted it sends it again with the same key, up to 5 times. That
// answer only comes from the serializable strategy, or after a lock timeout.
func resend(send func() *http.Response) *http.Response {
	for try := 0; ; try++ {
		resp := send()
		if resp.StatusCode != http.StatusServiceUnavailable || try == 5 {
			return resp
		}
		_ = resp.Body.Close()
	}
}

func (b books) post(key, body string, traceparent ...string) *http.Response {
	b.t.Helper()
	h := map[string]string{"Authorization": "Bearer " + b.tenant.String() + "/" + b.scopes, "Idempotency-Key": key}
	for _, v := range traceparent {
		h["traceparent"] = v
	}
	return resend(func() *http.Response { return do(b.t, b.srv, http.MethodPost, "/v1/entries", body, h) })
}

func (b books) mustPost(key, body string) entryResponse {
	b.t.Helper()
	return readEntry(b.t, b.post(key, body), http.StatusCreated)
}

func readEntry(t *testing.T, resp *http.Response, status int) entryResponse {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status {
		t.Fatalf("status %d, want %d: %s", resp.StatusCode, status, raw)
	}
	var e entryResponse
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		t.Fatal(err)
	}
	return e
}

// rows counts the tenant's rows in one of the journal's tables.
func (b books) rows(table string) int {
	b.t.Helper()
	return count(b.t, `select count(*) from `+table+` where tenant_id = $1`, b.tenant)
}

// keys counts the idempotency keys used since newBooks.
func (b books) keys() int {
	b.t.Helper()
	return b.rows("idempotency_keys") - b.setup
}

// wantBalance checks the posted totals and version of an account.
func (b books) wantBalance(code string, debits, credits, version int) {
	b.t.Helper()
	if count(b.t, `select count(*) from account_balances where account_id = $1 and debits_posted = $2
		and credits_posted = $3 and version = $4 and debits_pending = 0 and credits_pending = 0`,
		b.accounts[code], debits, credits, version) != 1 {
		b.t.Errorf("account %s is not at debits %d, credits %d, version %d", code, debits, credits, version)
	}
}

func isReplay(resp *http.Response) bool { return resp.Header.Get("Idempotent-Replayed") == "true" }

func bodyText(t *testing.T, resp *http.Response) string {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPostEntry(t *testing.T) {
	b := newBooks(t)
	const trace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	resp := b.post("k", b.body(`"description":"Cash sale","external_ref":{"system":"munshi","id":"inv-1"},`,
		`{"account_id":"`+strings.ToUpper(b.accounts["1000"])+`","direction":"debit","amount_minor":"700"}`,
		line("1000", "debit", 300), line("4000", "credit", 1000)), trace)
	if isReplay(resp) {
		t.Error("the first response is marked as a replay")
	}
	e := readEntry(t, resp, http.StatusCreated)

	if e.Kind != "post" || e.Status != "posted" || e.EffectiveDate != "2026-04-01" || *e.Description != "Cash sale" ||
		*e.ExternalRef != (externalRef{"munshi", "inv-1"}) || e.LedgerID != b.ledger.String() || len(e.ContentHash) != 64 ||
		e.ReversesEntryID != nil || e.ReversedBy != nil || e.ResolvesEntryID != nil || e.ResolvedBy != nil ||
		e.CreatedAt.Location() != time.UTC || uuid.MustParse(e.ID).Version() != 7 {
		t.Errorf("entry = %+v", e)
	}
	want := []entryLineResponse{
		{1, b.accounts["1000"], "1000", "INR", "debit", 700, "posted"},
		{2, b.accounts["1000"], "1000", "INR", "debit", 300, "posted"},
		{3, b.accounts["4000"], "4000", "INR", "credit", 1000, "posted"},
	}
	if fmt.Sprint(e.Lines) != fmt.Sprint(want) {
		t.Errorf("lines = %v, want %v", e.Lines, want)
	}
	b.wantBalance("1000", 1000, 0, 1) // two lines, one version
	b.wantBalance("4000", 0, 1000, 1)
	if e, o, k := b.rows("entries"), b.rows("outbox"), b.keys(); e != 1 || o != 1 || k != 1 {
		t.Errorf("%d entries, %d outbox rows and %d keys, want 1 of each", e, o, k)
	}
	if count(t, `select count(*) from entries where id = $1 and created_by = 'apikey:test'`, e.ID) != 1 {
		t.Error("created_by is not the principal")
	}

	got := ok[entryResponse](b.client, http.MethodGet, "/v1/entries/"+e.ID, "", http.StatusOK)
	if j1, j2 := toJSON(t, got), toJSON(t, e); j1 != j2 {
		t.Errorf("GET  = %s\nPOST = %s", j1, j2)
	}
	checkProblem(t, b.other().call(http.MethodGet, "/v1/entries/"+e.ID, ""), problem.NotFound)

	b.checkEvent(e, trace)
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// checkEvent compares the only outbox row with the platform contract's
// envelope and ledger.entry.posted.v1, member for member.
func (b books) checkEvent(e entryResponse, trace string) {
	b.t.Helper()
	var (
		eventID, topic, key, typ, subject, tp string
		payload                               map[string]any
	)
	err := testdb.Pool(b.t, testdb.Verify).QueryRow(context.Background(),
		`select event_id::text, topic, partition_key, type, subject, traceparent, payload from outbox where tenant_id = $1`,
		b.tenant).Scan(&eventID, &topic, &key, &typ, &subject, &tp, &payload)
	if err != nil {
		b.t.Fatal(err)
	}
	if topic != "ledger.entries.v1" || key != e.LedgerID || typ != "ledger.entry.posted.v1" || subject != e.ID || tp != trace {
		b.t.Errorf("outbox columns: %s %s %s %s %s", topic, key, typ, subject, tp)
	}
	var want map[string]any
	created := toJSON(b.t, e.CreatedAt)
	err = json.Unmarshal(fmt.Appendf(nil, `{
		"specversion":"1.0","id":"%[1]s","source":"urn:bahi:ledger:%[2]s","type":"ledger.entry.posted.v1","subject":"%[3]s",
		"time":%[4]s,"datacontenttype":"application/json","dataschema":"urn:bahi:schema:ledger.entry.posted.v1",
		"partitionkey":"%[2]s","tenantid":"%[5]s","traceparent":"%[6]s",
		"data":{"entry_id":"%[3]s","ledger_id":"%[2]s","kind":"post","effective_date":"2026-04-01","description":"Cash sale",
			"external_ref":{"system":"munshi","id":"inv-1"},"reverses_entry_id":null,"resolves_entry_id":null,"created_at":%[4]s,
			"lines":[
				{"line_no":1,"account_id":"%[7]s","account_code":"1000","asset":"INR","direction":"debit","amount_minor":"700"},
				{"line_no":2,"account_id":"%[7]s","account_code":"1000","asset":"INR","direction":"debit","amount_minor":"300"},
				{"line_no":3,"account_id":"%[8]s","account_code":"4000","asset":"INR","direction":"credit","amount_minor":"1000"}],
			"accounts":[{"account_id":"%[7]s","version":1},{"account_id":"%[8]s","version":1}]}}`,
		eventID, e.LedgerID, e.ID, created, b.tenant, trace, b.accounts["1000"], b.accounts["4000"]), &want)
	if err != nil {
		b.t.Fatal(err)
	}
	if got, want := toJSON(b.t, payload), toJSON(b.t, want); got != want { // maps encode with sorted keys
		b.t.Errorf("payload\n got %s\nwant %s", got, want)
	}
}

func TestReplay(t *testing.T) {
	b := newBooks(t)
	first := b.post("k", b.transfer("1000", "4000", 500))
	text := bodyText(t, first)
	if first.StatusCode != http.StatusCreated {
		t.Fatal(text)
	}

	// The same request, written differently.
	reordered := `{"lines":[{"amount_minor":"500","direction":"debit","account_code":"1000"},` +
		` {"direction":"credit","account_code":"4000","amount_minor":"500"}], "effective_date":"2026-04-01","description":"",` +
		`"mode":"post","ledger_id":"` + strings.ToUpper(b.ledger.String()) + `"}`
	for _, body := range []string{b.transfer("1000", "4000", 500), reordered} {
		resp := b.post("k", body)
		if got := bodyText(t, resp); resp.StatusCode != http.StatusCreated || !isReplay(resp) || got != text ||
			resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("replay %d (replayed %v): %s\nwant %s", resp.StatusCode, isReplay(resp), got, text)
		}
	}
	resp := b.post("k", b.transfer("1000", "4000", 501))
	checkProblem(t, resp, problem.IdempotencyKeyReused)
	if isReplay(resp) {
		t.Error("a mismatch is marked as a replay")
	}
	if n, m := b.rows("entries"), b.rows("outbox"); n != 1 || m != 1 {
		t.Errorf("%d entries, %d outbox rows, want 1 and 1", n, m)
	}

	// Keys belong to a tenant.
	other := newBooks(t)
	other.mustPost("k", other.transfer("1000", "4000", 1))
}

// ADR-0003 option B: a business failure is remembered like a success. The
// work is undone, and only a new key tries again.
func TestBusinessFailuresAreRemembered(t *testing.T) {
	b, foreign := newBooks(t), newBooks(t)
	overLimit := b.transfer("2000", "1000", 100)

	for _, tc := range []struct {
		name, body string
		problem    problem.Problem
		want       map[string]any // extension members
	}{
		{"limit", overLimit, problem.LimitExceeded, map[string]any{"account_id": b.accounts["2000"], "line_no": 1.0}},
		{"unbalanced", b.body("", line("1000", "debit", 100), line("4000", "credit", 99)), problem.UnbalancedEntry,
			map[string]any{"asset": "INR", "debits_minor": "100", "credits_minor": "99"}},
		{"one-line", b.body("", line("1000", "debit", 100)), problem.InvalidEntry, nil},
		{"no-lines", b.body(""), problem.InvalidEntry, nil},
		{"unknown-account", b.transfer("1000", "9999", 1), problem.UnknownAccount, map[string]any{"line_no": 2.0}},
		{"foreign-account", b.body("", line("1000", "debit", 1),
			`{"account_id":"`+foreign.accounts["4000"]+`","direction":"credit","amount_minor":"1"}`),
			problem.UnknownAccount, map[string]any{"line_no": 2.0}},
		{"foreign-ledger", foreign.transfer("1000", "4000", 1), problem.UnknownAccount, map[string]any{"line_no": 1.0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, again := b.post(tc.name, tc.body), b.post(tc.name, tc.body)
			if isReplay(first) || !isReplay(again) {
				t.Errorf("replayed = %v then %v, want false then true", isReplay(first), isReplay(again))
			}
			got := checkProblem(t, first, tc.problem)
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
			if r := checkProblem(t, again, tc.problem); toJSON(t, r) != toJSON(t, got) {
				t.Errorf("replay = %v, want %v", r, got)
			}
		})
	}
	if n, m := b.rows("entries"), b.rows("outbox"); n != 0 || m != 0 {
		t.Errorf("%d entries and %d outbox rows after failures, want none", n, m)
	}
	b.wantBalance("1000", 0, 0, 0)

	b.mustPost("fund", b.transfer("1000", "2000", 100))
	checkProblem(t, b.post("limit", overLimit), problem.LimitExceeded) // still the first answer
	b.mustPost("limit-2", overLimit)
	b.wantBalance("2000", 100, 100, 2)
}

func TestExternalRef(t *testing.T) {
	b := newBooks(t)
	const ref = `"external_ref":{"system":"munshi","id":"pay-1"},`
	b.mustPost("fund", b.transfer("1000", "2000", 100))
	spend := b.body(ref, line("2000", "debit", 100), line("1000", "credit", 100))
	first := b.mustPost("k1", spend)

	// Owner decision 2026-12-22: sent again with a new key it is a duplicate,
	// although by now it would also break the limit and then the period.
	want := func(key string) {
		t.Helper()
		if p := checkProblem(t, b.post(key, spend), problem.DuplicateExternalRef); p["entry_id"] != first.ID {
			t.Errorf("entry_id = %v, want %s", p["entry_id"], first.ID)
		}
	}
	want("k2")
	b.closeThrough("2026-04-01")
	want("k3")

	// The reference is unique per ledger, not per tenant or globally.
	other := newBooks(t)
	other.mustPost("k", other.body(ref, line("1000", "debit", 1), line("4000", "credit", 1)))
}

func TestPeriodClosed(t *testing.T) {
	b := newBooks(t)
	b.closeThrough("2026-03-31")
	b.mustPost("after", b.transfer("1000", "4000", 1)) // dated 2026-04-01
	b.closeThrough("2026-04-01")
	p := checkProblem(t, b.post("on", b.transfer("1000", "4000", 1)), problem.PeriodClosed)
	if p["closed_through"] != "2026-04-01" {
		t.Errorf("closed_through = %v", p["closed_through"])
	}
}

// A 400 is decided before the key is claimed, so the key stays unused.
func TestPostEntryValidation(t *testing.T) {
	b := newBooks(t)
	good := []string{line("1000", "debit", 1), line("4000", "credit", 1)}
	valid := b.body("", good...)
	for name, tc := range map[string]struct{ body, pointer string }{
		"mode":             {strings.Replace(valid, `"post"`, `"commit"`, 1), "/mode"},
		"date":             {strings.Replace(valid, "2026-04-01", "2026-02-29", 1), "/effective_date"},
		"ledger":           {strings.Replace(valid, b.ledger.String(), "x", 1), "/ledger_id"},
		"tenant":           {b.body(`"tenant_id":"x",`, good...), "/tenant_id"},
		"description":      {b.body(`"description":"`+strings.Repeat("x", 501)+`",`, good...), "/description"},
		"description NUL":  {b.body(`"description":"a\u0000",`, good...), "/description"},
		"ref system":       {b.body(`"external_ref":{"system":"Munshi","id":"1"},`, good...), "/external_ref/system"},
		"ref id":           {b.body(`"external_ref":{"system":"munshi","id":""},`, good...), "/external_ref/id"},
		"number amount":    {b.body("", good[0], strings.Replace(good[1], `"1"`, `1`, 1)), "/lines/1/amount_minor"},
		"zero amount":      {b.body("", good[0], line("4000", "credit", 0)), "/lines/1/amount_minor"},
		"negative amount":  {b.body("", good[0], line("4000", "credit", -1)), "/lines/1/amount_minor"},
		"direction":        {b.body("", good[0], line("4000", "C", 1)), "/lines/1/direction"},
		"code":             {b.body("", good[0], line("40 00", "credit", 1)), "/lines/1/account_code"},
		"no account":       {b.body("", good[0], `{"direction":"credit","amount_minor":"1"}`), "/lines/1"},
		"two accounts":     {b.body("", good[0], strings.Replace(good[1], `{`, `{"account_id":"`+b.accounts["4000"]+`",`, 1)), "/lines/1"},
		"account id":       {b.body("", good[0], `{"account_id":"","direction":"credit","amount_minor":"1"}`), "/lines/1/account_id"},
		"zero account id":  {b.body("", good[0], `{"account_id":"`+uuid.Nil.String()+`","direction":"credit","amount_minor":"1"}`), "/lines/1/account_id"},
		"lines are absent": {strings.Replace(valid, `"lines":[`+strings.Join(good, ",")+`]`, `"description":""`, 1), "/lines"},
	} {
		t.Run(name, func(t *testing.T) {
			wantPointers(t, b.post("k", tc.body), tc.pointer)
		})
	}
	if n := b.keys(); n != 0 {
		t.Errorf("%d idempotency rows after 400s, want 0", n)
	}
	b.mustPost("k", valid)

	reader := b
	reader.scopes = "ledger:read"
	checkProblem(t, reader.post("r", valid), problem.Forbidden)
}

// 20 requests with one key: exactly one entry. Those that arrive while the
// first is running are told so at once; retrying gives everyone its id.
func TestConcurrentSameKey(t *testing.T) {
	b := newBooks(t)
	body := b.transfer("1000", "4000", 100)
	var (
		mu  sync.Mutex
		ids = map[string]int{}
		wg  sync.WaitGroup
	)
	for range 20 {
		wg.Go(func() {
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				resp := b.post("same", body)
				text := bodyText(t, resp)
				if resp.StatusCode == http.StatusConflict && strings.Contains(text, problem.IdempotencyKeyInProgress.Type()) {
					continue
				}
				var e entryResponse
				if err := json.Unmarshal([]byte(text), &e); err != nil || resp.StatusCode != http.StatusCreated {
					t.Errorf("status %d: %s", resp.StatusCode, text)
				}
				mu.Lock()
				ids[e.ID]++
				mu.Unlock()
				return
			}
			t.Error("still in progress after 20 s")
		})
	}
	wg.Wait()
	if len(ids) != 1 || b.rows("entries") != 1 || b.rows("outbox") != 1 {
		t.Errorf("ids %v, %d entries, %d outbox rows, want one of each", ids, b.rows("entries"), b.rows("outbox"))
	}
	b.wantBalance("1000", 100, 0, 1)
}

// 50 debits race for an account funded for 10 (invariant 4).
func TestConcurrentLimit(t *testing.T) {
	b := newBooks(t)
	b.mustPost("fund", b.transfer("1000", "2000", 1000))
	statuses := make(chan int, 50)
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			resp := b.post(fmt.Sprintf("k%d", i), b.transfer("2000", "1000", 100))
			if text := bodyText(t, resp); resp.StatusCode != http.StatusCreated && !strings.Contains(text, problem.LimitExceeded.Type()) {
				t.Errorf("status %d: %s", resp.StatusCode, text)
			}
			statuses <- resp.StatusCode
		})
	}
	wg.Wait()
	close(statuses)
	got := map[int]int{}
	for s := range statuses {
		got[s]++
	}
	if got[http.StatusCreated] != 10 || got[http.StatusConflict] != 40 {
		t.Errorf("statuses = %v, want 10 × 201 and 40 × 409", got)
	}
	b.wantBalance("2000", 1000, 1000, 11)
}

// The answers that are not stored: a lock timeout says when to retry, and a
// lost lease is "in progress" (owner decision, 2026-12-22).
func TestUnstoredOutcomes(t *testing.T) {
	h := &handlers{log: slog.New(slog.DiscardHandler)}
	for _, tc := range []struct {
		err        error
		want       problem.Problem
		retryAfter string
	}{
		{store.ErrLockTimeout, problem.RetryExhausted, "1"},
		{store.ErrRetriesExhausted, problem.RetryExhausted, "1"},
		{store.ErrPoolTimeout, problem.RetryExhausted, "1"},
		{store.ErrKeyInProgress, problem.IdempotencyKeyInProgress, ""},
		{store.ErrKeyReused, problem.IdempotencyKeyReused, ""},
		{errors.New("boom"), problem.Internal, ""},
	} {
		w := httptest.NewRecorder()
		h.writeOutcome(w, httptest.NewRequest(http.MethodPost, "/v1/entries", nil), "test", store.Response{}, fmt.Errorf("wrapped: %w", tc.err))
		if !strings.Contains(w.Body.String(), tc.want.Type()+`"`) || w.Code != tc.want.Status || w.Header().Get("Retry-After") != tc.retryAfter {
			t.Errorf("%v: %d %v %s", tc.err, w.Code, w.Header(), w.Body)
		}
	}
}

// The contract's table of kinds and statuses.
func TestEntryStatus(t *testing.T) {
	later := ledger.EntryID{1}
	for _, tc := range []struct {
		entry        ledger.Entry
		resolvedKind ledger.Kind
		want         string
	}{
		{ledger.Entry{Kind: ledger.KindPost}, "", "posted"},
		{ledger.Entry{Kind: ledger.KindPost, ReversedBy: later}, "", "reversed"},
		{ledger.Entry{Kind: ledger.KindPending}, "", "pending"},
		{ledger.Entry{Kind: ledger.KindPending, ResolvedBy: later}, ledger.KindCommit, "committed"},
		{ledger.Entry{Kind: ledger.KindPending, ResolvedBy: later}, ledger.KindVoid, "voided"},
		{ledger.Entry{Kind: ledger.KindCommit}, "", "posted"},
		{ledger.Entry{Kind: ledger.KindCommit, ReversedBy: later}, "", "reversed"},
		{ledger.Entry{Kind: ledger.KindVoid}, "", "void"},
	} {
		if got := toEntryResponse(store.Entry{Entry: tc.entry, ResolvedKind: tc.resolvedKind}).Status; got != tc.want {
			t.Errorf("%s resolved by %q, reversed %v: status = %q, want %q",
				tc.entry.Kind, tc.resolvedKind, !tc.entry.ReversedBy.IsZero(), got, tc.want)
		}
	}
}

// The hash is stored for 7 days. If this value changes, retries that span
// the deployment get idempotency-key-reused.
func TestRequestHash(t *testing.T) {
	var req createEntryRequest
	err := json.Unmarshal([]byte(`{"ledger_id":"0193F2A0-7C1E-7A00-8000-000000000001","mode":"post","effective_date":"2026-12-18",
		"external_ref":{"system":"munshi","id":"inv-0042"},"lines":[
		{"account_code":"1200","direction":"debit","amount_minor":"100"},
		{"account_id":"0193F2A0-0000-7000-8000-00000002100A","direction":"credit","amount_minor":"100"}]}`), &req)
	if err != nil {
		t.Fatal(err)
	}
	if _, errs := req.validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/entries", nil)
	got, err := idempotency(r, uuid.New(), req)
	if err != nil {
		t.Fatal(err)
	}
	const want = "6c5dee11c056ae8768cda7e1ccee33b277005dfa18e3bd55add04c2857cb8815"
	if fmt.Sprintf("%x", got.Hash) != want {
		t.Errorf("hash = %x, want %s", got.Hash, want)
	}
}
