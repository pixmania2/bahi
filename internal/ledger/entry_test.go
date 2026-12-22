package ledger

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
)

// Test names start with the id of the spec rule they check
// (docs/specs/W2-05-domain-rules.md).

// Synthetic ids: the last byte is a small number, the rest is zero.
func acct(n byte) AccountID { return AccountID{15: n} }
func entry(n byte) EntryID  { return EntryID{15: n} }

var (
	book      = LedgerID{15: 1}
	otherBook = LedgerID{15: 2}
)

// testAccounts has three INR accounts and two share accounts in book, and
// one INR account in otherBook. The other ledger reuses the code "cash".
func testAccounts() map[AccountID]Account {
	m := map[AccountID]Account{}
	for _, a := range []Account{
		{ID: acct(1), LedgerID: book, Code: "cash", Asset: "INR", Type: TypeAsset},
		{ID: acct(2), LedgerID: book, Code: "sales", Asset: "INR", Type: TypeIncome},
		{ID: acct(3), LedgerID: book, Code: "bank", Asset: "INR", Type: TypeAsset},
		{ID: acct(4), LedgerID: book, Code: "shares-a", Asset: "ACME", Type: TypeAsset},
		{ID: acct(5), LedgerID: book, Code: "shares-b", Asset: "ACME", Type: TypeLiability},
		{ID: acct(9), LedgerID: otherBook, Code: "cash", Asset: "INR", Type: TypeAsset},
		{ID: acct(10), LedgerID: otherBook, Code: "only-there", Asset: "INR", Type: TypeAsset},
	} {
		m[a.ID] = a
	}
	return m
}

func mustDate(t testing.TB, s string) Date {
	t.Helper()
	d, err := ParseDate(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func dr(id AccountID, amount int64) LineInput {
	return LineInput{AccountID: id, Direction: Debit, AmountMinor: amount}
}

func cr(id AccountID, amount int64) LineInput {
	return LineInput{AccountID: id, Direction: Credit, AmountMinor: amount}
}

// goodInput is a valid two-line post: debit cash 100, credit sales 100.
func goodInput(t testing.TB) EntryInput {
	return EntryInput{
		ID: entry(1), LedgerID: book, Kind: KindPost, EffectiveDate: mustDate(t, "2026-04-01"),
		Description: "cash sale", ExternalRef: ExternalRef{System: "shop", ID: "bill-1"},
		Lines: []LineInput{dr(acct(1), 100), cr(acct(2), 100)},
	}
}

func mustNew(t testing.TB, in EntryInput) Entry {
	t.Helper()
	e, err := NewEntry(in, testAccounts())
	if err != nil {
		t.Fatalf("NewEntry: %v", err)
	}
	return e
}

func problem(field, reason string) error {
	return ErrValidation{[]FieldProblem{{field, reason}}}
}

// wantErr compares errors by type and fields.
func wantErr(t *testing.T, got, want error) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("error = %#v\nwant    %#v", got, want)
	}
}

