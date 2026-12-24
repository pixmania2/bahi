package property

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	"github.com/pixmania2/bahi/internal/api"
	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
	"github.com/pixmania2/bahi/internal/verify"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// TestLedgerAgainstModel sends random sequences of requests to the real HTTP
// handler, store and PostgreSQL, and to the model. Every answer and every
// touched balance must agree, and `bahi verify` must find nothing at the end.
//
// The README says how to replay a failure and how to run more sequences.
func TestLedgerAgainstModel(t *testing.T) {
	srv := newServer(t)
	seen := map[string]int{}
	// Shows which answers the sequences reached; an answer missing here was not
	// tested. Map keys print in sorted order.
	defer func() { t.Logf("requests by answer: %v", seen) }()
	rapid.Check(t, func(rt *rapid.T) {
		m := newMachine(t, rt, srv)
		m.seen = seen
		// Repeat picks an action by name, all equally often. An action listed
		// twice is picked twice as often.
		rt.Repeat(map[string]func(*rapid.T){
			"create account": m.do(m.drawAccount),
			"post":           m.do(m.drawPost),
			"post again":     m.do(m.drawPost),
			"pending":        m.do(m.drawPending),
			"commit":         m.do(m.drawCommit),
			"void":           m.do(m.drawVoid),
			"reverse":        m.do(m.drawReverse),
			"close":          m.do(m.drawClose),
			"retry":          m.retry,
			"reuse key":      m.reuseKey,
			"malformed":      m.malformed,
		})
		m.finish(rt)
	})
}

// tenantAuth trusts the tenant id in "Bearer <tenant id>". Authentication and
// scopes have their own tests.
type tenantAuth struct{}

func (tenantAuth) Authenticate(_ context.Context, r *http.Request) (auth.Principal, error) {
	tenant := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return auth.Principal{TenantID: tenant, Subject: "apikey:test", Scopes: []string{"ledger:read", "ledger:write", "ledger:close"}}, nil
}

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, err := store.New(testdb.Pool(t, testdb.App), store.Config{Strategy: store.Strategy(os.Getenv("BAHI_CONCURRENCY_STRATEGY"))})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	srv := httptest.NewServer(api.NewHandler(api.Config{
		Logger: log, Auth: tenantAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: api.Routes(st, log),
	}))
	t.Cleanup(srv.Close)
	return srv
}

// machine drives one sequence in a tenant of its own.
type machine struct {
	outer  *testing.T
	srv    *httptest.Server
	tenant uuid.UUID
	model  *Model

	main, side *Ledger                   // most requests go to main
	sent       []Request                 // entry and close requests, for retries (E8)
	stored     map[string]map[string]any // the first decided answer by key
	keys       int
	seen       map[string]int
	names      []string // pairs of id and readable name, for the log
}

// newMachine creates the tenant, its assets, two ledgers and a few accounts.
func newMachine(outer *testing.T, t *rapid.T, srv *httptest.Server) *machine {
	m := &machine{
		seen: map[string]int{}, outer: outer, srv: srv, tenant: testdb.NewTenant(outer), model: NewModel(),
		stored: map[string]map[string]any{},
	}
	for _, body := range []string{
		`{"code":"INR","kind":"currency","scale":2}`,
		`{"code":"SHARE","kind":"security","scale":0}`,
	} {
		m.mustCreate(t, "/v1/assets", body)
	}
	m.model.Assets["INR"], m.model.Assets["SHARE"] = true, true
	m.main, m.side = m.newLedger(t, "main"), m.newLedger(t, "side")

	// Two free accounts and one of each limit, so that entries of every kind
	// are possible from the first step. The machine adds random ones.
	free, limitDebits, limitCredits := []string{}, []string{"DEBITS_MUST_NOT_EXCEED_CREDITS"}, []string{"CREDITS_MUST_NOT_EXCEED_DEBITS"}
	m.run(t, Request{Op: CreateAccount, Key: m.newKey(), Body: Body{LedgerID: m.main.ID, Accounts: []NewAccount{
		{Code: "bank", Name: "bank", Type: "asset", Asset: "INR", Flags: free},
		{Code: "sales", Name: "sales", Type: "income", Asset: "INR", Flags: free},
		{Code: "wallet", Name: "wallet", Type: "liability", Asset: "INR", Flags: limitDebits},
		{Code: "cash", Name: "cash", Type: "asset", Asset: "INR", Flags: limitCredits},
	}}})
	m.run(t, Request{Op: CreateAccount, Key: m.newKey(), Body: Body{LedgerID: m.side.ID, Accounts: []NewAccount{
		{Code: "bank", Name: "bank", Type: "asset", Asset: "INR", Flags: free},
		{Code: "sales", Name: "sales", Type: "income", Asset: "INR", Flags: free},
	}}})
	return m
}

