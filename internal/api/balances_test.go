package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W3-02 acceptance tests: balances and statements through the real handler
// and store.

func (b books) path(code, resource string) string {
	return "/v1/accounts/" + b.accounts[code] + "/" + resource
}

func (b books) balance(code string) balanceResponse {
	b.t.Helper()
	return ok[balanceResponse](b.client, http.MethodGet, b.path(code, "balance"), "", http.StatusOK)
}

func (b books) asOf(code, date string) asOfBalanceResponse {
	b.t.Helper()
	return ok[asOfBalanceResponse](b.client, http.MethodGet, b.path(code, "balance?as_of="+date), "", http.StatusOK)
}

func (b books) statement(code, query string) statementResponse {
	b.t.Helper()
	return ok[statementResponse](b.client, http.MethodGet, b.path(code, "statement?"+query), "", http.StatusOK)
}

// postOn posts a transfer dated 2026-04-<day>.
func (b books) postOn(day int, debit, credit string, amount int) entryResponse {
	b.t.Helper()
	body := strings.Replace(b.transfer(debit, credit, amount), "2026-04-01", fmt.Sprintf("2026-04-%02d", day), 1)
	return b.mustPost(uuid.NewString(), body)
}

// asApp runs SQL as bahi_app inside the tenant, for states that no endpoint
// can create yet.
func (b books) asApp(fn func(tx pgx.Tx) error) {
	b.t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, testdb.Pool(b.t, testdb.App), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('app.tenant_id', $1, true)`, b.tenant.String()); err != nil {
			return err
		}
		return fn(tx)
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

// plantPending writes a pending entry dated 2026-04-01 the way W3-03 will.
func (b books) plantPending(debit, credit string, amount int) {
	b.t.Helper()
	b.asApp(func(tx pgx.Tx) error {
		ctx, id := context.Background(), uuid.Must(uuid.NewV7())
		if _, err := tx.Exec(ctx, `insert into entries (id, tenant_id, ledger_id, kind, effective_date, content_hash, created_at, created_by)
			values ($1, $2, $3, 'pending', '2026-04-01', sha256('test'), clock_timestamp(), 'test')`, id, b.tenant, b.ledger); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into entry_lines (tenant_id, entry_id, line_no, account_id, asset_code, direction, amount_minor, book, effective_date)
			values ($1, $2, 1, $3, 'INR', 'D', $5, 'N', '2026-04-01'), ($1, $2, 2, $4, 'INR', 'C', $5, 'N', '2026-04-01')`,
			b.tenant, id, b.accounts[debit], b.accounts[credit], amount); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update account_balances set debits_pending = debits_pending + $2, version = version + 1
			where account_id = $1`, b.accounts[debit], amount); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update account_balances set credits_pending = credits_pending + $2, version = version + 1
			where account_id = $1`, b.accounts[credit], amount)
		return err
	})
}

func TestBalance(t *testing.T) {
	b := newBooks(t)
	id := func(code string) uuid.UUID { return uuid.MustParse(b.accounts[code]) }
	if got, want := b.balance("1000"), (balanceResponse{AccountID: id("1000"), Asset: "INR"}); got != want {
		t.Errorf("new account = %+v, want %+v", got, want)
	}

	b.postOn(1, "1000", "2000", 500)
	b.postOn(1, "2000", "1000", 200)
	for _, want := range []balanceResponse{
		{AccountID: id("1000"), Asset: "INR", DebitsPosted: 500, CreditsPosted: 200, BalanceMinor: 300, AvailableMinor: 300, Version: 2},
		{AccountID: id("2000"), Asset: "INR", DebitsPosted: 200, CreditsPosted: 500, BalanceMinor: 300, AvailableMinor: 300, Version: 2},
	} {
		code := map[uuid.UUID]string{id("1000"): "1000", id("2000"): "2000"}[want.AccountID]
		if got := b.balance(code); got != want {
			t.Errorf("%s = %+v, want %+v", code, got, want)
		}
	}

	b.postOn(1, "4000", "1000", 1000) // against the normal side
	if got := b.balance("1000").BalanceMinor; got != -700 {
		t.Errorf("overdrawn asset account = %d, want -700", got)
	}
	if got := b.balance("4000").BalanceMinor; got != -1000 {
		t.Errorf("income account = %d, want -1000", got)
	}
}