func TestNewEntry(t *testing.T) {
	nLines := func(n int) []LineInput { // n lines that balance, for n of 2 or more
		lines := []LineInput{dr(acct(1), int64(n-1))}
		for len(lines) < n {
			lines = append(lines, cr(acct(2), 1))
		}
		return lines
	}
	const exactlyOne = "must have exactly one of account_id and account_code"
	tests := []struct {
		name string
		edit func(*EntryInput)
		want error // nil means the entry is accepted
	}{
		{"V1 two lines", func(in *EntryInput) { in.Lines = nLines(2) }, nil},
		{"V1 500 lines", func(in *EntryInput) { in.Lines = nLines(500) }, nil},
		{"V1 no lines", func(in *EntryInput) { in.Lines = nil }, ErrInvalidEntry{"must have 2 to 500 lines, got 0"}},
		{"V1 one line", func(in *EntryInput) { in.Lines = in.Lines[:1] }, ErrInvalidEntry{"must have 2 to 500 lines, got 1"}},
		{"V1 501 lines", func(in *EntryInput) { in.Lines = nLines(501) }, ErrInvalidEntry{"must have 2 to 500 lines, got 501"}},

		{"V2 account by code", func(in *EntryInput) { in.Lines[0] = LineInput{AccountCode: "cash", Direction: Debit, AmountMinor: 100} }, nil},
		{"V2 no account", func(in *EntryInput) { in.Lines[1].AccountID = AccountID{} }, problem("lines/1", exactlyOne)},
		{"V2 id and code", func(in *EntryInput) { in.Lines[1].AccountCode = "sales" }, problem("lines/1", exactlyOne)},
		{"V2 no direction", func(in *EntryInput) { in.Lines[0].Direction = "" }, problem("lines/0/direction", "must be debit or credit")},
		{"V2 zero amount", func(in *EntryInput) { in.Lines[0].AmountMinor = 0 }, problem("lines/0/amount_minor", "must be greater than zero")},
		{"V2 negative amount", func(in *EntryInput) { in.Lines[0].AmountMinor = -5 }, problem("lines/0/amount_minor", "must be greater than zero")},

		{"V3 unknown id", func(in *EntryInput) { in.Lines[1].AccountID = acct(77) }, ErrUnknownAccount{Line: 2}},
		{"V3 unknown code", func(in *EntryInput) {
			in.Lines[1] = LineInput{AccountCode: "nope", Direction: Credit, AmountMinor: 100}
		}, ErrUnknownAccount{Line: 2}},
		{"V3 id in another ledger", func(in *EntryInput) { in.Lines[0].AccountID = acct(9) }, ErrUnknownAccount{Line: 1}},
		{"V3 code in another ledger", func(in *EntryInput) {
			in.Lines[0] = LineInput{AccountCode: "only-there", Direction: Debit, AmountMinor: 100}
		}, ErrUnknownAccount{Line: 1}},

		{"V5 two assets, each balanced", func(in *EntryInput) { in.Lines = append(in.Lines, dr(acct(4), 7), cr(acct(5), 7)) }, nil},
		{"V5 debits and credits differ", func(in *EntryInput) { in.Lines[1].AmountMinor = 99 }, ErrUnbalanced{"INR", 100, 99}},
		{"V5 second asset does not balance", func(in *EntryInput) { in.Lines = append(in.Lines, dr(acct(4), 7), cr(acct(5), 8)) }, ErrUnbalanced{"ACME", 7, 8}},
		{"V6 equal totals in different assets", func(in *EntryInput) { in.Lines = []LineInput{dr(acct(1), 7), cr(acct(5), 7)} }, ErrUnbalanced{"INR", 7, 0}},
		{"V7 sum is the largest int64", func(in *EntryInput) {
			in.Lines = []LineInput{dr(acct(1), math.MaxInt64-1), dr(acct(3), 1), cr(acct(2), math.MaxInt64)}
		}, nil},
		{"V7 sum overflows", func(in *EntryInput) {
			in.Lines = []LineInput{dr(acct(1), math.MaxInt64), dr(acct(3), 1), cr(acct(2), math.MaxInt64)}
		}, ErrInvalidEntry{"the amounts in INR add up to more than the largest amount allowed"}},

		{"V8 no date", func(in *EntryInput) { in.EffectiveDate = Date{} }, problem("effective_date", "is required")},
		{"V9 pending", func(in *EntryInput) { in.Kind = KindPending }, nil},
		{"V9 commit", func(in *EntryInput) { in.Kind = KindCommit }, problem("mode", "must be post or pending")},
		{"V9 void", func(in *EntryInput) { in.Kind = KindVoid }, problem("mode", "must be post or pending")},
		{"V9 no kind", func(in *EntryInput) { in.Kind = "" }, problem("mode", "must be post or pending")},
		{"V10 one account on both sides", func(in *EntryInput) { in.Lines = append(in.Lines, dr(acct(1), 5), cr(acct(1), 5)) }, nil},

		{"no external reference", func(in *EntryInput) { in.ExternalRef = ExternalRef{} }, nil},
		{"half an external reference", func(in *EntryInput) { in.ExternalRef.System = "" }, problem("external_ref", "must have both system and id")},
		{"no id", func(in *EntryInput) { in.ID = EntryID{} }, errNoID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := goodInput(t)
			tt.edit(&in)
			e, err := NewEntry(in, testAccounts())
			wantErr(t, err, tt.want)
			if err != nil && !reflect.DeepEqual(e, Entry{}) {
				t.Errorf("an error came with a non-empty entry: %+v", e)
			}
		})
	}
}

