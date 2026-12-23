// Package property checks the running service against a small in-memory
// reference model, over random sequences of requests (W4-04).
//
// The model in this file is the oracle. It was written only from the approved
// rules (docs/specs/W2-05-domain-rules.md, docs/specs/W3-01-posting-steps.md,
// design §7 and §9, the accepted ADRs and the API contract), in a session that
// had not read the service's code. Keep it that way: when the model and the
// service disagree, the spec decides which one is wrong. The ids in the
// comments (V1, A5, E3.2, ...) are the rule ids of the W2-05 spec.
package property

import (
	"encoding/json"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"
)

// Op is a request the model understands.
type Op string

// The operations of the state machine.
const (
	CreateAccount Op = "create-account"
	CreateEntry   Op = "create-entry" // post or pending, by Body.Mode
	Commit        Op = "commit"
	Void          Op = "void"
	Reverse       Op = "reverse"
	Close         Op = "close"
)

// Request is one API call: what the machine sends and what the model decides on.
type Request struct {
	Op     Op
	Key    string // Idempotency-Key; "" sends no header
	PathID string // the entry (commit, void, reverse) or ledger (close) in the path
	Body   Body
}

// Body is the union of the request bodies; each operation uses its own fields.
// omitzero drops a nil slice but keeps an empty one, so "no lines" and
// "lines: []" are different requests.
type Body struct {
	LedgerID      string       `json:"ledger_id,omitzero"`
	Accounts      []NewAccount `json:"accounts,omitzero"`
	Mode          string       `json:"mode,omitzero"`
	EffectiveDate string       `json:"effective_date,omitzero"`
	Description   string       `json:"description,omitzero"`
	ExternalRef   *ExternalRef `json:"external_ref,omitzero"`
	Lines         []LineInput  `json:"lines,omitzero"`
	ClosedThrough string       `json:"closed_through,omitzero"`
}

// NewAccount is one account in a create-account request.
type NewAccount struct {
	Code  string   `json:"code"`
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Asset string   `json:"asset"`
	Flags []string `json:"flags"`
}

// ExternalRef is the caller's own reference, unique per ledger.
type ExternalRef struct {
	System string `json:"system"`
	ID     string `json:"id"`
}

// LineInput is one requested line. It names its account by id or by code.
type LineInput struct {
	AccountID   string `json:"account_id,omitzero"`
	AccountCode string `json:"account_code,omitzero"`
	Direction   string `json:"direction"`
	Amount      string `json:"amount_minor"`
}

// Totals are the four cumulative totals of an account (ADR-0002).
type Totals struct {
	DebitsPosted, CreditsPosted, DebitsPending, CreditsPending int64
}

// Account is the model's account. ID is filled in from the service's response.
type Account struct {
	ID           string
	Code         string
	Type         string
	Asset        string
	LimitDebits  bool // DEBITS_MUST_NOT_EXCEED_CREDITS
	LimitCredits bool // CREDITS_MUST_NOT_EXCEED_DEBITS
	Totals       Totals
	Version      int64
}

// Line is a line of an accepted entry.
type Line struct {
	Account   *Account
	Direction string
	Amount    int64
}

// Entry is an accepted entry. ID is filled in from the service's response.
type Entry struct {
	ID          string
	Ledger      *Ledger
	Kind        string // post, pending, commit or void
	Date        string
	Description string
	ExternalRef *ExternalRef
	Lines       []Line

	Reverses, ReversedBy *Entry
	Resolves, ResolvedBy *Entry
}

// Status is the derived status in the contract's Entry schema.
func (e *Entry) Status() string {
	switch {
	case e.Kind == "void":
		return "void"
	case e.Kind == "pending" && e.ResolvedBy == nil:
		return "pending"
	case e.Kind == "pending" && e.ResolvedBy.Kind == "commit":
		return "committed"
	case e.Kind == "pending":
		return "voided"
	case e.ReversedBy != nil:
		return "reversed"
	default:
		return "posted"
	}
}

// Ledger is a book of accounts with its close watermark.
type Ledger struct {
	ID            string
	ClosedThrough string // "" when never closed
	Accounts      []*Account
	Entries       []*Entry
}