func TestPendingReducesAvailableOnly(t *testing.T) {
	b := newBooks(t)
	b.postOn(1, "1000", "2000", 500)
	b.plantPending("2000", "1000", 200) // reduces both accounts
	b.plantPending("1000", "4000", 70)  // increases both accounts

	want := balanceResponse{
		AccountID: uuid.MustParse(b.accounts["2000"]), Asset: "INR", CreditsPosted: 500, DebitsPending: 200,
		BalanceMinor: 500, AvailableMinor: 300, Version: 2,
	}
	if got := b.balance("2000"); got != want {
		t.Errorf("liability = %+v, want %+v", got, want)
	}
	if got := b.balance("1000"); got.BalanceMinor != 500 || got.AvailableMinor != 300 || got.DebitsPending != 70 {
		t.Errorf("asset = %+v, want balance 500, available 300, debits pending 70", got)
	}
	if got := b.balance("4000"); got.BalanceMinor != 0 || got.AvailableMinor != 0 {
		t.Errorf("income = %+v, want 0 and 0: a pending credit is not available yet", got)
	}

	if got := b.asOf("2000", "2026-04-30"); got.DebitsPosted != 0 || got.BalanceMinor != 500 {
		t.Errorf("as of = %+v, want the pending lines left out", got)
	}
	if got := b.statement("2000", "from=2026-04-01&to=2026-04-30"); len(got.Lines) != 1 || got.Lines[0].RunningBalanceMinor != 500 {
		t.Errorf("statement = %+v, want only the posted line", got.Lines)
	}
}

func TestAsOfAndBackdatedEntry(t *testing.T) {
	b := newBooks(t)
	for _, day := range []int{1, 5, 9} {
		b.postOn(day, "1000", "4000", day*100)
	}
	b.postOn(5, "4000", "1000", 50)
	want := func(date string, debits, credits, balance decode.Amount) {
		t.Helper()
		w := asOfBalanceResponse{uuid.MustParse(b.accounts["1000"]), "INR", date, debits, credits, balance}
		if got := b.asOf("1000", date); got != w {
			t.Errorf("as of %s = %+v, want %+v", date, got, w)
		}
	}
	want("2026-03-31", 0, 0, 0)
	want("2026-04-01", 100, 0, 100)
	want("2026-04-04", 100, 0, 100)
	want("2026-04-05", 600, 50, 550)
	want("9999-12-31", 1500, 50, 1450)
	if got := b.asOf("4000", "2026-04-05").BalanceMinor; got != 550 {
		t.Errorf("income as of the 5th = %d, want 550", got)
	}

	late := b.postOn(3, "1000", "4000", 7) // created last, dated the 3rd
	want("2026-04-02", 100, 0, 100)
	want("2026-04-05", 607, 50, 557)

	s := b.statement("1000", "from=2026-04-01&to=2026-04-09")
	var got []string
	for _, l := range s.Lines {
		got = append(got, fmt.Sprintf("%s %s %d %d", l.EffectiveDate[8:], l.Direction, l.AmountMinor, l.RunningBalanceMinor))
	}
	if w := "01 debit 100 100, 03 debit 7 107, 05 debit 500 607, 05 credit 50 557, 09 debit 900 1457"; strings.Join(got, ", ") != w {
		t.Errorf("statement = %q\nwant %q", strings.Join(got, ", "), w)
	}
	if s.Lines[1].EntryID.String() != late.ID {
		t.Errorf("second line is entry %s, want %s", s.Lines[1].EntryID, late.ID)
	}
}