// V4, V11: the asset comes from the account, line numbers from the order.
func TestNewEntryResult(t *testing.T) {
	in := goodInput(t)
	in.Lines = []LineInput{
		{AccountCode: "shares-b", Direction: Credit, AmountMinor: 7},
		cr(acct(2), 100),
		{AccountCode: "cash", Direction: Debit, AmountMinor: 100}, // "cash" also exists in otherBook
		dr(acct(4), 7),
	}
	got := mustNew(t, in)
	want := Entry{
		ID: in.ID, LedgerID: book, Kind: KindPost, EffectiveDate: in.EffectiveDate,
		Description: "cash sale", ExternalRef: in.ExternalRef,
		Lines: []Line{
			{1, acct(5), "ACME", Credit, 7},
			{2, acct(2), "INR", Credit, 100},
			{3, acct(1), "INR", Debit, 100},
			{4, acct(4), "ACME", Debit, 7},
		},
	}
	want.ContentHash = Hash(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestNewEntryListsEveryProblem(t *testing.T) {
	in := EntryInput{ID: entry(1), LedgerID: book, Lines: []LineInput{{}}}
	_, err := NewEntry(in, testAccounts())
	var v ErrValidation
	if !errors.As(err, &v) {
		t.Fatalf("error = %v, want ErrValidation", err)
	}
	var fields []string
	for _, p := range v.Problems {
		fields = append(fields, p.Field)
	}
	if want := []string{"mode", "effective_date", "lines/0", "lines/0/direction", "lines/0/amount_minor"}; !slices.Equal(fields, want) {
		t.Errorf("fields = %v, want %v", fields, want)
	}
}

// V8: only real calendar dates, in one form.
func TestParseDate(t *testing.T) {
	for _, s := range []string{"2026-04-01", "2028-02-29", "0001-01-01", "9999-12-31"} {
		if d, err := ParseDate(s); err != nil || d.String() != s || d.IsZero() {
			t.Errorf("ParseDate(%q) = %q, %v", s, d, err)
		}
	}
	for _, s := range []string{"", "2026-02-29", "2026-13-01", "2026-4-1", "0000-01-01", "10000-01-01", "2026-04-01T00:00:00Z", " 2026-04-01"} {
		if d, err := ParseDate(s); err == nil || !d.IsZero() {
			t.Errorf("ParseDate(%q) = %q, %v; want an error", s, d, err)
		}
	}
}

func TestReverse(t *testing.T) {
	date := mustDate(t, "2026-05-02")
	post := mustNew(t, goodInput(t))
	pendingInput := goodInput(t)
	pendingInput.Kind = KindPending
	pending := mustNew(t, pendingInput)
	commit, err := Commit(entry(2), pending, date, "")
	if err != nil {
		t.Fatal(err)
	}
	void, err := Void(entry(3), pending, "")
	if err != nil {
		t.Fatal(err)
	}
	reversal, err := Reverse(entry(4), post, date, "")
	if err != nil {
		t.Fatal(err)
	}
	reversed := post
	reversed.ReversedBy = entry(4)

	tests := []struct {
		name     string
		original Entry
		date     Date
		want     error
	}{
		{"X1 post", post, date, nil},
		{"X1 commit", commit, date, nil},
		{"X1 pending", pending, date, ErrNotReversible{}},
		{"X1 void", void, date, ErrNotReversible{}},
		{"X1 reversal", reversal, date, ErrNotReversible{}},
		{"X2 already reversed", reversed, date, ErrAlreadyReversed{entry(4)}},
		{"X4 no date", post, Date{}, problem("effective_date", "is required")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Reverse(entry(8), tt.original, tt.date, "")
			wantErr(t, err, tt.want)
		})
	}
	if _, err := Reverse(EntryID{}, post, date, ""); !errors.Is(err, errNoID) {
		t.Errorf("no id: %v", err)
	}

	// X3, X4, X5: the whole result.
	want := Entry{
		ID: entry(4), LedgerID: book, Kind: KindPost, EffectiveDate: date,
		Description: "Reversal of 00000000-0000-0000-0000-000000000001",
		Reverses:    entry(1),
		Lines:       []Line{{1, acct(1), "INR", Credit, 100}, {2, acct(2), "INR", Debit, 100}},
	}
	want.ContentHash = Hash(want)
	if !reflect.DeepEqual(reversal, want) {
		t.Errorf("got  %+v\nwant %+v", reversal, want)
	}
	if post.Lines[0].Direction != Debit {
		t.Error("Reverse changed the original's lines")
	}
	if e, _ := Reverse(entry(8), post, date, "wrong party"); e.Description != "wrong party" {
		t.Errorf("X5: description = %q", e.Description)
	}
}

func TestCommitAndVoid(t *testing.T) {
	date := mustDate(t, "2026-05-02")
	post := mustNew(t, goodInput(t))
	in := goodInput(t)
	in.Kind = KindPending
	pending := mustNew(t, in)
	resolved := pending
	resolved.ResolvedBy = entry(6)

	commit := func(id EntryID, p Entry) (Entry, error) { return Commit(id, p, date, "settled") }
	void := func(id EntryID, p Entry) (Entry, error) { return Void(id, p, "cancelled") }
	for name, resolve := range map[string]func(EntryID, Entry) (Entry, error){"commit": commit, "void": void} {
		t.Run(name, func(t *testing.T) {
			_, err := resolve(entry(2), pending)
			wantErr(t, err, nil)
			_, err = resolve(entry(2), post) // C1
			wantErr(t, err, ErrNotPending{})
			_, err = resolve(entry(2), resolved) // C2
			wantErr(t, err, ErrAlreadyResolved{entry(6)})
			_, err = resolve(EntryID{}, pending)
			wantErr(t, err, errNoID)
		})
	}
	_, err := Commit(entry(2), pending, Date{}, "") // C3
	wantErr(t, err, problem("effective_date", "is required"))

	// C3, C5: the commit copies the lines and has its own date.
	got, _ := commit(entry(2), pending)
	want := Entry{
		ID: entry(2), LedgerID: book, Kind: KindCommit, EffectiveDate: date,
		Description: "settled", Resolves: entry(1), Lines: pending.Lines,
	}
	want.ContentHash = Hash(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("commit\ngot  %+v\nwant %+v", got, want)
	}
	if &got.Lines[0] == &pending.Lines[0] {
		t.Error("the commit shares memory with the pending entry's lines")
	}

	// C4, C5: the void has no lines and the pending entry's date.
	got, _ = void(entry(3), pending)
	want = Entry{
		ID: entry(3), LedgerID: book, Kind: KindVoid, EffectiveDate: pending.EffectiveDate,
		Description: "cancelled", Resolves: entry(1),
	}
	want.ContentHash = Hash(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("void\ngot  %+v\nwant %+v", got, want)
	}
}

func TestIDStrings(t *testing.T) {
	raw := [16]byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0x7c, 0xde, 0x8f, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd}
	const want = "01234567-89ab-7cde-8f01-23456789abcd"
	for _, id := range []fmt.Stringer{LedgerID(raw), AccountID(raw), EntryID(raw)} {
		if id.String() != want {
			t.Errorf("%T = %s, want %s", id, id, want)
		}
	}
}