// Outcome is the answer the model expects.
type Outcome struct {
	Status   int
	Problem  string            // problem slug; "" on success
	Ext      map[string]string // extension members of the problem
	Replayed bool              // the answer stored under the key

	Accounts []*Account // created by this request, in its order
	Entry    *Entry     // created by this request
	Closed   *Ledger    // closed by this request
	Previous string     // the watermark before the close
}

type keyRecord struct {
	fingerprint string
	outcome     Outcome
}

// Model is the state of one tenant.
type Model struct {
	Today   string // the current date in Asia/Kolkata, set before each request
	Assets  map[string]bool
	Ledgers map[string]*Ledger
	keys    map[string]keyRecord
}

// NewModel returns a tenant without ledgers.
func NewModel() *Model {
	return &Model{Assets: map[string]bool{}, Ledgers: map[string]*Ledger{}, keys: map[string]keyRecord{}}
}

// problem builds a refusal. ext alternates names and values.
func problem(status int, slug string, ext ...string) Outcome {
	o := Outcome{Status: status, Problem: slug, Ext: map[string]string{}}
	for i := 0; i+1 < len(ext); i += 2 {
		o.Ext[ext[i]] = ext[i+1]
	}
	return o
}

func conflict(slug string, ext ...string) Outcome {
	return problem(http.StatusConflict, slug, ext...)
}

func unprocessable(slug string, ext ...string) Outcome {
	return problem(http.StatusUnprocessableEntity, slug, ext...)
}

func notFound() Outcome { return problem(http.StatusNotFound, "not-found") }

func validationFailed() Outcome { return problem(http.StatusBadRequest, "validation-failed") }

// Do decides a request and, if it is accepted, changes the model's state. The
// checks run in the order of section 6 of the spec, and the first failure is
// the answer (E1).
func (m *Model) Do(r Request) Outcome {
	if r.Key == "" { // E2.2
		return problem(http.StatusBadRequest, "idempotency-key-missing")
	}
	if !wellFormed(r) { // E2.4
		return validationFailed()
	}
	if r.Op == CreateAccount { // E8: no idempotent replay
		return m.createAccount(r.Body)
	}
	if r.Op != CreateEntry && !uuidShape.MatchString(r.PathID) { // E2.5
		return notFound()
	}

	// E2.6, invariant 6.
	print := fingerprint(r)
	if rec, used := m.keys[r.Key]; used {
		if rec.fingerprint != print {
			return conflict("idempotency-key-reused")
		}
		replay := rec.outcome
		replay.Replayed = true
		return replay
	}

	var o Outcome
	switch r.Op {
	case CreateEntry:
		o = m.createEntry(r.Body)
	case Commit:
		o = m.commit(r.PathID, r.Body)
	case Void:
		o = m.void(r.PathID, r.Body)
	case Reverse:
		o = m.reverse(r.PathID, r.Body)
	case Close:
		o = m.closePeriod(r.PathID, r.Body)
	}
	switch o.Status { // a 404 leaves the key unused
	case http.StatusCreated, http.StatusConflict, http.StatusUnprocessableEntity:
		m.keys[r.Key] = keyRecord{print, o}
	}
	return o
}

// fingerprint says when two requests are "the same" (ADR-0003): the operation,
// the path and the body.
func fingerprint(r Request) string {
	body, err := json.Marshal(r.Body)
	if err != nil {
		panic(err) // Body holds only strings and slices
	}
	return string(r.Op) + " " + r.PathID + " " + string(body)
}

var (
	uuidShape    = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	amountShape  = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
	codeShape    = regexp.MustCompile(`^[A-Za-z0-9:_-]{1,64}$`)
	refSysShape  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	accountTypes = map[string]bool{"asset": true, "liability": true, "equity": true, "income": true, "expense": true}
)

func isDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// wellFormed applies the shape rules V2, V8, V9 and X4 and the contract's schemas.
func wellFormed(r Request) bool {
	b := r.Body
	if utf8.RuneCountInString(b.Description) > 500 {
		return false
	}
	switch r.Op {
	case CreateAccount:
		for _, a := range b.Accounts {
			if !codeShape.MatchString(a.Code) || a.Name == "" || !accountTypes[a.Type] {
				return false
			}
		}
		return uuidShape.MatchString(b.LedgerID) && len(b.Accounts) > 0
	case CreateEntry:
		if b.Mode != "post" && b.Mode != "pending" { // V9
			return false
		}
		if ref := b.ExternalRef; ref != nil && (!refSysShape.MatchString(ref.System) || ref.ID == "" || utf8.RuneCountInString(ref.ID) > 255) {
			return false
		}
		for _, l := range b.Lines { // V2
			if _, err := strconv.ParseInt(l.Amount, 10, 64); err != nil || !amountShape.MatchString(l.Amount) {
				return false
			}
			byID, byCode := l.AccountID != "", l.AccountCode != ""
			if byID == byCode || (byID && !uuidShape.MatchString(l.AccountID)) || (byCode && !codeShape.MatchString(l.AccountCode)) {
				return false
			}
			if l.Direction != "debit" && l.Direction != "credit" {
				return false
			}
		}
		return uuidShape.MatchString(b.LedgerID) && b.Lines != nil && isDate(b.EffectiveDate)
	case Commit, Reverse:
		return isDate(b.EffectiveDate) // V8, X4
	case Close:
		return isDate(b.ClosedThrough)
	default: // a void has nothing required
		return true
	}
}

func (m *Model) createAccount(b Body) Outcome { // E8
	l := m.Ledgers[b.LedgerID]
	if l == nil {
		return notFound()
	}
	for _, spec := range b.Accounts {
		if !m.Assets[spec.Asset] {
			return validationFailed()
		}
	}
	// All or nothing. The machine never repeats a code within one request: the
	// spec does not say what that answers.
	for _, spec := range b.Accounts {
		if l.byCode(spec.Code) != nil {
			return conflict("duplicate-code")
		}
	}
	created := make([]*Account, len(b.Accounts))
	for i, spec := range b.Accounts {
		a := &Account{Code: spec.Code, Type: spec.Type, Asset: spec.Asset}
		for _, f := range spec.Flags {
			a.LimitDebits = a.LimitDebits || f == "DEBITS_MUST_NOT_EXCEED_CREDITS"
			a.LimitCredits = a.LimitCredits || f == "CREDITS_MUST_NOT_EXCEED_DEBITS"
		}
		created[i] = a
	}
	l.Accounts = append(l.Accounts, created...)
	return Outcome{Status: http.StatusCreated, Accounts: created}
}

func (l *Ledger) byCode(code string) *Account {
	for _, a := range l.Accounts {
		if a.Code == code {
			return a
		}
	}
	return nil
}

func (l *Ledger) resolve(in LineInput) *Account { // V3
	if in.AccountCode != "" {
		return l.byCode(in.AccountCode)
	}
	for _, a := range l.Accounts {
		if a.ID == in.AccountID {
			return a
		}
	}
	return nil
}

func (l *Ledger) add(e *Entry) Outcome {
	e.Ledger = l
	l.Entries = append(l.Entries, e)
	return Outcome{Status: http.StatusCreated, Entry: e}
}

// periodClosed checks an entry's own date against the watermark (invariant 7).
// ISO dates compare correctly as strings.
func (l *Ledger) periodClosed(date string) (Outcome, bool) {
	if l.ClosedThrough == "" || date > l.ClosedThrough {
		return Outcome{}, false
	}
	return conflict("period-closed", "closed_through", l.ClosedThrough), true
}

func (m *Model) createEntry(b Body) Outcome { // E3
	l := m.Ledgers[b.LedgerID]
	if l == nil {
		l = &Ledger{} // no references, no watermark, no accounts
	}
	if b.ExternalRef != nil { // E3.1
		for _, e := range l.Entries {
			if e.ExternalRef != nil && *e.ExternalRef == *b.ExternalRef {
				return conflict("duplicate-external-ref", "entry_id", e.ID)
			}
		}
	}
	if o, closed := l.periodClosed(b.EffectiveDate); closed { // E3.2
		return o
	}
	if len(b.Lines) < 2 || len(b.Lines) > 500 { // E3.3, V1
		return unprocessable("invalid-entry")
	}

	lines := make([]Line, len(b.Lines))
	for i, in := range b.Lines { // E3.4, V3
		a := l.resolve(in)
		if a == nil {
			return unprocessable("unknown-account", "line_no", strconv.Itoa(i+1))
		}
		amount, _ := strconv.ParseInt(in.Amount, 10, 64) // wellFormed checked it
		lines[i] = Line{a, in.Direction, amount}
	}
	if o, bad := checkBalanced(lines); bad {
		return o
	}
	if o, bad := post(lines, b.Mode, true); bad {
		return o
	}
	return l.add(&Entry{
		Kind: b.Mode, Date: b.EffectiveDate, Description: b.Description,
		ExternalRef: b.ExternalRef, Lines: lines,
	})
}

