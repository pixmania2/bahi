package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W2-03: assets, ledgers and accounts through the real handler and store
// against PostgreSQL. Only authentication is faked (it has its own tests).

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// chartAuth reads the principal from "Bearer <tenant id>/<scopes>".
type chartAuth struct{}

func (chartAuth) Authenticate(_ context.Context, r *http.Request) (auth.Principal, error) {
	cred, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	tenant, scopes, ok := strings.Cut(cred, "/")
	if !ok {
		return auth.Principal{}, &auth.UnauthenticatedError{Reason: auth.ReasonMissing}
	}
	return auth.Principal{TenantID: tenant, Subject: "apikey:test", Scopes: strings.Split(scopes, ",")}, nil
}

// client calls the API as one tenant.
type client struct {
	t      *testing.T
	srv    *httptest.Server
	tenant uuid.UUID
	scopes string
}

// newChartClient returns a client for a fresh tenant with read and write
// scopes.
func newChartClient(t *testing.T) client {
	t.Helper()
	srv := newChartServer(t, slog.New(slog.DiscardHandler))
	return client{t: t, srv: srv, tenant: testdb.NewTenant(t), scopes: "ledger:read,ledger:write"}
}

// newChartServer serves the business routes and logs to log.
func newChartServer(t *testing.T, log *slog.Logger) *httptest.Server {
	t.Helper()
	st, err := store.New(testdb.Pool(t, testdb.App), store.Config{Strategy: store.Strategy(os.Getenv("BAHI_CONCURRENCY_STRATEGY"))})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewHandler(Config{
		Logger: log, Auth: chartAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: Routes(st, log),
	}))
	t.Cleanup(srv.Close)
	return srv
}

// other returns a client for a second tenant on the same server.
func (c client) other() client {
	c.tenant = testdb.NewTenant(c.t)
	return c
}

func (c client) call(method, path, body string) *http.Response {
	c.t.Helper()
	return do(c.t, c.srv, method, path, body, map[string]string{
		"Authorization":   "Bearer " + c.tenant.String() + "/" + c.scopes,
		"Idempotency-Key": uuid.NewString(),
	})
}