func TestErrorMessages(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000001"
	cause := errors.New("cause")
	for _, tt := range []struct {
		err  error
		want string
	}{
		{ErrValidation{[]FieldProblem{{"a", "is bad"}, {"b", "is worse"}}}, "ledger: validation failed: a is bad; b is worse"},
		{ErrInvalidEntry{"too long"}, "ledger: invalid entry: too long"},
		{ErrUnknownAccount{3}, "ledger: line 3: unknown account"},
		{ErrUnbalanced{"INR", 2, 1}, "ledger: unbalanced in INR: debits 2, credits 1"},
		{ErrLimitExceeded{acct(1), 2}, "ledger: line 2: limit exceeded on account " + id},
		{ErrAccountClosed{acct(1)}, "ledger: account " + id + " is closed"},
		{ErrNotReversible{}, "ledger: entry cannot be reversed"},
		{ErrAlreadyReversed{entry(1)}, "ledger: entry is already reversed by " + id},
		{ErrNotPending{}, "ledger: entry is not pending"},
		{ErrAlreadyResolved{entry(1)}, "ledger: entry is already resolved by " + id},
		{ErrInternal{Reason: "oops"}, "ledger: internal: oops"},
		{ErrInternal{"oops", cause}, "ledger: internal: oops: cause"},
	} {
		if tt.err.Error() != tt.want {
			t.Errorf("%T: %q, want %q", tt.err, tt.err, tt.want)
		}
	}
	if !errors.Is(ErrInternal{"oops", cause}, cause) {
		t.Error("ErrInternal does not unwrap to its cause")
	}
}
