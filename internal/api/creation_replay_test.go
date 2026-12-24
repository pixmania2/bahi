package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/testdb"
)

// Idempotent replay of POST /v1/assets, /v1/ledgers and /v1/accounts. They use
// the same protocol as entries (ADR-0003), so these tests cover what is their
// own: the canonical request, and which answers are remembered.

// send is client.call with a chosen idempotency key.
func (c client) send(key, path, body string) *http.Response {
	c.t.Helper()
	return resend(func() *http.Response {
		return do(c.t, c.srv, http.MethodPost, path, body, map[string]string{
			"Authorization": "Bearer " + c.tenant.String() + "/" + c.scopes, "Idempotency-Key": key,
		})
	})
}

// chartRows counts the tenant's assets, ledgers, accounts and balance rows.
func (c client) chartRows() [4]int {
	c.t.Helper()
	var n [4]int
	for i, table := range []string{"assets", "ledgers", "accounts", "account_balances"} {
		n[i] = count(c.t, `select count(*) from `+table+` where tenant_id = $1`, c.tenant)
	}
	return n
}

func TestCreationReplay(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l := c.newLedger("Books", "").Ledger.ID
	account := func(name, flags string) string {
		return `{"code":"1000","name":"` + name + `","type":"asset","asset":"INR"` + flags + `}`
	}
	const both = `,"flags":["SYSTEM_ONLY","CREDITS_MUST_NOT_EXCEED_DEBITS"]`

	for _, tc := range []struct{ name, path, body, same, different string }{
		{
			"asset", "/v1/assets",
			`{"code":"USD","kind":"currency","scale":2}`,
			`{ "scale":2, "kind":"currency", "code":"USD" }`,
			`{"code":"EUR","kind":"currency","scale":2}`,
		},
		{
			"ledger", "/v1/ledgers",
			`{"name":"Plain"}`,
			`{"template":null,"name":"Plain"}`,
			`{"name":"Plain","template":"in-smb-trading"}`,
		},
		{
			"ledger-from-template", "/v1/ledgers",
			`{"name":"Shop","template":"in-smb-trading"}`,
			`{"template":"in-smb-trading","name":"Shop"}`,
			`{"name":"Shop 2","template":"in-smb-trading"}`,
		},
		{
			"accounts", "/v1/accounts",
			accountsBody(l, account("Cash", both), acct("1001")),
			// The id in upper case, the flags in another order, no flags as [].
			accountsBody(uuid.Nil, account("Cash", `,"flags":["CREDITS_MUST_NOT_EXCEED_DEBITS","SYSTEM_ONLY"]`),
				strings.Replace(acct("1001"), `}`, `,"flags":[]}`, 1)),
			accountsBody(l, account("Bank", both), acct("1001")),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.t = t
			same := strings.Replace(tc.same, uuid.Nil.String(), strings.ToUpper(l.String()), 1)
			first := c.send(tc.name, tc.path, tc.body)
			text := bodyText(t, first)
			if first.StatusCode != http.StatusCreated || isReplay(first) {
				t.Fatalf("first: %d (replayed %v) %s", first.StatusCode, isReplay(first), text)
			}
			rows := c.chartRows()

			for _, body := range []string{tc.body, same} {
				resp := c.send(tc.name, tc.path, body)
				if got := bodyText(t, resp); resp.StatusCode != http.StatusCreated || !isReplay(resp) || got != text {
					t.Errorf("replay of %s: %d (replayed %v): %s\nwant %s", body, resp.StatusCode, isReplay(resp), got, text)
				}
			}
			checkProblem(t, c.send(tc.name, tc.path, tc.different), problem.IdempotencyKeyReused)
			if got := c.chartRows(); got != rows {
				t.Errorf("rows went from %v to %v, want no change", rows, got)
			}

			// A new key is a new request, and what it asks for is taken.
			checkProblem(t, c.send(tc.name+"-again", tc.path, tc.body), problem.DuplicateCode)
		})
	}

	c.t = t
	// The path is part of the request: a key belongs to one route.
	checkProblem(t, c.send("asset", "/v1/ledgers", `{"name":"Other"}`), problem.IdempotencyKeyReused)
	// Keys belong to a tenant.
	if resp := c.other().send("ledger", "/v1/ledgers", `{"name":"Plain"}`); resp.StatusCode != http.StatusCreated || isReplay(resp) {
		t.Errorf("another tenant with the same key: %d (replayed %v)", resp.StatusCode, isReplay(resp))
	}
}