func (m *machine) newLedger(t *rapid.T, name string) *Ledger {
	body := m.mustCreate(t, "/v1/ledgers", `{"name":"`+name+`"}`)
	id := body["ledger"].(map[string]any)["id"].(string)
	m.name(id, name)
	l := &Ledger{ID: id}
	m.model.Ledgers[id] = l
	return l
}

func (m *machine) newKey() string {
	m.keys++
	return "key-" + strconv.Itoa(m.keys)
}

// ---- Drawing requests ----

// do turns a drawing function into an action: draw, then send under a new key.
func (m *machine) do(draw func(*rapid.T) Request) func(*rapid.T) {
	return func(t *rapid.T) {
		r := draw(t)
		r.Key = m.newKey()
		m.run(t, r)
	}
}

// chance is true in about percent of the draws. It shrinks towards false.
func chance(t *rapid.T, percent int, label string) bool {
	return rapid.IntRange(0, 99).Draw(t, label) >= 100-percent
}

// recent is pick that shrinks towards the last element. Which one that is does
// not change when rapid drops an earlier step, so sequences shrink further.
func recent[T any](t *rapid.T, label string, from []T) T {
	return from[len(from)-1-rapid.IntRange(0, len(from)-1).Draw(t, label)]
}

func pick[T any](t *rapid.T, label string, from ...T) T {
	return from[rapid.IntRange(0, len(from)-1).Draw(t, label)]
}

// drawLedger is mostly the main ledger, sometimes the other one, rarely unknown.
func (m *machine) drawLedger(t *rapid.T) string {
	switch n := rapid.IntRange(0, 19).Draw(t, "ledger"); {
	case n == 19:
		return uuid.NewString()
	case n >= 17:
		return m.side.ID
	default:
		return m.main.ID
	}
}

func (m *machine) drawAccount(t *rapid.T) Request {
	flags := []string{}
	if chance(t, 40, "limit debits") {
		flags = append(flags, "DEBITS_MUST_NOT_EXCEED_CREDITS")
	}
	if chance(t, 30, "limit credits") {
		flags = append(flags, "CREDITS_MUST_NOT_EXCEED_DEBITS")
	}
	// The pool is small, so codes run out and duplicates follow.
	code := pick(t, "code", "a1", "a2", "a3", "a4", "bank")
	return Request{Op: CreateAccount, Body: Body{LedgerID: m.drawLedger(t), Accounts: []NewAccount{{
		Code: code, Name: code, Flags: flags,
		Type:  pick(t, "type", "asset", "liability", "equity", "income", "expense"),
		Asset: pick(t, "asset", "INR", "INR", "SHARE", "SHARE", "NOPE"),
	}}}}
}

func (m *machine) drawPost(t *rapid.T) Request    { return m.drawEntry(t, "post") }
func (m *machine) drawPending(t *rapid.T) Request { return m.drawEntry(t, "pending") }

