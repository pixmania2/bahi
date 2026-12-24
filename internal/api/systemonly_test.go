package api

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/testdb"
)

// M2-13 acceptance tests: only a key with ledger:system moves a SYSTEM_ONLY
// account. The Y ids are the rules of docs/specs/M2-13-system-only.md.

// newSystemBooks returns books with one more account, 2310, that is
// SYSTEM_ONLY, for two keys of the same tenant: clerk has ledger:read and
// ledger:write, producer has ledger:system too. That clerk, without the scope,
// can create the account is rule Y9.
func newSystemBooks(t *testing.T) (clerk, producer books) {
	t.Helper()
	clerk = newBooks(t)
	created := ok[createAccountsResponse](clerk.client, http.MethodPost, "/v1/accounts", accountsBody(clerk.ledger,
		`{"code":"2310","name":"Output CGST","type":"liability","asset":"INR","flags":["SYSTEM_ONLY"]}`), http.StatusCreated)
	clerk.accounts["2310"] = created.Accounts[0].ID.String()
	producer = clerk
	producer.scopes += ",ledger:system"
	return clerk, producer
}

// wantSystemOnly checks the 403 and its members (Y5).
func (b books) wantSystemOnly(resp *http.Response, line int) {
	b.t.Helper()
	got := checkProblem(b.t, resp, problem.Forbidden)
	if got["account_id"] != b.accounts["2310"] || got["line_no"] != float64(line) {
		b.t.Errorf("account_id %v, line_no %v, want %s, %d", got["account_id"], got["line_no"], b.accounts["2310"], line)
	}
}

// Y1 to Y6 for a post and a pending entry, with the account named by code and
// by id. The producer then uses the same idempotency key.
func TestSystemOnlyPost(t *testing.T) {
	clerk, producer := newSystemBooks(t)
	byID := `{"account_id":"` + clerk.accounts["2310"] + `","direction":"credit","amount_minor":"18"}`
	posts := map[string]string{
		"by-code": clerk.body("", line("1000", "debit", 118), line("4000", "credit", 100), line("2310", "credit", 18)),
		"by-id":   clerk.body("", line("1000", "debit", 118), line("4000", "credit", 100), byID),
		"pending": clerk.body("", line("1000", "debit", 118), line("4000", "credit", 100), line("2310", "credit", 18)),
	}
	posts["pending"] = asPending(posts["pending"])
	keys, entries := clerk.rows("idempotency_keys"), 0
	for name, body := range posts {
		clerk.wantSystemOnly(clerk.post(name, body), 3)
		if n := clerk.rows("entries"); n != entries {
			t.Fatalf("%s: %d entries after the refusal, want %d", name, n, entries)
		}
		resp := producer.post(name, body)
		if isReplay(resp) {
			t.Errorf("%s: the refusal was stored under the key", name)
		}
		readEntry(t, resp, http.StatusCreated)
		entries++
	}
	if n := clerk.rows("idempotency_keys") - keys; n != len(posts) {
		t.Errorf("%d keys used, want %d", n, len(posts))
	}

	// Y4: ledger:system without ledger:write is not enough.
	onlySystem := producer
	onlySystem.scopes = "ledger:read,ledger:system"
	if got := checkProblem(t, onlySystem.post("s", posts["by-code"]), problem.Forbidden); got["line_no"] != nil {
		t.Errorf("the refusal for ledger:write names a line: %v", got)
	}
	// Control: other accounts of the same ledger are open to every key.
	clerk.mustPost("free", clerk.transfer("1000", "4000", 5))
	// Y9: reading needs only ledger:read.
	clerk.balance("2310")
}

// Y2, Y6 and Y8 for the actions on an existing entry.
func TestSystemOnlyActions(t *testing.T) {
	clerk, producer := newSystemBooks(t)
	const dated = `{"effective_date":"2026-04-02"}`
	for _, tc := range []struct{ action, body, mode string }{
		{"commit", dated, "pending"},
		{"void", "", "pending"},
		{"reverse", dated, "post"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			clerk, producer := clerk, producer
			clerk.t, producer.t = t, t
			body := producer.transfer("1000", "2310", 18)
			if tc.mode == "pending" {
				body = asPending(body)
			}
			e := producer.mustPost(tc.action, body)
			before := clerk.balance("2310")

			clerk.wantSystemOnly(clerk.act("act-"+tc.action, e.ID, tc.action, tc.body), 2)
			if after := clerk.balance("2310"); after != before {
				t.Errorf("balance after the refusal = %+v, want %+v", after, before)
			}

			resp := producer.act("act-"+tc.action, e.ID, tc.action, tc.body)
			if isReplay(resp) {
				t.Error("the refusal was stored under the key")
			}
			readEntry(t, resp, http.StatusCreated)

			// The check comes before the entry's state is looked at, so a
			// second try is still 403 for one key and 409 for the other.
			clerk.wantSystemOnly(clerk.act(uuid.NewString(), e.ID, tc.action, tc.body), 2)
			if resp := producer.act(uuid.NewString(), e.ID, tc.action, tc.body); resp.StatusCode != http.StatusConflict {
				t.Errorf("status %d, want 409", resp.StatusCode)
			}
		})
	}
}

