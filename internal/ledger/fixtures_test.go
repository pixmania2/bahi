package ledger

import (
	"os/exec"
	"strings"
	"testing"
)

// chart returns the in-smb-trading accounts plus one customer and one
// supplier, by id, and the id of each code.
func chart(t *testing.T) (map[AccountID]Account, map[string]AccountID) {
	t.Helper()
	tmpl, ok := TemplateByName("in-smb-trading")
	if !ok {
		t.Fatal("no in-smb-trading template")
	}
	specs := append(tmpl.Accounts[:len(tmpl.Accounts):len(tmpl.Accounts)], // full slice expression: append must copy
		AccountSpec{Code: "1400:cust-a", Type: TypeAsset, Asset: "INR"},
		AccountSpec{Code: "2100:supp-b", Type: TypeLiability, Asset: "INR"},
	)
	accounts, ids := map[AccountID]Account{}, map[string]AccountID{}
	for i, s := range specs {
		id := acct(byte(i + 1))
		accounts[id] = Account{ID: id, LedgerID: book, Code: s.Code, Asset: s.Asset, Type: s.Type, Flags: s.Flags}
		ids[s.Code] = id
	}
	return accounts, ids
}

// TestPostingRules posts every row of docs/reference/from-accounting-product.md
// §3 in order, with synthetic amounts in paise, and then compares the trial
// balance with one worked out by hand.
func TestPostingRules(t *testing.T) {
	const cust, supp = "1400:cust-a", "2100:supp-b"
	type side map[string]int64
	rows := []struct {
		name            string
		debits, credits side
		reverseOf       string // set instead of the lines for a reversal
	}{
		{name: "opening balances",
			debits: side{"1200": 50000, "1000": 20000, "1010": 130000}, credits: side{"3000": 200000}},
		{name: "purchase, rounded up",
			debits: side{"1200": 10003, "1310": 900, "1311": 901, "5900": 96}, credits: side{supp: 11900}},
		{name: "purchase, rounded down",
			debits: side{"1200": 10003, "1312": 1801}, credits: side{supp: 11800, "5900": 4}},
		{name: "sales bill, rounded up",
			debits: side{cust: 23700}, credits: side{"4000": 20005, "2310": 1800, "2311": 1801, "5900": 94}},
		{name: "sales bill, cost side",
			debits: side{"5000": 15000}, credits: side{"1200": 15000}},
		{name: "sales bill, rounded down, inter-state",
			debits: side{cust: 11800, "5900": 6}, credits: side{"4000": 10005, "2312": 1801}},
		{name: "sales return",
			debits: side{"4010": 1000, "2310": 90, "2311": 90}, credits: side{cust: 1180}},
		{name: "sales return, good stock back",
			debits: side{"1200": 700}, credits: side{"5000": 700}},
		{name: "purchase return",
			debits: side{supp: 1200}, credits: side{"1200": 1000, "1310": 90, "1311": 90, "5900": 20}},
		{name: "receipt from party",
			debits: side{"1010": 9900, "5200": 100}, credits: side{cust: 10000}},
		{name: "payment to party",
			debits: side{supp: 8000}, credits: side{"1010": 7950, "4200": 50}},
		{name: "cheque bounced", reverseOf: "receipt from party"},
		{name: "stock written off",
			debits: side{"5100": 300}, credits: side{"1200": 300}},
		{name: "stock found",
			debits: side{"1200": 40}, credits: side{"5100": 40}},
		{name: "manual journal voucher",
			debits: side{"1000": 2500}, credits: side{"1010": 2500}},
	}

	accounts, ids := chart(t)
	balances := map[AccountID]Balance{}
	for id := range accounts {
		balances[id] = Balance{}
	}
	posted := map[string]Entry{}
	for i, r := range rows {
		id := entry(byte(i + 1))
		var e Entry
		var err error
		if r.reverseOf != "" {
			e, err = Reverse(id, posted[r.reverseOf], mustDate(t, "2026-04-20"), "")
		} else {
			in := EntryInput{ID: id, LedgerID: book, Kind: KindPost, EffectiveDate: mustDate(t, "2026-04-10")}
			for code, amount := range r.debits {
				in.Lines = append(in.Lines, LineInput{AccountCode: code, Direction: Debit, AmountMinor: amount})
			}
			for code, amount := range r.credits {
				in.Lines = append(in.Lines, LineInput{AccountCode: code, Direction: Credit, AmountMinor: amount})
			}
			e, err = NewEntry(in, accounts)
		}
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		posted[r.name] = e
		changed, err := Apply(e.Kind, e.Lines, balances)
		if err != nil {
			t.Fatalf("%s: %v", r.name, err)
		}
		for id, b := range changed {
			balances[id] = b
		}
	}

	// Net debit balance per account; a credit balance is negative.
	want := map[string]int64{
		"1000": 20000 + 2500,
		"1010": 130000 + 9900 - 7950 - 9900 - 2500, // the bounced 9900 is back out
		"1200": 50000 + 10003 + 10003 - 15000 + 700 - 1000 - 300 + 40,
		"1310": 900 - 90,
		"1311": 901 - 90,
		"1312": 1801,
		cust:   23700 + 11800 - 1180, // owes the bounced 10000 again
		supp:   -11900 - 11800 + 1200 + 8000,
		"2310": -1800 + 90,
		"2311": -1801 + 90,
		"2312": -1801,
		"3000": -200000,
		"4000": -20005 - 10005,
		"4010": 1000,
		"4200": -50,
		"5000": 15000 - 700,
		"5100": 300 - 40,
		"5900": 96 - 4 - 94 + 6 - 20,
		// 1999, 4100 and 5200 end at zero.
	}
	var sum int64
	for code, id := range ids {
		got := balances[id].DebitsPosted - balances[id].CreditsPosted
		if got != want[code] {
			t.Errorf("trial balance %s = %d, want %d", code, got, want[code])
		}
		sum += got
	}
	if sum != 0 {
		t.Errorf("trial balance sums to %d, want 0", sum)
	}
}

// The package may depend only on the standard library and internal/money,
// and on no database or HTTP package, directly or through another import.
func TestImports(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const module = "github.com/pixmania2/bahi/internal/"
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 10 {
		t.Fatalf("go list gave only %d packages: %q", len(lines), out)
	}
	for _, line := range lines {
		path, standard, _ := strings.Cut(line, " ")
		switch {
		case path == module+"ledger", path == module+"money":
		case standard != "true":
			t.Errorf("imports %s", path)
		case path == "net", strings.HasPrefix(path, "net/"), strings.HasPrefix(path, "database/"):
			t.Errorf("imports %s", path)
		}
	}
}