// drawEntry builds one to three transfers, each between two accounts of one
// asset, so that the entry balances, and then sometimes breaks it.
func (m *machine) drawEntry(t *rapid.T, mode string) Request {
	ledgerID := m.drawLedger(t)
	accounts := m.main.Accounts
	if l := m.model.Ledgers[ledgerID]; l != nil {
		accounts = l.Accounts
	}
	lines := []LineInput{}
	for range rapid.IntRange(1, 3).Draw(t, "transfers") {
		debit := pick(t, "debit", accounts...)
		var same []*Account
		for _, a := range accounts {
			if a.Asset == debit.Asset {
				same = append(same, a)
			}
		}
		credit := pick(t, "credit", same...)
		amount := m.drawAmount(t, debit, credit)
		lines = append(lines, m.line(t, debit, "debit", amount), m.line(t, credit, "credit", amount))
	}
	if len(lines) > 2 {
		lines = rapid.Permutation(lines).Draw(t, "order")
	}
	switch rapid.IntRange(0, 24).Draw(t, "defect") {
	case 24: // unbalanced, or too few lines
		lines = lines[:len(lines)-1]
	case 23: // most likely unbalanced
		lines[0].Amount = "7"
	case 22:
		lines[len(lines)-1].AccountID, lines[len(lines)-1].AccountCode = "", "no-such-account"
	case 21: // an account of the other ledger
		lines[len(lines)-1].AccountID, lines[len(lines)-1].AccountCode = m.side.Accounts[0].ID, ""
	case 20:
		lines = []LineInput{}
	}

	b := Body{LedgerID: ledgerID, Mode: mode, EffectiveDate: m.drawDate(t, ledgerID), Lines: lines}
	if chance(t, 25, "has reference") {
		b.ExternalRef = &ExternalRef{pick(t, "system", "shop", "till"), pick(t, "reference", "r1", "r2", "r3")}
	}
	if chance(t, 15, "has description") {
		b.Description = "note"
	}
	return Request{Op: CreateEntry, Body: b}
}

func (m *machine) line(t *rapid.T, a *Account, direction string, amount int64) LineInput {
	l := LineInput{AccountCode: a.Code, Direction: direction, Amount: strconv.FormatInt(amount, 10)}
	if chance(t, 50, "by id") {
		l.AccountID, l.AccountCode = a.ID, ""
	}
	return l
}

// drawAmount prefers amounts where something can go wrong: 1, the exact room
// left under an account's limit or one more, and rarely values near int64.
func (m *machine) drawAmount(t *rapid.T, debit, credit *Account) int64 {
	switch n := rapid.IntRange(0, 39).Draw(t, "amount kind"); {
	case n >= 38:
		return pick[int64](t, "near max", math.MaxInt64, math.MaxInt64-1, math.MaxInt64/2, math.MaxInt64/2+1)
	case n >= 26:
		room := int64(0)
		if d := debit.Totals; debit.LimitDebits {
			room = d.CreditsPosted - d.DebitsPosted - d.DebitsPending
		} else if c := credit.Totals; credit.LimitCredits {
			room = c.DebitsPosted - c.CreditsPosted - c.CreditsPending
		}
		if n >= 34 && room < math.MaxInt64 {
			room++
		}
		return max(room, 1)
	case n >= 20:
		return 1
	default:
		return rapid.Int64Range(1, 1000).Draw(t, "small amount")
	}
}

// drawDate is close to the ledger's watermark on both sides.
func (m *machine) drawDate(t *rapid.T, ledgerID string) string {
	base := addDays(m.today(), -20)
	if l := m.model.Ledgers[ledgerID]; l != nil && l.ClosedThrough != "" {
		base = l.ClosedThrough
	}
	return addDays(base, pick(t, "days after watermark", 1, 1, 1, 2, 2, 3, 5, 30, 0, -1))
}

// drawEntryID prefers entries that satisfy wanted; the rest are any entry, or
// an id that does not exist.
func (m *machine) drawEntryID(t *rapid.T, wanted func(*Entry) bool) *Entry {
	var good, all []*Entry
	for _, l := range []*Ledger{m.main, m.side} {
		for _, e := range l.Entries {
			all = append(all, e)
			if wanted(e) {
				good = append(good, e)
			}
		}
	}
	switch n := rapid.IntRange(0, 19).Draw(t, "target kind"); {
	case len(all) == 0:
		t.Skip("no entries yet")
	case n == 19:
		return &Entry{ID: uuid.NewString(), Ledger: m.main}
	case n < 14 && len(good) > 0:
		return recent(t, "target", good)
	}
	return recent(t, "target", all)
}