// A duplicate is a business failure: remembered, with nothing left behind.
func TestCreationFailuresAreRemembered(t *testing.T) {
	c := newChartClient(t)
	c.registerINR()
	l := c.newLedger("Books", "").Ledger.ID
	c.send("setup", "/v1/accounts", accountsBody(l, acct("1000")))
	rows := c.chartRows()

	for path, body := range map[string]string{
		"/v1/assets":   `{"code":"INR","kind":"currency","scale":2}`,
		"/v1/ledgers":  `{"name":"Books","template":"in-smb-trading"}`,
		"/v1/accounts": accountsBody(l, acct("0999"), acct("1000")),
	} {
		t.Run(path, func(t *testing.T) {
			first, again := c.send(path, path, body), c.send(path, path, body)
			if isReplay(first) || !isReplay(again) {
				t.Errorf("replayed = %v then %v, want false then true", isReplay(first), isReplay(again))
			}
			got, replay := checkProblem(t, first, problem.DuplicateCode), checkProblem(t, again, problem.DuplicateCode)
			if toJSON(t, got) != toJSON(t, replay) {
				t.Errorf("replay = %v, want %v", replay, got)
			}
		})
	}
	if got := c.chartRows(); got != rows {
		t.Errorf("rows went from %v to %v, want no change", rows, got)
	}
}

// 400 and 404 leave the key unused, also when only the database could tell
// that the request is wrong. The same key works once the cause is gone.
func TestCreationRejectionsAreNotRemembered(t *testing.T) {
	c := newChartClient(t)
	l := c.newLedger("Books", "").Ledger.ID
	body := accountsBody(l, acct("1000"))

	wantPointers(t, c.send("k", "/v1/accounts", body), "/accounts/0/asset") // INR is not registered
	checkProblem(t, c.send("k", "/v1/accounts", accountsBody(uuid.New(), acct("1000"))), problem.NotFound)
	c.registerINR()
	if resp := c.send("k", "/v1/accounts", body); resp.StatusCode != http.StatusCreated || isReplay(resp) {
		t.Errorf("after registering the asset: %d (replayed %v)", resp.StatusCode, isReplay(resp))
	}

	m := newChartClient(t)
	plantAsset(t, m.tenant, "INR", "security", 0)
	wantPointers(t, m.send("k", "/v1/ledgers", `{"name":"L","template":"in-smb-trading"}`), "/template")
	if resp := m.send("k", "/v1/ledgers", `{"name":"L"}`); resp.StatusCode != http.StatusCreated {
		t.Errorf("the key is not free after a 400: %d", resp.StatusCode)
	}
}

// Ten copies of one request at once create one ledger with its accounts.
// Each copy gets the same ledger, or is told that the first is in progress.
func TestConcurrentCreationSameKey(t *testing.T) {
	c := newChartClient(t)
	statuses := concurrently(10, func(int) int {
		return postStatusKey(c, "same", "/v1/ledgers", `{"name":"Shop","template":"in-smb-trading"}`)
	})
	if statuses[http.StatusCreated] == 0 || statuses[http.StatusCreated]+statuses[http.StatusConflict] != 10 {
		t.Errorf("statuses = %v, want only 201 and 409", statuses)
	}
	if got, want := c.chartRows(), [4]int{1, 1, 19, 19}; got != want {
		t.Errorf("assets, ledgers, accounts, balance rows = %v, want %v", got, want)
	}
	if resp := c.send("same", "/v1/ledgers", `{"name":"Shop","template":"in-smb-trading"}`); resp.StatusCode != http.StatusCreated || !isReplay(resp) {
		t.Errorf("afterwards: %d (replayed %v), want a replayed 201", resp.StatusCode, isReplay(resp))
	}
}

// Like TestRequestHash: if one of these values changes, retries that span the
// deployment get idempotency-key-reused.
func TestCreationRequestHash(t *testing.T) {
	hash := func(path string, req any) string {
		t.Helper()
		m, err := idempotency(httptest.NewRequest(http.MethodPost, path, nil), testdb.NewTenant(t), req)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", m.Hash)
	}
	parse := func(body string, into any) {
		t.Helper()
		if err := json.Unmarshal([]byte(body), into); err != nil {
			t.Fatal(err)
		}
	}
	var (
		asset    createAssetRequest
		ledger   createLedgerRequest
		accounts createAccountsRequest
	)
	parse(`{"code":"INR","kind":"currency","scale":2}`, &asset)
	parse(`{"name":"Books","template":"in-smb-trading"}`, &ledger)
	parse(accountsBody(uuid.MustParse("0193f2a0-7c1e-7a00-8000-000000000001"),
		`{"code":"1000","name":"Cash","type":"asset","asset":"INR","flags":["SYSTEM_ONLY","DEBITS_MUST_NOT_EXCEED_CREDITS"]}`,
		acct("1001")), &accounts)
	if _, _, errs := accounts.validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, tc := range []struct{ got, want string }{
		{hash("/v1/assets", asset), "a57437ccccbe0b5bc8d0913f31095ba3887b83539e4e0c359015f7a44d11b86e"},
		{hash("/v1/ledgers", ledger), "93c7e37494ccabf54c6556af83217521cc29a023cfb9c88fcee5827487ebfc00"},
		{hash("/v1/accounts", accounts), "df97a13f906625a81886ecf706a32cedf787cec434cf8bc27ceafb35f55bfd03"},
	} {
		if tc.got != tc.want {
			t.Errorf("hash = %s, want %s", tc.got, tc.want)
		}
	}
}