func TestStatementRange(t *testing.T) {
	b := newBooks(t)
	b.postOn(1, "1000", "4000", 100)
	b.mustPost("described", strings.Replace(b.body(`"description":"Cash sale",`, line("1000", "debit", 20), line("4000", "credit", 20)),
		"2026-04-01", "2026-04-05", 1))
	b.postOn(9, "1000", "4000", 3)

	// Both ends are included, and what came before is the opening balance.
	s := b.statement("1000", "from=2026-04-05&to=2026-04-09")
	if s.AccountID.String() != b.accounts["1000"] || s.Asset != "INR" || s.From != "2026-04-05" || s.To != "2026-04-09" ||
		s.OpeningBalanceMinor != 100 || s.NextCursor != nil || len(s.Lines) != 2 {
		t.Fatalf("statement = %+v", s)
	}
	if l := s.Lines[0]; l.Description == nil || *l.Description != "Cash sale" || l.LineNo != 1 || l.RunningBalanceMinor != 120 {
		t.Errorf("first line = %+v", l)
	}
	if l := s.Lines[1]; l.Description != nil || l.RunningBalanceMinor != 123 {
		t.Errorf("second line = %+v", l)
	}
	if s := b.statement("1000", "from=2026-04-05&to=2026-04-05"); len(s.Lines) != 1 {
		t.Errorf("one day has %d lines, want 1", len(s.Lines))
	}

	// No lines is an empty array, not null.
	resp := b.call(http.MethodGet, b.path("1000", "statement?from=2026-05-01&to=2026-05-31"), "")
	if got := bodyText(t, resp); !strings.Contains(got, `"opening_balance_minor":"123","lines":[],"next_cursor":null`) {
		t.Errorf("empty statement = %s", got)
	}
	// The day before the first date there is does not exist.
	if s := b.statement("1000", "from=0001-01-01&to=9999-12-31"); s.OpeningBalanceMinor != 0 || len(s.Lines) != 3 {
		t.Errorf("widest statement = %+v", s)
	}
}

// 250 lines on the account: 50 entries of 5 lines, posted with their dates in
// a mixed order, so that page breaks fall inside entries and dates.
func TestStatementPages(t *testing.T) {
	b := newBooks(t)
	b.postOn(1, "1000", "4000", 11) // before the statement
	for i := range 50 {
		lines := []string{line("4000", "credit", 1000+4*i)}
		for j := range 4 {
			lines = append(lines, line("1000", "debit", 300+i+j))
		}
		lines = append(lines, line("1000", "credit", 206))
		body := b.body("", lines...)
		b.mustPost(fmt.Sprint(i), strings.Replace(body, "2026-04-01", fmt.Sprintf("2026-04-%02d", 2+i*7%20), 1))
	}
	const dates = "from=2026-04-02&to=2026-04-21"
	end := b.asOf("1000", "2026-04-21").BalanceMinor
	whole := b.statement("1000", dates+"&limit=500")

	for _, tc := range []struct {
		query        string
		limit, pages int
	}{{"", 100, 3}, {"&limit=100", 100, 3}, {"&limit=50", 50, 5}, {"&limit=249", 249, 2}, {"&limit=250", 250, 1}, {"&limit=7", 7, 36}} {
		t.Run("limit"+tc.query, func(t *testing.T) {
			var lines []statementLineResponse
			running, pages, cursor := decode.Amount(11), 0, ""
			for {
				s := b.statement("1000", dates+tc.query+cursor)
				pages++
				if s.OpeningBalanceMinor != 11 {
					t.Errorf("page %d: opening balance %d, want 11", pages, s.OpeningBalanceMinor)
				}
				for _, l := range s.Lines {
					if l.Direction == "debit" {
						running += l.AmountMinor
					} else {
						running -= l.AmountMinor
					}
					if l.RunningBalanceMinor != running {
						t.Fatalf("page %d, line %+v: running balance is not %d", pages, l, running)
					}
				}
				lines = append(lines, s.Lines...)
				if s.NextCursor == nil {
					break
				}
				if len(s.Lines) != tc.limit || len(*s.NextCursor) > maxCursorLen {
					t.Fatalf("page %d: %d lines, cursor of %d characters", pages, len(s.Lines), len(*s.NextCursor))
				}
				cursor = "&cursor=" + url.QueryEscape(*s.NextCursor)
			}
			if pages != tc.pages || len(lines) != 250 || running != end {
				t.Errorf("%d pages, %d lines, last balance %d, want %d, 250, %d", pages, len(lines), running, tc.pages, end)
			}
			if toJSON(t, lines) != toJSON(t, whole.Lines) {
				t.Error("the pages together differ from the statement read at once")
			}
		})
	}
	for i, l := range whole.Lines[1:] {
		p := whole.Lines[i]
		if a, b := fmt.Sprintf("%s %s %06d", p.EffectiveDate, p.EntryID, p.LineNo), fmt.Sprintf("%s %s %06d", l.EffectiveDate, l.EntryID, l.LineNo); a >= b {
			t.Errorf("line %d (%s) is not before the next one (%s)", i, a, b)
		}
	}
}