func isOpen(e *Entry) bool { return e.Kind == "pending" && e.ResolvedBy == nil }

func (m *machine) drawCommit(t *rapid.T) Request {
	e := m.drawEntryID(t, isOpen)
	return Request{Op: Commit, PathID: e.ID, Body: Body{EffectiveDate: m.drawDate(t, e.Ledger.ID)}}
}

func (m *machine) drawVoid(t *rapid.T) Request {
	r := Request{Op: Void, PathID: m.drawEntryID(t, isOpen).ID}
	if chance(t, 30, "has description") {
		r.Body.Description = "released"
	}
	return r
}

func (m *machine) drawReverse(t *rapid.T) Request {
	e := m.drawEntryID(t, func(e *Entry) bool {
		return e.Status() == "posted" && e.Reverses == nil
	})
	b := Body{EffectiveDate: m.drawDate(t, e.Ledger.ID)}
	if chance(t, 30, "has description") {
		b.Description = "correction"
	}
	return Request{Op: Reverse, PathID: e.ID, Body: b}
}

func (m *machine) drawClose(t *rapid.T) Request {
	id := m.drawLedger(t)
	date := m.drawDate(t, id)
	if chance(t, 15, "around today") {
		date = addDays(m.today(), pick(t, "days after today", 0, 1, 2))
	}
	return Request{Op: Close, PathID: id, Body: Body{ClosedThrough: date}}
}

// retry sends an earlier request again, unchanged and with the same key.
func (m *machine) retry(t *rapid.T) {
	if len(m.sent) == 0 {
		t.Skip("nothing to retry")
	}
	m.run(t, recent(t, "request", m.sent))
}

// reuseKey sends a different request under a used key: a new one, or the same
// one with one field changed.
func (m *machine) reuseKey(t *rapid.T) {
	if len(m.sent) == 0 {
		t.Skip("no used key")
	}
	r := recent(t, "request", m.sent)
	key := r.Key
	switch rapid.IntRange(0, 2).Draw(t, "difference") {
	case 0:
		r.Body.Description += "x"
		if r.Op == Close { // it has no description
			r.Body = Body{ClosedThrough: addDays(m.today(), -40)}
		}
	case 1:
		if r.Op == Close || r.Op == CreateEntry {
			r = m.drawPost(t)
		} else { // the same body on another route
			r.Op = pick(t, "route", Commit, Reverse)
		}
	case 2:
		r = pick(t, "draw", m.drawPending, m.drawCommit, m.drawVoid, m.drawReverse, m.drawClose)(t)
	}
	r.Key = key
	m.run(t, r)
}

// malformed breaks the shape of a request. The key stays unused, which a later
// "reuse key" proves.
func (m *machine) malformed(t *rapid.T) {
	r := m.drawPost(t)
	r.Key = m.newKey()
	defect := rapid.IntRange(0, 8).Draw(t, "shape defect")
	if len(r.Body.Lines) == 0 { // nothing to break in a line
		defect = min(defect, 4)
	}
	switch defect {
	case 0:
		r.Key = ""
	case 1:
		r.Body.EffectiveDate = ""
	case 2:
		r.Body.EffectiveDate = "2026-02-30"
	case 3:
		r.Body.Mode = "commit"
	case 4:
		r = Request{Op: pick(t, "op", Commit, Void, Reverse, Close), Key: r.Key, PathID: "not-a-uuid"}
		switch r.Op {
		case Close:
			r.Body.ClosedThrough = "2026-04-01"
		case Commit, Reverse:
			r.Body.EffectiveDate = "2026-04-01"
		}
	case 5:
		r.Body.Lines[0].Amount = pick(t, "amount", "0", "-1", "1.5", "01", "9223372036854775808")
	case 6:
		r.Body.Lines[0].AccountID, r.Body.Lines[0].AccountCode = m.main.Accounts[0].ID, "bank"
	case 7:
		r.Body.Lines[0].AccountID, r.Body.Lines[0].AccountCode = "", ""
	case 8:
		r.Body.Lines[0].Direction = "both"
	}
	m.run(t, r)
}