// ok calls the API, requires the status, and decodes the body into T. It
// refuses members T does not declare, so the response types here double as
// a check of the contract's field names.
func ok[T any](c client, method, path, body string, status int) T {
	c.t.Helper()
	resp := c.call(method, path, body)
	var out T
	if resp.StatusCode != status {
		var p map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&p)
		c.t.Fatalf("%s %s: status %d, want %d: %v", method, path, resp.StatusCode, status, p)
	}
	dec := json.NewDecoder(resp.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// wantPointers requires a validation-failed response whose errors point at
// exactly these places.
func wantPointers(t *testing.T, resp *http.Response, want ...string) {
	t.Helper()
	body := checkProblem(t, resp, problem.ValidationFailed)
	var got []string
	errs, _ := body["errors"].([]any)
	for _, e := range errs {
		got = append(got, e.(map[string]any)["pointer"].(string))
	}
	if !slices.Equal(got, want) {
		t.Errorf("pointers = %q, want %q (%v)", got, want, body["errors"])
	}
}

func (c client) newLedger(name, template string) createLedgerResponse {
	c.t.Helper()
	body := map[string]string{"name": name}
	if template != "" {
		body["template"] = template
	}
	b, _ := json.Marshal(body)
	return ok[createLedgerResponse](c, http.MethodPost, "/v1/ledgers", string(b), http.StatusCreated)
}

func (c client) registerINR() {
	c.t.Helper()
	ok[assetResponse](c, http.MethodPost, "/v1/assets", `{"code":"INR","kind":"currency","scale":2}`, http.StatusCreated)
}

// count runs a count query as bahi_verify, which sees every tenant.
func count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := testdb.Pool(t, testdb.Verify).QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// plantAsset inserts an asset row directly, past the API's checks.
func plantAsset(t *testing.T, tenant uuid.UUID, code, kind string, scale int) {
	t.Helper()
	ctx := context.Background()
	tx, err := testdb.Pool(t, testdb.Owner).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after Commit
	if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, tenant.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into assets (tenant_id, code, kind, scale) values ($1, $2, $3, $4)`,
		tenant, code, kind, scale); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func accountsBody(ledgerID uuid.UUID, accounts ...string) string {
	return `{"ledger_id":"` + ledgerID.String() + `","accounts":[` + strings.Join(accounts, ",") + `]}`
}

func acct(code string) string {
	return `{"code":"` + code + `","name":"Test","type":"asset","asset":"INR"}`
}

func TestCreateAsset(t *testing.T) {
	c := newChartClient(t)
	a := ok[assetResponse](c, http.MethodPost, "/v1/assets", `{"code":"INE000X01010","kind":"security","scale":0}`, http.StatusCreated)
	if a.Code != "INE000X01010" || a.Kind != "security" || a.Scale != 0 || a.CreatedAt.Location() != time.UTC {
		t.Errorf("asset = %+v", a)
	}
	checkProblem(t, c.call(http.MethodPost, "/v1/assets", `{"code":"INE000X01010","kind":"security","scale":0}`), problem.DuplicateCode)
	// Another tenant can register the same code.
	ok[assetResponse](c.other(), http.MethodPost, "/v1/assets", `{"code":"INE000X01010","kind":"security","scale":0}`, http.StatusCreated)

	for body, ptr := range map[string]string{
		`{"code":"INR","kind":"currency","scale":3}`:   "/scale",
		`{"code":"INR","kind":"currency"}`:             "/scale", // not read as 0
		`{"code":"INR","kind":"currency","scale":300}`: "/scale",
		`{"code":"ACME","kind":"security","scale":9}`:  "/scale",
		`{"code":"XXQ","kind":"currency","scale":2}`:   "/code",
		`{"code":"inr","kind":"currency","scale":2}`:   "/code",
		`{"code":"INR","kind":"bond","scale":2}`:       "/kind",
		`{"code":"INR","kind":"security","scale":0}`:   "/code", // ADR-0008
	} {
		t.Run(body, func(t *testing.T) {
			wantPointers(t, c.call(http.MethodPost, "/v1/assets", body), ptr)
		})
	}
}

// Acceptance: a ledger from the template has 19 accounts, each with a
// zeroed balance row. INR is registered on the way, once.
func TestCreateLedgerFromTemplate(t *testing.T) {
	c := newChartClient(t)
	got := c.newLedger("Books", "in-smb-trading")
	if len(got.Accounts) != 19 {
		t.Fatalf("%d accounts, want 19", len(got.Accounts))
	}
	tmpl, _ := ledger.TemplateByName("in-smb-trading")
	for i, a := range got.Accounts {
		want := tmpl.Accounts[i]
		if a.Code != want.Code || a.Name != want.Name || a.Type != string(want.Type) || a.Asset != "INR" ||
			a.LedgerID != got.Ledger.ID || a.Closed || a.Flags == nil || len(a.Flags) != 0 {
			t.Errorf("account %d = %+v, want %+v", i, a, want)
		}
	}
	zeroed := count(t, `select count(*) from accounts a join account_balances b on b.account_id = a.id
		where a.ledger_id = $1 and b.debits_posted = 0 and b.credits_posted = 0 and b.debits_pending = 0
		  and b.credits_pending = 0 and b.version = 0 and not b.closed and not b.limit_debits and not b.limit_credits`,
		got.Ledger.ID)
	if zeroed != 19 {
		t.Errorf("%d zeroed balance rows, want 19", zeroed)
	}

	// A second template ledger finds INR already there.
	c.newLedger("Books 2", "in-smb-trading")
	if n := count(t, `select count(*) from assets where tenant_id = $1`, c.tenant); n != 1 {
		t.Errorf("%d assets, want 1", n)
	}
}

func TestCreateLedgerWithoutTemplate(t *testing.T) {
	c := newChartClient(t)
	resp := c.call(http.MethodPost, "/v1/ledgers", `{"name":"Plain"}`)
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d, err %v", resp.StatusCode, err)
	}
	if accounts, isArray := raw["accounts"].([]any); !isArray || len(accounts) != 0 {
		t.Errorf("accounts = %v, want []", raw["accounts"])
	}
	// The contract requires closed_through to be present, and null here.
	if v, present := raw["ledger"].(map[string]any)["closed_through"]; !present || v != nil {
		t.Errorf("closed_through = %v (present %v), want null", v, present)
	}
	if n := count(t, `select count(*) from assets where tenant_id = $1`, c.tenant); n != 0 {
		t.Errorf("%d assets registered without a template", n)
	}
}

func TestCreateLedgerRejects(t *testing.T) {
	c := newChartClient(t)
	post := func(body string) *http.Response { return c.call(http.MethodPost, "/v1/ledgers", body) }

	// Acceptance: an unknown template names `template`.
	wantPointers(t, post(`{"name":"L","template":"no-such-chart"}`), "/template")
	wantPointers(t, post(`{"name":"L","template":""}`), "/template")
	wantPointers(t, post(`{}`), "/name")
	wantPointers(t, post(`{"name":"`+strings.Repeat("x", 101)+`"}`), "/name")
	wantPointers(t, post(`{"name":"a\u0000b"}`), "/name")
	wantPointers(t, post(`{"name":"L","tenant_id":"x"}`), "/tenant_id") // threat T4

	// 100 characters that are 300 bytes: the limit counts characters.
	c.newLedger(strings.Repeat("क", 100), "")

	c.newLedger("Taken", "")
	checkProblem(t, post(`{"name":"Taken"}`), problem.DuplicateCode)
	c.other().newLedger("Taken", "")
}

// If INR is somehow stored as something else, the template cannot be
// applied, and nothing of the ledger is left behind. The API refuses to
// register such an asset, so the row is planted with SQL as bahi_owner.
func TestTemplateAssetMismatch(t *testing.T) {
	c := newChartClient(t)
	plantAsset(t, c.tenant, "INR", "security", 0)
	wantPointers(t, c.call(http.MethodPost, "/v1/ledgers", `{"name":"L","template":"in-smb-trading"}`), "/template")
	if n := count(t, `select count(*) from ledgers where tenant_id = $1`, c.tenant); n != 0 {
		t.Errorf("%d ledgers left after a failed template, want 0", n)
	}
}

func TestCreateAccounts(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l := c.newLedger("Books", "").Ledger.ID

	got := ok[createAccountsResponse](c, http.MethodPost, "/v1/accounts", accountsBody(l,
		`{"code":"2100:sup-x","name":"Supplier X","type":"liability","asset":"INR","flags":["SYSTEM_ONLY","DEBITS_MUST_NOT_EXCEED_CREDITS"]}`,
		`{"code":"1000","name":"Cash","type":"asset","asset":"INR","flags":["CREDITS_MUST_NOT_EXCEED_DEBITS"]}`,
		acct("0001"),
	), http.StatusCreated).Accounts

	// Request order, not code order; flags in a fixed order.
	if len(got) != 3 || got[0].Code != "2100:sup-x" || got[1].Code != "1000" || got[2].Code != "0001" {
		t.Fatalf("accounts = %+v", got)
	}
	if !slices.Equal(got[0].Flags, []string{"DEBITS_MUST_NOT_EXCEED_CREDITS", "SYSTEM_ONLY"}) {
		t.Errorf("flags = %v", got[0].Flags)
	}

	// The balance rows carry the limit flags.
	for i, want := range [][2]bool{{true, false}, {false, true}, {false, false}} {
		n := count(t, `select count(*) from account_balances where account_id = $1 and limit_debits = $2 and limit_credits = $3`,
			got[i].ID, want[0], want[1])
		if n != 1 {
			t.Errorf("account %s: limit copies are not %v", got[i].Code, want)
		}
	}

	// GET returns what POST returned.
	read := ok[accountResponse](c, http.MethodGet, "/v1/accounts/"+got[0].ID.String(), "", http.StatusOK)
	if fmt.Sprint(read) != fmt.Sprint(got[0]) {
		t.Errorf("GET = %+v, POST = %+v", read, got[0])
	}
}

// Acceptance: a duplicate code in one ledger is 409; the same code in
// another ledger is fine.
func TestDuplicateAccountCode(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l1, l2 := c.newLedger("One", "").Ledger.ID, c.newLedger("Two", "").Ledger.ID
	create := func(l uuid.UUID, codes ...string) *http.Response {
		var accounts []string
		for _, code := range codes {
			accounts = append(accounts, acct(code))
		}
		return c.call(http.MethodPost, "/v1/accounts", accountsBody(l, accounts...))
	}

	if resp := create(l1, "1000", "1001"); resp.StatusCode != http.StatusCreated {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	body := checkProblem(t, create(l1, "3000", "1001", "1000"), problem.DuplicateCode)
	if d := body["detail"].(string); !strings.Contains(d, "1001, 1000") || strings.Contains(d, "3000") {
		t.Errorf("detail = %q, want it to name 1001 and 1000 only", d)
	}
	if n := count(t, `select count(*) from accounts where ledger_id = $1`, l1); n != 2 {
		t.Errorf("%d accounts after the 409, want 2 (3000 must be rolled back)", n)
	}
	if resp := create(l2, "1000"); resp.StatusCode != http.StatusCreated {
		t.Errorf("same code in another ledger: %d", resp.StatusCode)
	}
	// The same code twice in one request can never succeed: 400, not 409.
	wantPointers(t, create(l2, "7000", "7000"), "/accounts/1/code")
}

func TestCreateAccountsRejects(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l := c.newLedger("Books", "").Ledger.ID
	post := func(body string) *http.Response { return c.call(http.MethodPost, "/v1/accounts", body) }

	t.Run("unregistered asset names asset", func(t *testing.T) {
		usd := strings.Replace(acct("2"), "INR", "USD", 1)
		wantPointers(t, post(accountsBody(l, acct("1"), usd)), "/accounts/1/asset")
	})
	t.Run("one bad account of three", func(t *testing.T) {
		wantPointers(t, post(accountsBody(l, acct("1"), acct("bad code"), acct("3"))), "/accounts/1/code")
	})
	t.Run("every problem is listed", func(t *testing.T) {
		wantPointers(t, post(accountsBody(l,
			`{"code":"1","name":"","type":"foo","asset":"inr","flags":["NOPE","SYSTEM_ONLY","SYSTEM_ONLY"]}`)),
			"/accounts/0/flags/0", "/accounts/0/flags/2", "/accounts/0/name", "/accounts/0/type", "/accounts/0/asset")
	})
	t.Run("errors are capped", func(t *testing.T) {
		resp := post(accountsBody(l, slices.Repeat([]string{`{}`}, 100)...))
		if errs := checkProblem(t, resp, problem.ValidationFailed)["errors"].([]any); len(errs) != decode.MaxErrors {
			t.Errorf("%d errors, want %d", len(errs), decode.MaxErrors)
		}
	})
	t.Run("no accounts", func(t *testing.T) { wantPointers(t, post(accountsBody(l)), "/accounts") })
	t.Run("ledger id is not a UUID", func(t *testing.T) {
		wantPointers(t, post(`{"ledger_id":"abc","accounts":[`+acct("1")+`]}`), "/ledger_id")
	})
	t.Run("unknown ledger", func(t *testing.T) {
		checkProblem(t, post(accountsBody(uuid.New(), acct("1"))), problem.NotFound)
	})

	// Acceptance: none of the above created anything.
	if n := count(t, `select count(*) from accounts where ledger_id = $1`, l); n != 0 {
		t.Errorf("%d accounts created by rejected requests, want 0", n)
	}
}

// Acceptance: 1,000 accounts are accepted and 1,001 are not.
func TestAccountBatchLimit(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l := c.newLedger("Books", "").Ledger.ID
	accounts := make([]string, 1001)
	for i := range accounts {
		accounts[i] = acct(fmt.Sprintf("a-%d", i))
	}
	wantPointers(t, c.call(http.MethodPost, "/v1/accounts", accountsBody(l, accounts...)), "/accounts")
	got := ok[createAccountsResponse](c, http.MethodPost, "/v1/accounts", accountsBody(l, accounts[:1000]...), http.StatusCreated)
	if len(got.Accounts) != 1000 || got.Accounts[999].Code != "a-999" {
		t.Errorf("%d accounts, last %+v", len(got.Accounts), got.Accounts[len(got.Accounts)-1])
	}
	if n := count(t, `select count(*) from account_balances b join accounts a on a.id = b.account_id where a.ledger_id = $1`, l); n != 1000 {
		t.Errorf("%d balance rows, want 1000", n)
	}
}

// Acceptance: another tenant's ids answer exactly like unknown ids.
func TestOtherTenantIsNotFound(t *testing.T) {
	b := newChartClient(t)
	theirs := b.newLedger("Theirs", "in-smb-trading")
	a := b.other()
	a.registerINR()

	detail := func(resp *http.Response) string {
		t.Helper()
		return checkProblem(t, resp, problem.NotFound)["detail"].(string)
	}
	ledgerID, accountID := theirs.Ledger.ID.String(), theirs.Accounts[0].ID.String()
	unknown := uuid.NewString()
	for _, pair := range [][2]*http.Response{
		{a.call("GET", "/v1/ledgers/"+ledgerID, ""), a.call("GET", "/v1/ledgers/"+unknown, "")},
		{a.call("GET", "/v1/accounts/"+accountID, ""), a.call("GET", "/v1/accounts/"+unknown, "")},
		{
			a.call("POST", "/v1/accounts", accountsBody(theirs.Ledger.ID, acct("9"))),
			a.call("POST", "/v1/accounts", accountsBody(uuid.MustParse(unknown), acct("9"))),
		},
	} {
		if foreign, missing := detail(pair[0]), detail(pair[1]); foreign != missing {
			t.Errorf("foreign id: %q, unknown id: %q", foreign, missing)
		}
	}
	checkProblem(t, a.call("GET", "/v1/ledgers/not-a-uuid", ""), problem.NotFound)

	// Control: the owner can read them.
	if got := ok[ledgerResponse](b, "GET", "/v1/ledgers/"+ledgerID, "", 200); got.ID != theirs.Ledger.ID || got.Name != "Theirs" {
		t.Errorf("ledger = %+v", got)
	}
	ok[accountResponse](b, "GET", "/v1/accounts/"+accountID, "", 200)
}

// The POSTs need ledger:write and the GETs need ledger:read; neither scope
// implies the other.
func TestChartScopes(t *testing.T) {
	c := newChartClient(t)
	id := uuid.NewString()
	reader, writer := c, c
	reader.scopes, writer.scopes = "ledger:read,ledger:close,ledger:system", "ledger:write,ledger:close,ledger:system"
	for _, path := range []string{"/v1/assets", "/v1/ledgers", "/v1/accounts"} {
		checkProblem(t, reader.call("POST", path, `{}`), problem.Forbidden)
	}
	for _, path := range []string{"/v1/ledgers/" + id, "/v1/accounts/" + id} {
		checkProblem(t, writer.call("GET", path, ""), problem.Forbidden)
	}
}

// Concurrent requests for overlapping codes, in opposite orders: exactly
// one wins, the rest get 409, and none deadlocks (a deadlock would be 500).
func TestConcurrentOverlappingBatches(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l := c.newLedger("Books", "").Ledger.ID
	var accounts []string
	for i := range 200 {
		accounts = append(accounts, acct(fmt.Sprintf("c-%03d", i)))
	}
	forward := accountsBody(l, accounts...)
	slices.Reverse(accounts)
	backward := accountsBody(l, accounts...)

	statuses := concurrently(10, func(i int) int {
		return postStatus(c, "/v1/accounts", []string{forward, backward}[i%2])
	})
	if statuses[http.StatusCreated] != 1 || statuses[http.StatusConflict] != 9 {
		t.Errorf("statuses = %v, want one 201 and nine 409", statuses)
	}
	if n := count(t, `select count(*) from accounts where ledger_id = $1`, l); n != 200 {
		t.Errorf("%d accounts, want 200", n)
	}
}

// Template ledgers created at the same time all find or register INR.
func TestConcurrentTemplateLedgers(t *testing.T) {
	c := newChartClient(t)
	statuses := concurrently(8, func(i int) int {
		return postStatus(c, "/v1/ledgers", fmt.Sprintf(`{"name":"L%d","template":"in-smb-trading"}`, i))
	})
	if statuses[http.StatusCreated] != 8 {
		t.Errorf("statuses = %v, want eight 201", statuses)
	}
}

// concurrently runs fn n times at once and counts the results.
func concurrently(n int, fn func(i int) int) map[int]int {
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		out = map[int]int{}
	)
	for i := range n {
		wg.Go(func() {
			s := fn(i)
			mu.Lock()
			defer mu.Unlock()
			out[s]++
		})
	}
	wg.Wait()
	return out
}

// postStatus is client.call for goroutines, where t.Fatal is not allowed.
// It returns 0 if the request could not be made.
func postStatus(c client, path, body string) int {
	return postStatusKey(c, uuid.NewString(), path, body)
}

// postStatusKey is postStatus with a chosen idempotency key.
func postStatusKey(c client, key, path, body string) int {
	req, err := http.NewRequest(http.MethodPost, c.srv.URL+path, strings.NewReader(body))
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+c.tenant.String()+"/"+c.scopes)
	req.Header.Set("Idempotency-Key", key)
	resp, err := c.srv.Client().Do(req)
	if err != nil {
		return 0
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