// What a client sees when somebody posts while it is turning pages.
func TestStatementPagesWhilePosting(t *testing.T) {
	b := newBooks(t)
	for _, day := range []int{2, 4, 6} {
		b.postOn(day, "1000", "4000", 100)
	}
	const query = "from=2026-04-01&to=2026-04-30&limit=2"
	first := b.statement("1000", query)
	b.postOn(1, "1000", "4000", 1)  // sorts into the page already read
	b.postOn(5, "1000", "4000", 10) // sorts into the pages still to come
	second := b.statement("1000", query+"&cursor="+*first.NextCursor)

	if len(second.Lines) != 2 || second.Lines[0].RunningBalanceMinor != 210 || second.Lines[1].RunningBalanceMinor != 310 {
		t.Errorf("second page = %+v, want 210 and 310: it continues the first page", second.Lines)
	}
	if got := b.asOf("1000", "2026-04-30").BalanceMinor; got != 311 {
		t.Errorf("balance = %d, want 311", got)
	}
	if again := b.statement("1000", query); again.Lines[0].AmountMinor != 1 {
		t.Errorf("a new statement starts with %+v, want the late entry", again.Lines[0])
	}
}

func TestBalanceQueryValidation(t *testing.T) {
	b := newBooks(t)
	for range 2 {
		b.postOn(1, "1000", "4000", 1)
	}
	cursor := *b.statement("1000", "from=2026-04-01&to=2026-04-30&limit=1").NextCursor
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatal(err)
	}
	edited := func(old, replacement string) string {
		if !strings.Contains(string(raw), old) {
			t.Fatalf("cursor %s has no %s", raw, old)
		}
		return base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(raw), old, replacement, 1)))
	}

	const dates = "from=2026-04-01&to=2026-04-30"
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"balance?as_of=", []string{"query:as_of"}},
		{"balance?as_of=2026-02-29", []string{"query:as_of"}},
		{"balance?as_of=2026-4-1", []string{"query:as_of"}},
		{"balance?asof=2026-04-01", []string{"query:asof"}},
		{"balance?as_of=2026-04-01&as_of=2026-04-02", []string{"query:as_of"}},
		{"balance?as_of=%zz", []string{"query:"}},
		{"statement", []string{"query:from", "query:to"}},
		{"statement?from=x&to=2026-04-01", []string{"query:from"}},
		{"statement?from=2026-04-02&to=2026-04-01", []string{"query:to"}},
		{"statement?" + dates + "&limit=0", []string{"query:limit"}},
		{"statement?" + dates + "&limit=501", []string{"query:limit"}},
		{"statement?" + dates + "&limit=ten", []string{"query:limit"}},
		{"statement?" + dates + "&limit=99999999999999999999", []string{"query:limit"}},
		{"statement?" + dates + "&cursor=", []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=!!", []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=" + strings.Repeat("A", maxCursorLen+1), []string{"query:cursor"}},
		{"statement?from=2026-04-02&to=2026-04-30&cursor=" + cursor, []string{"query:cursor"}},
		{"statement?from=2026-04-01&to=2026-04-29&cursor=" + cursor, []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=" + edited(`"d":"2026-04-01"`, `"d":"2026-03-31"`), []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=" + edited(`"d":"2026-04-01"`, `"d":"2026-04-31"`), []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=" + edited(`"n":1`, `"n":0`), []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=" + edited(`"n":1`, `"n":2147483648`), []string{"query:cursor"}},
		{"statement?" + dates + "&cursor=" + edited(`"r":"1"`, `"r":1`), []string{"query:cursor"}},
	} {
		t.Run(tc.path[:min(len(tc.path), 60)], func(t *testing.T) {
			wantPointers(t, b.call(http.MethodGet, b.path("1000", tc.path), ""), tc.want...)
		})
	}
	// A cursor of another account.
	wantPointers(t, b.call(http.MethodGet, b.path("4000", "statement?"+dates+"&cursor="+cursor), ""), "query:cursor")
}