// checkBalanced applies V5 to V7 in the order E3.5, E3.6.
func checkBalanced(lines []Line) (Outcome, bool) {
	type sums struct{ debits, credits int64 }
	byAsset := map[string]*sums{}
	var order []string // assets by first appearance
	for _, l := range lines {
		s := byAsset[l.Account.Asset]
		if s == nil {
			s = &sums{}
			byAsset[l.Account.Asset] = s
			order = append(order, l.Account.Asset)
		}
		side := &s.debits
		if l.Direction == "credit" {
			side = &s.credits
		}
		if !addTo(side, l.Amount) {
			return unprocessable("invalid-entry"), true
		}
	}
	for _, asset := range order {
		if s := byAsset[asset]; s.debits != s.credits {
			return unprocessable("unbalanced-entry", "asset", asset,
				"debits_minor", strconv.FormatInt(s.debits, 10), "credits_minor", strconv.FormatInt(s.credits, 10)), true
		}
	}
	return Outcome{}, false
}

// addTo adds amount to *total, or reports false if it would pass int64.
func addTo(total *int64, amount int64) bool {
	if *total > math.MaxInt64-amount {
		return false
	}
	*total += amount
	return true
}

// post applies the lines to the balances of their accounts: all of them or, on
// a refusal, none. kind is post, pending, commit or void (A1 to A4). Closed
// accounts (A7) cannot be reached in M1: there is no way to close one.
func post(lines []Line, kind string, checkLimits bool) (Outcome, bool) {
	next := map[*Account]*Totals{}
	for _, l := range lines {
		t := next[l.Account]
		if t == nil {
			current := l.Account.Totals
			t = &current
			next[l.Account] = t
		}
		posted, pending := &t.DebitsPosted, &t.DebitsPending
		if l.Direction == "credit" {
			posted, pending = &t.CreditsPosted, &t.CreditsPending
		}
		ok := true
		switch kind {
		case "post":
			ok = addTo(posted, l.Amount)
		case "pending":
			ok = addTo(pending, l.Amount)
		case "commit":
			*pending -= l.Amount
			ok = addTo(posted, l.Amount)
		case "void":
			*pending -= l.Amount
		}
		if !ok { // A8, E3.8
			return unprocessable("invalid-entry"), true
		}
	}
	if checkLimits { // A5, E3.9
		for i, l := range lines {
			if t := next[l.Account]; l.Account.LimitDebits && over(t.DebitsPosted, t.DebitsPending, t.CreditsPosted) ||
				l.Account.LimitCredits && over(t.CreditsPosted, t.CreditsPending, t.DebitsPosted) {
				return conflict("limit-exceeded", "account_id", l.Account.ID, "line_no", strconv.Itoa(i+1)), true
			}
		}
	}
	for a, t := range next {
		a.Totals = *t
		a.Version++ // A9: once per entry
	}
	return Outcome{}, false
}

// over reports whether posted + pending is above the limit. A sum past int64 is.
func over(posted, pending, limit int64) bool {
	return !addTo(&posted, pending) || posted > limit
}

func (m *Model) entry(id string) *Entry {
	for _, l := range m.Ledgers {
		for _, e := range l.Entries {
			if e.ID == id {
				return e
			}
		}
	}
	return nil
}

// unresolved runs the checks that commit and void share (C1, C2).
func (m *Model) unresolved(id string) (*Entry, Outcome) {
	p := m.entry(id)
	switch {
	case p == nil:
		return nil, notFound()
	case p.Kind != "pending":
		return nil, unprocessable("not-pending")
	case p.ResolvedBy != nil:
		return nil, conflict("already-resolved", "resolved_by", p.ResolvedBy.ID)
	}
	return p, Outcome{}
}