// Y8: an entry that an ordinary key made does not carry its rights along, and
// an ordinary entry stays open to ordinary keys.
func TestSystemOnlyLeavesOtherEntriesAlone(t *testing.T) {
	clerk, _ := newSystemBooks(t)
	p := clerk.mustReserve("1000", "4000", 5)
	c := clerk.mustAct(p.ID, "commit", `{"effective_date":"2026-04-02"}`)
	clerk.mustAct(c.ID, "reverse", `{"effective_date":"2026-04-03"}`)
	clerk.mustAct(clerk.mustReserve("1000", "4000", 5).ID, "void", "")
}

// The place of the check among the other errors (spec M2-13, W2-05 E9). Every
// request breaks two rules.
func TestSystemOnlyErrorOrder(t *testing.T) {
	clerk, producer := newSystemBooks(t)
	const ref = `"external_ref":{"system":"munshi","id":"INV-1"},`
	first := producer.mustPost("first", producer.body(ref, line("1000", "debit", 5), line("2310", "credit", 5)))

	// After duplicate-external-ref.
	checkProblem(t, clerk.post("dup", clerk.body(ref, line("1000", "debit", 5), line("2310", "credit", 5))), problem.DuplicateExternalRef)
	// Before the number of lines, unknown accounts and balance.
	clerk.wantSystemOnly(clerk.post("lines", clerk.body("", line("2310", "credit", 5))), 1)
	clerk.wantSystemOnly(clerk.post("unknown", clerk.body("", line("9999", "debit", 5), line("2310", "credit", 5))), 2)
	clerk.wantSystemOnly(clerk.post("unbalanced", clerk.body("", line("1000", "debit", 6), line("2310", "credit", 5))), 2)
	// Before not-pending and not-reversible.
	clerk.wantSystemOnly(clerk.act("np", first.ID, "void", ""), 2)
	reversal := producer.mustAct(first.ID, "reverse", `{"effective_date":"2026-04-02"}`)
	clerk.wantSystemOnly(clerk.act("nr", reversal.ID, "reverse", `{"effective_date":"2026-04-02"}`), 2)

	// A replay comes earlier: it moves nothing, and keys belong to the tenant.
	resp := clerk.post("first", producer.body(ref, line("1000", "debit", 5), line("2310", "credit", 5)))
	if !isReplay(resp) {
		t.Error("the stored answer was not replayed")
	}
	readEntry(t, resp, http.StatusCreated)

	// After period-closed.
	closer := producer
	closer.scopes = "ledger:close"
	if resp := closer.call(http.MethodPost, "/v1/ledgers/"+clerk.ledger.String()+"/close", `{"closed_through":"2026-04-30"}`); resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		t.Fatalf("close: status %d", resp.StatusCode)
	}
	checkProblem(t, clerk.post("closed", clerk.transfer("1000", "2310", 5)), problem.PeriodClosed)
}

// Y7: a refused request does not wait for the balance rows, which another
// transaction holds here.
func TestSystemOnlyRefusalTakesNoLock(t *testing.T) {
	clerk, producer := newSystemBooks(t)
	posted := producer.mustPost("p", producer.transfer("1000", "2310", 5))
	pending := producer.mustReserve("1000", "2310", 5)

	tx, err := testdb.Pool(t, testdb.Owner).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `select set_config('app.tenant_id', $1, true)`, clerk.tenant.String()); err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(t.Context(), `select 1 from account_balances where tenant_id = $1 for update`, clerk.tenant)
	if err != nil || tag.RowsAffected() < 2 {
		t.Fatalf("lock balances: %v, %s", err, tag)
	}

	clerk.wantSystemOnly(clerk.post("k", clerk.transfer("1000", "2310", 5)), 2)
	for i, a := range []struct{ id, action string }{{pending.ID, "commit"}, {pending.ID, "void"}, {posted.ID, "reverse"}} {
		body := `{"effective_date":"2026-04-02"}`
		if a.action == "void" {
			body = ""
		}
		clerk.wantSystemOnly(clerk.act("a"+strconv.Itoa(i), a.id, a.action, body), 2)
	}
}