// ---- Dates ----

// kolkata has no daylight saving time, so a fixed offset is enough here. The
// service must use the named zone (design §7.2).
var kolkata = time.FixedZone("IST", 5*3600+1800)

func (m *machine) today() string { return time.Now().In(kolkata).Format(time.DateOnly) }

func addDays(date string, n int) string {
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		panic(err)
	}
	return d.AddDate(0, 0, n).Format(time.DateOnly)
}

// waitOutMidnight keeps the model and the service on the same date: a request
// that could straddle midnight in Asia/Kolkata waits until it has passed.
func waitOutMidnight() {
	now := time.Now().In(kolkata)
	midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, kolkata)
	if left := midnight.Sub(now); left < 5*time.Second {
		time.Sleep(left + time.Second)
	}
}

// ---- Sending and comparing ----

// run sends r to the model and to the service and compares the two.
func (m *machine) run(t *rapid.T, r Request) {
	if r.Op == Close {
		waitOutMidnight()
	}
	m.model.Today = m.today()
	want := m.model.Do(r)
	status, header, got := m.send(t, r)
	t.Logf("%s", m.readable(fmt.Sprintf("%s key=%q path=%s %s -> %d %v", r.Op, r.Key, r.PathID, toJSON(r.Body), status, got["type"])))

	answer := cmp.Or(want.Problem, "ok")
	if want.Replayed {
		answer = "replay"
	}
	m.seen[string(r.Op)+" "+answer]++

	fail := func(reason string) {
		t.Helper()
		m.fail(t, reason, fmt.Sprintf("%d %s", status, toJSON(got)),
			fmt.Sprintf("%d %s %v (replay: %t)", want.Status, want.Problem, want.Ext, want.Replayed))
	}
	if status != want.Status {
		fail("wrong status")
	}
	if want.Problem != "" {
		if got["type"] != "urn:bahi:problem:"+want.Problem {
			fail("wrong problem type")
		}
		for _, name := range slices.Sorted(maps.Keys(want.Ext)) { // a fixed order, so that a failure shrinks
			if fmt.Sprint(got[name]) != want.Ext[name] {
				fail("wrong " + name)
			}
		}
	}
	if replayed := header.Get("Idempotent-Replayed") == "true"; replayed != want.Replayed {
		fail("wrong Idempotent-Replayed header")
	}

	switch {
	case want.Replayed: // the first answer, although the ledger may have moved on
		if first := m.stored[r.Key]; !reflect.DeepEqual(got, first) {
			t.Logf("first answer: %s", m.readable(toJSON(first)))
			fail("the replay differs from the first answer")
		}
	case want.Accounts != nil:
		created, _ := got["accounts"].([]any)
		if len(created) != len(want.Accounts) {
			fail("wrong number of accounts")
		}
		for i, a := range want.Accounts {
			c := created[i].(map[string]any)
			if c["code"] != a.Code {
				fail("wrong account code")
			}
			a.ID = c["id"].(string)
			m.name(a.ID, a.Code)
		}
	case want.Entry != nil:
		want.Entry.ID = got["id"].(string)
		// A reversal's default description names the original, whose id is known.
		m.name(want.Entry.ID, fmt.Sprintf("entry-%d", len(m.main.Entries)+len(m.side.Entries)))
		m.compareEntry(t, want.Entry, got)
	case want.Closed != nil:
		if got["ledger_id"] != want.Closed.ID || got["closed_through"] != r.Body.ClosedThrough || got["previous_closed_through"] != orNull(want.Previous) {
			fail("wrong period close")
		}
	}
	if r.Op != CreateAccount {
		if r.Key != "" {
			m.sent = append(m.sent, r)
		}
		_, known := m.stored[r.Key]
		if remembered := status == http.StatusCreated || status == http.StatusConflict || status == http.StatusUnprocessableEntity; remembered && !known {
			m.stored[r.Key] = got
		}
	}
	m.compareTouched(t, r)
}