func (m *Model) commit(id string, b Body) Outcome { // E4
	p, o := m.unresolved(id)
	if p == nil {
		return o
	}
	if o, closed := p.Ledger.periodClosed(b.EffectiveDate); closed {
		return o
	}
	if o, bad := post(p.Lines, "commit", false); bad { // A6: limits are not checked again
		return o
	}
	c := &Entry{Kind: "commit", Date: b.EffectiveDate, Description: b.Description, Lines: p.Lines, Resolves: p}
	p.ResolvedBy = c
	return p.Ledger.add(c)
}

func (m *Model) void(id string, b Body) Outcome { // E5; no watermark check (T6)
	p, o := m.unresolved(id)
	if p == nil {
		return o
	}
	post(p.Lines, "void", false) // a void only subtracts, so it is never refused
	v := &Entry{Kind: "void", Date: p.Date, Description: b.Description, Resolves: p}
	p.ResolvedBy = v
	return p.Ledger.add(v)
}

func (m *Model) reverse(id string, b Body) Outcome { // E6
	e := m.entry(id)
	switch {
	case e == nil:
		return notFound()
	case e.Kind != "commit" && (e.Kind != "post" || e.Reverses != nil): // X1
		return unprocessable("not-reversible")
	case e.ReversedBy != nil: // X2
		return conflict("already-reversed", "reversed_by", e.ReversedBy.ID)
	}
	if o, closed := e.Ledger.periodClosed(b.EffectiveDate); closed {
		return o
	}
	flipped := make([]Line, len(e.Lines)) // X3
	for i, l := range e.Lines {
		flipped[i] = Line{l.Account, "credit", l.Amount}
		if l.Direction == "credit" {
			flipped[i].Direction = "debit"
		}
	}
	if o, bad := post(flipped, "post", true); bad { // X6
		return o
	}
	r := &Entry{Kind: "post", Date: b.EffectiveDate, Description: b.Description, Lines: flipped, Reverses: e}
	if r.Description == "" { // X5
		r.Description = "Reversal of " + e.ID
	}
	e.ReversedBy = r
	return e.Ledger.add(r)
}

func (m *Model) closePeriod(id string, b Body) Outcome { // E7
	l := m.Ledgers[id]
	switch {
	case l == nil:
		return notFound()
	case l.ClosedThrough != "" && b.ClosedThrough <= l.ClosedThrough:
		return unprocessable("close-not-forward", "closed_through", l.ClosedThrough)
	case b.ClosedThrough > m.Today:
		return conflict("close-in-future", "today", m.Today)
	}
	previous := l.ClosedThrough
	l.ClosedThrough = b.ClosedThrough
	return Outcome{Status: http.StatusCreated, Closed: l, Previous: previous}
}

// Balance is what GET /accounts/{id}/balance must show besides the totals:
// the balance signed by account type, and the balance less the pending amounts
// on the side that reduces it. big.Int, because available can pass int64.
func (a *Account) Balance() (balance, available *big.Int) {
	t := a.Totals
	return signed(a.Type, t.DebitsPosted, t.CreditsPosted, 0, 0), signed(a.Type, t.DebitsPosted, t.CreditsPosted, t.DebitsPending, t.CreditsPending)
}

func signed(accountType string, debits, credits, debitsPending, creditsPending int64) *big.Int {
	up, down, reserved := debits, credits, creditsPending
	if accountType != "asset" && accountType != "expense" { // credit-normal
		up, down, reserved = credits, debits, debitsPending
	}
	b := new(big.Int).Sub(big.NewInt(up), big.NewInt(down))
	return b.Sub(b, big.NewInt(reserved))
}

// AsOf is the posted balance over lines dated on or before date.
func (l *Ledger) AsOf(a *Account, date string) (debits, credits int64, balance *big.Int) {
	for _, e := range l.Entries {
		if (e.Kind != "post" && e.Kind != "commit") || e.Date > date {
			continue
		}
		for _, line := range e.Lines {
			switch {
			case line.Account != a:
			case line.Direction == "debit":
				debits += line.Amount
			default:
				credits += line.Amount
			}
		}
	}
	return debits, credits, signed(a.Type, debits, credits, 0, 0)
}