func TestBalancesOfOthersAreNotFound(t *testing.T) {
	b := newBooks(t)
	b.postOn(1, "1000", "4000", 1)
	other := b.other()
	noScope := b.client
	noScope.scopes = "ledger:write"
	for _, resource := range []string{"balance", "balance?as_of=2026-04-30", "statement?from=2026-04-01&to=2026-04-30"} {
		checkProblem(t, other.call(http.MethodGet, b.path("1000", resource), ""), problem.NotFound)
		checkProblem(t, b.call(http.MethodGet, "/v1/accounts/"+uuid.NewString()+"/"+resource, ""), problem.NotFound)
		checkProblem(t, b.call(http.MethodGet, "/v1/accounts/1000/"+resource, ""), problem.NotFound)
		checkProblem(t, noScope.call(http.MethodGet, b.path("1000", resource), ""), problem.Forbidden)
	}
}

// Results that do not fit in 64 bits are a 500 with their own log line,
// never a wrong number.
func TestBalanceOverflow(t *testing.T) {
	b := newBooks(t)
	logs := &syncBuffer{}
	b.srv = newChartServer(t, slog.New(slog.NewJSONHandler(logs, nil)))
	b.asApp(func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `update account_balances set credits_posted = $2, credits_pending = $2
			where account_id = $1`, b.accounts["1000"], int64(math.MaxInt64))
		return err
	})
	checkProblem(t, b.call(http.MethodGet, b.path("1000", "balance"), ""), problem.Internal)

	// Two postings that together pass the limit. The balance row refuses the
	// second one, so the lines are written directly.
	b.asApp(func(tx pgx.Tx) error {
		for range 2 {
			ctx, id := context.Background(), uuid.Must(uuid.NewV7())
			if _, err := tx.Exec(ctx, `insert into entries (id, tenant_id, ledger_id, kind, effective_date, content_hash, created_at, created_by)
				values ($1, $2, $3, 'post', '2026-04-01', sha256('test'), clock_timestamp(), 'test')`, id, b.tenant, b.ledger); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into entry_lines (tenant_id, entry_id, line_no, account_id, asset_code, direction, amount_minor, book, effective_date)
				values ($1, $2, 1, $3, 'INR', 'D', $5, 'P', '2026-04-01'), ($1, $2, 2, $4, 'INR', 'C', $5, 'P', '2026-04-01')`,
				b.tenant, id, b.accounts["1000"], b.accounts["4000"], int64(math.MaxInt64)); err != nil {
				return err
			}
		}
		return nil
	})
	for _, resource := range []string{"balance?as_of=2026-04-01", "statement?from=2026-04-02&to=2026-04-02", "statement?from=2026-04-01&to=2026-04-01"} {
		checkProblem(t, b.call(http.MethodGet, b.path("1000", resource), ""), problem.Internal)
	}

	n := 0
	for _, l := range logs.lines(t) {
		if l["msg"] == "balance does not fit in 64 bits" {
			n++
		}
	}
	if n != 4 {
		t.Errorf("%d overflow log lines, want 4", n)
	}
}

// The longest cursor there can be stays within the contract's 512.
func TestCursorLength(t *testing.T) {
	from, _ := ledger.ParseDate("2026-04-01")
	c, err := formatCursor(store.StatementInput{Account: uuid.Max, From: from, To: from}, store.StatementPosition{
		Date: from, EntryID: uuid.Max, LineNo: math.MaxInt32, Running: math.MinInt64, Opening: math.MinInt64,
	})
	if err != nil || len(c) > maxCursorLen {
		t.Errorf("cursor of %d characters, %v", len(c), err)
	}
}