// compareTouched compares the balances and the entry that r names. After a
// refusal they must not have changed.
func (m *machine) compareTouched(t *rapid.T, r Request) {
	touched := map[*Account]bool{}
	if l := m.model.Ledgers[r.Body.LedgerID]; l != nil {
		for _, in := range r.Body.Lines {
			if a := l.resolve(in); a != nil && !touched[a] {
				touched[a] = true
				m.compareBalance(t, a)
			}
		}
	}
	if e := m.model.entry(r.PathID); e != nil {
		m.compareEntry(t, e, m.get(t, "/v1/entries/"+e.ID))
		for _, l := range e.Lines {
			if !touched[l.Account] {
				touched[l.Account] = true
				m.compareBalance(t, l.Account)
			}
		}
	}
}

func (m *machine) compareBalance(t *rapid.T, a *Account) {
	balance, available := a.Balance()
	path := "/v1/accounts/" + a.ID + "/balance"
	if !available.IsInt64() {
		m.seen["balance past int64"]++
		// The contract keeps every amount within int64, so this balance has no
		// valid answer: 500, never a wrong number (W2-05 spec, after A10).
		if status, _, _ := m.call(t, http.MethodGet, path, "", nil); status != http.StatusInternalServerError {
			m.fail(t, "available is past int64 and the service does not refuse", strconv.Itoa(status), a.Code+" "+available.String())
		}
		return
	}
	n := func(v int64) string { return strconv.FormatInt(v, 10) }
	m.compare(t, "balance of "+a.Code, m.get(t, path), map[string]any{
		"account_id": a.ID, "asset": a.Asset,
		"debits_posted": n(a.Totals.DebitsPosted), "credits_posted": n(a.Totals.CreditsPosted),
		"debits_pending": n(a.Totals.DebitsPending), "credits_pending": n(a.Totals.CreditsPending),
		"balance_minor": balance.String(), "available_minor": available.String(),
		"version": json.Number(n(a.Version)),
	})
}

func (m *machine) compareEntry(t *rapid.T, e *Entry, got map[string]any) {
	book := "posted"
	if e.Kind == "pending" {
		book = "pending"
	}
	lines := []any{}
	for i, l := range e.Lines {
		lines = append(lines, map[string]any{
			"line_no": json.Number(strconv.Itoa(i + 1)), "account_id": l.Account.ID, "account_code": l.Account.Code,
			"asset": l.Account.Asset, "direction": l.Direction, "amount_minor": strconv.FormatInt(l.Amount, 10), "book": book,
		})
	}
	var ref any
	if e.ExternalRef != nil {
		ref = map[string]any{"system": e.ExternalRef.System, "id": e.ExternalRef.ID}
	}
	link := func(other *Entry) any {
		if other == nil {
			return nil
		}
		return other.ID
	}
	m.compare(t, "entry", got, map[string]any{
		"id": e.ID, "ledger_id": e.Ledger.ID, "kind": e.Kind, "status": e.Status(),
		"effective_date": e.Date, "description": orNull(e.Description), "external_ref": ref, "lines": lines,
		"reverses_entry_id": link(e.Reverses), "reversed_by": link(e.ReversedBy),
		"resolves_entry_id": link(e.Resolves), "resolved_by": link(e.ResolvedBy),
		// Not predicted: verify recomputes the hash and checks the time.
		"content_hash": got["content_hash"], "created_at": got["created_at"],
	})
}

func (m *machine) compare(t *rapid.T, what string, got, want map[string]any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		m.fail(t, what+" differs", toJSON(got), toJSON(want))
	}
}

