package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// seed fixes the amounts of the trading activity.
const seed = 2026

type account struct {
	ID   string `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}

type balance struct {
	DebitsPosted  int64 `json:"debits_posted,string"`
	CreditsPosted int64 `json:"credits_posted,string"`
	Balance       int64 `json:"balance_minor,string"`
	Available     int64 `json:"available_minor,string"`
}

// newAccount is one item of POST /v1/accounts.
type newAccount struct {
	Code  string   `json:"code"`
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Asset string   `json:"asset"`
	Flags []string `json:"flags,omitempty"`
}

type externalRef struct {
	System string `json:"system"`
	ID     string `json:"id"`
}

// entryRequest is the body of POST /v1/entries.
type entryRequest struct {
	LedgerID      string      `json:"ledger_id"`
	Mode          string      `json:"mode"`
	EffectiveDate string      `json:"effective_date"`
	Description   string      `json:"description"`
	ExternalRef   externalRef `json:"external_ref"`
	Lines         []line      `json:"lines"`
}

// scenario is the state the steps share.
type scenario struct {
	*client
	ledger   string
	accounts []account         // in chart order
	entries  map[string]string // entry id by document number
}

// runScenario plays the whole demo against a running server, through the
// public API only. It stops at the first answer that is not the expected one.
func runScenario(ctx context.Context, c *client) error {
	s := &scenario{client: c, entries: map[string]string{}}
	postings := activity(seed)
	for _, step := range []struct {
		title string
		run   func() error
	}{
		{"Ledger and accounts", func() error { return s.openLedger(ctx) }},
		{fmt.Sprintf("Trading, January to March 2026 (%d entries)", len(postings)),
			func() error { return s.trade(ctx, postings) }},
		{"Customer wallet: reserve, commit, void", func() error { return s.useWallet(ctx) }},
		{"The same request again, with the same Idempotency-Key", func() error { return s.retry(ctx, postings) }},
		{"A receipt bounces and is reversed", func() error { return s.bounce(ctx) }},
		{"Close January", func() error { return s.closeJanuary(ctx) }},
		{"Balances", func() error { return s.trialBalance(ctx) }},
		{"Statement of Customer A, February and March", func() error { return s.statement(ctx, custA) }},
	} {
		heading(s.out, step.title)
		if err := step.run(); err != nil {
			return err
		}
	}
	return nil
}

func heading(w io.Writer, title string) { _, _ = fmt.Fprintf(w, "\n%s\n", title) }

func (s *scenario) openLedger(ctx context.Context) error {
	var created struct {
		Ledger   struct{ ID string }
		Accounts []account
	}
	if _, err := s.do(ctx, http.StatusCreated, "POST", "/v1/ledgers", "ledger",
		map[string]string{"name": "Main books", "template": "in-smb-trading"}, &created,
		"chart in-smb-trading, 19 accounts"); err != nil {
		return err
	}
	s.ledger = created.Ledger.ID

	var added struct{ Accounts []account }
	if _, err := s.do(ctx, http.StatusCreated, "POST", "/v1/accounts", "accounts", map[string]any{
		"ledger_id": s.ledger,
		"accounts": []newAccount{
			{Code: custA, Name: "Customer A", Type: "asset", Asset: "INR"},
			{Code: custB, Name: "Customer B", Type: "asset", Asset: "INR"},
			{Code: suppX, Name: "Supplier X", Type: "liability", Asset: "INR"},
			{Code: suppY, Name: "Supplier Y", Type: "liability", Asset: "INR"},
			{Code: wallet, Name: "Wallet of Customer A", Type: "liability", Asset: "INR",
				Flags: []string{"DEBITS_MUST_NOT_EXCEED_CREDITS"}},
		},
	}, &added, "2 customers, 2 suppliers, 1 wallet that cannot be overdrawn"); err != nil {
		return err
	}
	s.accounts = append(created.Accounts, added.Accounts...)
	return nil
}

func (s *scenario) trade(ctx context.Context, postings []posting) error {
	for _, p := range postings {
		if _, err := s.enter(ctx, "post", p); err != nil {
			return err
		}
	}
	return nil
}

func (s *scenario) useWallet(ctx context.Context) error {
	pay := func(ref, date, what string, amount int64) posting {
		return posting{ref, date, what, []line{{wallet, debit, amount}, {custA, credit, amount}}}
	}
	if _, err := s.enter(ctx, "post", posting{"WAL-001", "2026-03-29", "Wallet top-up",
		[]line{{bank, debit, 5_000_00}, {wallet, credit, 5_000_00}}}); err != nil {
		return err
	}
	if _, err := s.enter(ctx, "pending", pay("WAL-002", "2026-03-29", "Reserve for a bill", 2_000_00)); err != nil {
		return err
	}
	if err := s.expectWallet(ctx, 5_000_00, 3_000_00); err != nil {
		return err
	}

	// More than is available, although less than the balance.
	over := pay("WAL-003", "2026-03-29", "Spend from the wallet", 3_500_00)
	if err := s.refused(ctx, "limit-exceeded", "POST", "/v1/entries", over.ref, s.request("post", over), describe(over)); err != nil {
		return err
	}

	if _, err := s.do(ctx, http.StatusCreated, "POST", "/v1/entries/"+s.entries["WAL-002"]+"/commit", "WAL-002-commit",
		map[string]string{"effective_date": "2026-03-30", "description": "WAL-002 Bill paid by wallet"}, nil, "2026-03-30  Commit WAL-002"); err != nil {
		return err
	}
	if _, err := s.enter(ctx, "pending", pay("WAL-004", "2026-03-30", "Reserve for a bill", 1_000_00)); err != nil {
		return err
	}
	if _, err := s.do(ctx, http.StatusCreated, "POST", "/v1/entries/"+s.entries["WAL-004"]+"/void", "WAL-004-void",
		map[string]string{}, nil, "2026-03-30  Void WAL-004"); err != nil {
		return err
	}
	return s.expectWallet(ctx, 3_000_00, 3_000_00)
}

func (s *scenario) expectWallet(ctx context.Context, wantBalance, wantAvailable int64) error {
	id, err := s.accountID(wallet)
	if err != nil {
		return err
	}
	var b balance
	path := "/v1/accounts/" + id + "/balance"
	r, err := s.send(ctx, "GET", path, "", nil, &b)
	switch {
	case err != nil:
		return err
	case r.status != http.StatusOK:
		return unexpected("GET", path, r, "200")
	case b.Balance != wantBalance || b.Available != wantAvailable:
		return fmt.Errorf("wallet: balance %s, available %s; want %s and %s",
			rupees(b.Balance), rupees(b.Available), rupees(wantBalance), rupees(wantAvailable))
	}
	s.print(r.status, "GET", path, fmt.Sprintf("wallet balance %s, available %s", rupees(b.Balance), rupees(b.Available)))
	return nil
}

// retry sends the first sale once more. The API must answer with the entry
// it already made.
func (s *scenario) retry(ctx context.Context, postings []posting) error {
	for _, p := range postings {
		if p.ref != "SAL-001" {
			continue
		}
		first := s.entries[p.ref]
		r, err := s.enter(ctx, "post", p)
		if err != nil {
			return err
		}
		if !r.replayed || s.entries[p.ref] != first {
			return fmt.Errorf("retry of %s: replayed %t, entry %s; want a replay of %s", p.ref, r.replayed, s.entries[p.ref], first)
		}
		return nil
	}
	return fmt.Errorf("no posting SAL-001")
}

func (s *scenario) bounce(ctx context.Context) error {
	_, err := s.do(ctx, http.StatusCreated, "POST", "/v1/entries/"+s.entries["RCT-006"]+"/reverse", "RCT-006-reverse",
		map[string]string{"effective_date": "2026-03-31", "description": "RCT-006 bounced"}, nil,
		"2026-03-31  Reverse RCT-006")
	return err
}

func (s *scenario) closeJanuary(ctx context.Context) error {
	if _, err := s.do(ctx, http.StatusCreated, "POST", "/v1/ledgers/"+s.ledger+"/close", "close-january",
		map[string]string{"closed_through": "2026-01-31"}, nil, "closed through 2026-01-31"); err != nil {
		return err
	}
	late := posting{"JRN-001", "2026-01-31", "Cash deposited, entered late",
		[]line{{bank, debit, 1_000_00}, {cash, credit, 1_000_00}}}
	return s.refused(ctx, "period-closed", "POST", "/v1/entries", late.ref, s.request("post", late), describe(late))
}

// trialBalance reads every account and prints the ones that are not zero.
// Debits and credits must add up to the same total.
func (s *scenario) trialBalance(ctx context.Context) error {
	var rows strings.Builder
	var debits, credits int64
	for _, a := range s.accounts {
		var b balance
		path := "/v1/accounts/" + a.ID + "/balance"
		r, err := s.send(ctx, "GET", path, "", nil, &b)
		if err != nil {
			return err
		}
		if r.status != http.StatusOK {
			return unexpected("GET", path, r, "200")
		}
		switch net := b.DebitsPosted - b.CreditsPosted; {
		case net > 0:
			debits += net
			_, _ = fmt.Fprintf(&rows, "       %-19s %-28s %14s\n", a.Code, a.Name, rupees(net))
		case net < 0:
			credits -= net
			_, _ = fmt.Fprintf(&rows, "       %-19s %-28s %14s %14s\n", a.Code, a.Name, "", rupees(-net))
		}
	}
	s.print(http.StatusOK, "GET", "/v1/accounts/{id}/balance", fmt.Sprintf("%d accounts, zero balances not shown", len(s.accounts)))
	_, _ = fmt.Fprintf(s.out, "       %-48s %14s %14s\n", "", "Debit", "Credit")
	_, _ = fmt.Fprint(s.out, rows.String())
	_, _ = fmt.Fprintf(s.out, "       %-48s %14s %14s\n", "Total", rupees(debits), rupees(credits))
	if debits != credits || debits == 0 {
		return fmt.Errorf("trial balance: debits %s, credits %s", rupees(debits), rupees(credits))
	}
	return nil
}

func (s *scenario) statement(ctx context.Context, code string) error {
	id, err := s.accountID(code)
	if err != nil {
		return err
	}
	var st struct {
		Opening int64 `json:"opening_balance_minor,string"`
		Lines   []struct {
			Date        string  `json:"effective_date"`
			Description *string `json:"description"`
			Direction   string  `json:"direction"`
			Amount      int64   `json:"amount_minor,string"`
			Running     int64   `json:"running_balance_minor,string"`
		} `json:"lines"`
	}
	if _, err := s.do(ctx, http.StatusOK, "GET", "/v1/accounts/"+id+"/statement?from=2026-02-01&to=2026-03-31", "",
		nil, &st, "2026-02-01 to 2026-03-31"); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(s.out, "       %-40s %14s %14s %14s\n", "", "Debit", "Credit", "Balance")
	_, _ = fmt.Fprintf(s.out, "       %-40s %14s %14s %14s\n", "Opening balance", "", "", rupees(st.Opening))
	for _, l := range st.Lines {
		var dr, cr, what string
		if l.Direction == debit {
			dr = rupees(l.Amount)
		} else {
			cr = rupees(l.Amount)
		}
		if l.Description != nil {
			what = *l.Description
		}
		_, _ = fmt.Fprintf(s.out, "       %s  %-28s %14s %14s %14s\n", l.Date, what, dr, cr, rupees(l.Running))
	}
	return nil
}

// enter posts p, or reserves it if mode is pending, and remembers its id.
// The document number is the Idempotency-Key, so sending the same document
// twice can never book it twice.
func (s *scenario) enter(ctx context.Context, mode string, p posting) (reply, error) {
	var e struct{ ID string }
	r, err := s.do(ctx, http.StatusCreated, "POST", "/v1/entries", p.ref, s.request(mode, p), &e, describe(p))
	if err == nil {
		s.entries[p.ref] = e.ID
	}
	return r, err
}

func (s *scenario) request(mode string, p posting) entryRequest {
	return entryRequest{
		LedgerID: s.ledger, Mode: mode, EffectiveDate: p.date, Description: p.ref + " " + p.what,
		ExternalRef: externalRef{System: "bahi-demo", ID: p.ref}, Lines: p.lines,
	}
}

func describe(p posting) string {
	return fmt.Sprintf("%s  %-12s %-28s %12s", p.date, p.ref, p.what, rupees(p.amount()))
}

func (s *scenario) accountID(code string) (string, error) {
	for _, a := range s.accounts {
		if a.Code == code {
			return a.ID, nil
		}
	}
	return "", fmt.Errorf("the API returned no account %s", code)
}

// rupees formats paise with Indian digit grouping: 14230050 is 1,42,300.50.
// It works on the digits, so no amount is ever converted to a float.
func rupees(minor int64) string {
	digits, sign := strconv.FormatInt(minor, 10), ""
	if minor < 0 {
		digits, sign = digits[1:], "-"
	}
	for len(digits) < 3 {
		digits = "0" + digits
	}
	whole, paise := digits[:len(digits)-2], digits[len(digits)-2:]
	// The last three digits form one group, the ones before go in pairs.
	grouped := whole[max(0, len(whole)-3):]
	for rest := whole[:len(whole)-len(grouped)]; rest != ""; {
		cut := max(0, len(rest)-2)
		grouped, rest = rest[cut:]+","+grouped, rest[:cut]
	}
	return sign + grouped + "." + paise
}