func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// finish compares everything once more and runs the checks of `bahi verify`.
func (m *machine) finish(t *rapid.T) {
	entries := 0
	for _, l := range []*Ledger{m.main, m.side} {
		if got := m.get(t, "/v1/ledgers/"+l.ID); got["closed_through"] != orNull(l.ClosedThrough) {
			m.fail(t, "wrong watermark", fmt.Sprint(got["closed_through"]), l.ClosedThrough)
		}
		for _, e := range l.Entries {
			m.compareEntry(t, e, m.get(t, "/v1/entries/"+e.ID))
		}
		asOf := m.drawDate(t, l.ID)
		for _, a := range l.Accounts {
			m.compareBalance(t, a)
			debits, credits, balance := l.AsOf(a, asOf)
			m.compare(t, "balance of "+a.Code+" as of "+asOf, m.get(t, "/v1/accounts/"+a.ID+"/balance?as_of="+asOf), map[string]any{
				"account_id": a.ID, "asset": a.Asset, "as_of": asOf, "balance_minor": balance.String(),
				"debits_posted": strconv.FormatInt(debits, 10), "credits_posted": strconv.FormatInt(credits, 10),
			})
		}
		entries += len(l.Entries)
	}
	report, err := verify.Run(context.Background(), testdb.Pool(m.outer, testdb.Verify), m.tenant)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !report.Clean {
		m.fail(t, "verify found violations", toJSON(report), "clean")
	}
	if report.Entries != entries {
		m.fail(t, "wrong number of entries", strconv.Itoa(report.Entries), strconv.Itoa(entries))
	}
}

// ---- HTTP ----

func (m *machine) send(t *rapid.T, r Request) (int, http.Header, map[string]any) {
	path := map[Op]string{
		CreateAccount: "/v1/accounts",
		CreateEntry:   "/v1/entries",
		Commit:        "/v1/entries/" + r.PathID + "/commit",
		Void:          "/v1/entries/" + r.PathID + "/void",
		Reverse:       "/v1/entries/" + r.PathID + "/reverse",
		Close:         "/v1/ledgers/" + r.PathID + "/close",
	}[r.Op]
	return m.call(t, http.MethodPost, path, toJSON(r.Body), map[string]string{"Idempotency-Key": r.Key})
}

func (m *machine) mustCreate(t *rapid.T, path, body string) map[string]any {
	status, _, got := m.call(t, http.MethodPost, path, body, map[string]string{"Idempotency-Key": m.newKey()})
	if status != http.StatusCreated {
		m.fail(t, "setup failed: POST "+path, fmt.Sprintf("%d %v", status, got), "201")
	}
	return got
}

func (m *machine) get(t *rapid.T, path string) map[string]any {
	status, _, got := m.call(t, http.MethodGet, path, "", nil)
	if status != http.StatusOK {
		m.fail(t, "GET failed", fmt.Sprintf("%s: %d %v", path, status, got), "200")
	}
	return got
}

func (m *machine) call(t *rapid.T, method, path, body string, header map[string]string) (int, http.Header, map[string]any) {
	req, err := http.NewRequestWithContext(t.Context(), method, m.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+m.tenant.String())
	for k, v := range header {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := m.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep integers exact
	if err := dec.Decode(&out); err != nil {
		m.fail(t, "the body is not JSON", fmt.Sprintf("%s %s: %d %s: %v", method, path, resp.StatusCode, raw, err), "JSON")
	}
	return resp.StatusCode, resp.Header, out
}

func toJSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// fail logs both sides and then fails with a reason that has no ids in it.
// rapid only shrinks a failure whose message is the same when it runs again,
// and ids differ in every run.
func (m *machine) fail(t *rapid.T, reason, service, model string) {
	t.Helper()
	t.Logf("service: %s", m.readable(service))
	t.Logf("model:   %s", m.readable(model))
	t.Fatal(reason)
}

// name and readable replace ids by names in what a failure prints.
func (m *machine) name(id, name string) { m.names = append(m.names, id, name) }

func (m *machine) readable(s string) string { return strings.NewReplacer(m.names...).Replace(s) }
