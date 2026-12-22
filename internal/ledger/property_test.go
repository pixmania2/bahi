package ledger

import (
	"errors"
	"maps"
	"math"
	"reflect"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

// genInput draws a request over testAccounts. Half of the time each asset is
// made to balance; the rest is left as drawn and is mostly refused.
func genInput(t *rapid.T) EntryInput {
	accounts := testAccounts()
	amount := rapid.OneOf(rapid.Int64Range(1, 100), rapid.Int64Range(-1, math.MaxInt64))
	in := EntryInput{
		ID:            entry(1),
		LedgerID:      book,
		Kind:          rapid.SampledFrom([]Kind{KindPost, KindPending}).Draw(t, "kind"),
		EffectiveDate: Date{"2026-04-01"},
	}
	for range rapid.IntRange(0, 6).Draw(t, "lines") {
		in.Lines = append(in.Lines, LineInput{
			AccountID:   acct(rapid.SampledFrom([]byte{1, 1, 2, 2, 3, 4, 5, 9}).Draw(t, "account")),
			Direction:   rapid.SampledFrom([]Direction{Debit, Credit}).Draw(t, "direction"),
			AmountMinor: amount.Draw(t, "amount"),
		})
	}
	if rapid.Bool().Draw(t, "mirror") {
		partner := map[string]AccountID{"INR": acct(2), "ACME": acct(5)}
		for _, l := range slices.Clone(in.Lines) {
			l.AccountID = partner[accounts[l.AccountID].Asset]
			if l.Direction == Debit {
				l.Direction = Credit
			} else {
				l.Direction = Debit
			}
			in.Lines = append(in.Lines, l)
		}
	}
	return in
}

// genBalance draws a row that satisfies its own limit flags.
func genBalance(t *rapid.T) Balance {
	total := rapid.Int64Range(0, 1000)
	b := Balance{
		DebitsPosted:   total.Draw(t, "debits_posted"),
		CreditsPosted:  total.Draw(t, "credits_posted"),
		DebitsPending:  total.Draw(t, "debits_pending"),
		CreditsPending: total.Draw(t, "credits_pending"),
		Version:        total.Draw(t, "version"),
	}
	b.LimitDebits = b.DebitsPosted+b.DebitsPending <= b.CreditsPosted && rapid.Bool().Draw(t, "limit_debits")
	b.LimitCredits = b.CreditsPosted+b.CreditsPending <= b.DebitsPosted && rapid.Bool().Draw(t, "limit_credits")
	return b
}

func genBalances(t *rapid.T) map[AccountID]Balance {
	m := map[AccountID]Balance{}
	for n := byte(1); n <= 5; n++ {
		m[acct(n)] = genBalance(t)
	}
	return m
}

// V5: any input is refused or gives an entry that balances per asset.
func TestNewEntryBalancesProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		e, err := NewEntry(genInput(t), testAccounts())
		if err != nil {
			return
		}
		net := map[string]int64{}
		for _, l := range e.Lines {
			// Wrapping past the end of int64 is harmless here: NewEntry has
			// bounded both sums, so equal sums still cancel to exactly zero.
			if l.Direction == Debit {
				net[l.Asset] += l.AmountMinor
			} else {
				net[l.Asset] -= l.AmountMinor
			}
		}
		for asset, n := range net {
			if n != 0 {
				t.Fatalf("%s is out by %d in %+v", asset, n, e.Lines)
			}
		}
	})
}

// checkStep asserts what must hold after every successful Apply: no negative
// total, posted totals never smaller (A10), limits kept (A5, A6), and the
// version one higher (A9).
func checkStep(t *rapid.T, before, after map[AccountID]Balance) {
	for id, b := range after {
		old := before[id]
		if b.DebitsPosted < old.DebitsPosted || b.CreditsPosted < old.CreditsPosted {
			t.Fatalf("a posted total fell: %+v to %+v", old, b)
		}
		if min(b.DebitsPosted, b.CreditsPosted, b.DebitsPending, b.CreditsPending) < 0 {
			t.Fatalf("negative total: %+v", b)
		}
		if b.LimitDebits && b.DebitsPosted+b.DebitsPending > b.CreditsPosted ||
			b.LimitCredits && b.CreditsPosted+b.CreditsPending > b.DebitsPosted {
			t.Fatalf("limit broken: %+v", b)
		}
		if b.Version != old.Version+1 {
			t.Fatalf("version went from %d to %d", old.Version, b.Version)
		}
	}
}

// merge returns the full set of rows after an Apply.
func merge(rows, changed map[AccountID]Balance) map[AccountID]Balance {
	out := maps.Clone(rows)
	maps.Copy(out, changed)
	return out
}

// A post or pending entry, and then the commit or void of a pending one,
// keep every balance rule. A6 is proved here: commit and void never check
// limits, and checkStep finds them kept.
func TestApplyProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		e, err := NewEntry(genInput(t), testAccounts())
		if err != nil {
			return
		}
		rows := genBalances(t)
		changed, err := Apply(e.Kind, e.Lines, rows)
		if err != nil {
			return
		}
		checkStep(t, rows, changed)
		if e.Kind != KindPending {
			return
		}

		reserved := merge(rows, changed)
		resolution := rapid.SampledFrom([]Kind{KindCommit, KindVoid}).Draw(t, "resolution")
		changed, err = Apply(resolution, e.Lines, reserved)
		if err != nil {
			t.Fatalf("%s after a successful pending: %v", resolution, err)
		}
		checkStep(t, reserved, changed)

		// Pending then void is as if nothing happened; pending then commit
		// is the same as a plain post. Only the versions differ.
		want := map[AccountID]Balance{}
		if resolution == KindCommit {
			unlimited := map[AccountID]Balance{}
			for id, b := range rows {
				b.LimitDebits, b.LimitCredits = false, false
				unlimited[id] = b
			}
			if want, err = Apply(KindPost, e.Lines, unlimited); err != nil {
				t.Fatal(err)
			}
		} else {
			for id := range changed {
				want[id] = rows[id]
			}
		}
		for id, got := range changed {
			w := want[id]
			w.Version, w.LimitDebits, w.LimitCredits = got.Version, got.LimitDebits, got.LimitCredits
			if got != w {
				t.Fatalf("pending then %s: got %+v, want %+v", resolution, got, w)
			}
		}
	})
}

// X7: an entry followed by its reversal leaves every net balance unchanged.
func TestReverseProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := genInput(t)
		in.Kind = KindPost
		e, err := NewEntry(in, testAccounts())
		if err != nil {
			return
		}
		rows := genBalances(t)
		changed, err := Apply(e.Kind, e.Lines, rows)
		if err != nil {
			return
		}
		after := merge(rows, changed)
		rev, err := Reverse(entry(2), e, e.EffectiveDate, "")
		if err != nil {
			t.Fatal(err)
		}
		changed, err = Apply(rev.Kind, rev.Lines, after)
		if err != nil {
			// Doubling huge totals can overflow. Limits cannot fail: the
			// reversal returns each account to a net balance that was
			// allowed, and genBalance's pending totals did not move.
			var tooLarge ErrInvalidEntry
			if !errors.As(err, &tooLarge) {
				t.Fatalf("reversal refused: %v", err)
			}
			return
		}
		checkStep(t, after, changed)
		for id, b := range changed {
			if got, want := b.DebitsPosted-b.CreditsPosted, rows[id].DebitsPosted-rows[id].CreditsPosted; got != want {
				t.Fatalf("account %s: net %d, want %d", id, got, want)
			}
		}
	})
}

// H6: the hash is stable, and changes when any single hashed field changes.
func TestHashProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := func(label string) (out [16]byte) {
			copy(out[:], rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, label))
			return out
		}
		e := Entry{
			ID: id("id"), LedgerID: id("ledger"),
			Kind:          rapid.SampledFrom([]Kind{KindPost, KindPending, KindCommit, KindVoid}).Draw(t, "kind"),
			EffectiveDate: Date{"2026-04-01"},
			Description:   rapid.String().Draw(t, "description"),
			ExternalRef:   ExternalRef{rapid.String().Draw(t, "system"), rapid.String().Draw(t, "ref")},
			Reverses:      id("reverses"), Resolves: id("resolves"),
		}
		for i := range rapid.IntRange(1, 5).Draw(t, "lines") {
			e.Lines = append(e.Lines, Line{i + 1, id("account"), rapid.String().Draw(t, "asset"),
				rapid.SampledFrom([]Direction{Debit, Credit}).Draw(t, "direction"), rapid.Int64().Draw(t, "amount")})
		}
		h := Hash(e)
		clone := e
		clone.Lines = slices.Clone(e.Lines)
		if Hash(clone) != h {
			t.Fatal("the hash of a copy differs")
		}
		clone.Lines = rapid.Permutation(e.Lines).Draw(t, "shuffled")
		if Hash(clone) != h {
			t.Fatal("the hash depends on the order in memory, not on line_no")
		}

		i := rapid.IntRange(0, len(e.Lines)-1).Draw(t, "line")
		change := rapid.SampledFrom(hashedFields).Draw(t, "field")
		clone.Lines = slices.Clone(e.Lines)
		change.edit(&clone, &clone.Lines[i])
		if Hash(clone) == h {
			t.Fatalf("changing %s did not change the hash", change.name)
		}
	})
}

// hashedFields has one change per field of H3 and H4.
var hashedFields = []struct {
	name string
	edit func(*Entry, *Line)
}{
	{"id", func(e *Entry, _ *Line) { e.ID[3] ^= 1 }},
	{"ledger_id", func(e *Entry, _ *Line) { e.LedgerID[3] ^= 1 }},
	{"kind", func(e *Entry, _ *Line) { e.Kind += "x" }},
	{"effective_date", func(e *Entry, _ *Line) { e.EffectiveDate = Date{"2026-04-02"} }},
	{"description", func(e *Entry, _ *Line) { e.Description += "x" }},
	{"external_ref.system", func(e *Entry, _ *Line) { e.ExternalRef.System += "x" }},
	{"external_ref.id", func(e *Entry, _ *Line) { e.ExternalRef.ID += "x" }},
	{"reverses_entry_id", func(e *Entry, _ *Line) { e.Reverses[3] ^= 1 }},
	{"resolves_entry_id", func(e *Entry, _ *Line) { e.Resolves[3] ^= 1 }},
	{"line_no", func(_ *Entry, l *Line) { l.LineNo += 100 }},
	{"account_id", func(_ *Entry, l *Line) { l.AccountID[3] ^= 1 }},
	{"asset", func(_ *Entry, l *Line) { l.Asset += "x" }},
	{"direction", func(_ *Entry, l *Line) { l.Direction += "x" }},
	{"amount_minor", func(_ *Entry, l *Line) { l.AmountMinor ^= 1 }},
	{"line count", func(e *Entry, _ *Line) { e.Lines = append(e.Lines, Line{LineNo: 50}) }},
}

// Every field of Entry and Line is hashed or is on the short list of fields
// that must not be. A new field fails here until someone decides which.
func TestHashCoversEveryField(t *testing.T) {
	fields := func(v any) []string {
		var out []string
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			out = append(out, f.Name)
		}
		return out
	}
	hashed := []string{"ID", "LedgerID", "Kind", "EffectiveDate", "Description", "ExternalRef", "Reverses", "Resolves", "Lines"}
	notHashed := []string{"ContentHash", "ReversedBy", "ResolvedBy"}
	if got := fields(Entry{}); !slices.Equal(got, append(hashed, notHashed...)) {
		t.Errorf("Entry has fields %v", got)
	}
	if got := fields(Line{}); !slices.Equal(got, []string{"LineNo", "AccountID", "Asset", "Direction", "AmountMinor"}) {
		t.Errorf("Line has fields %v", got)
	}

	e := mustNew(t, goodInput(t))
	e.ContentHash, e.ReversedBy, e.ResolvedBy = [32]byte{1}, entry(8), entry(9) // H5
	if Hash(e) != mustNew(t, goodInput(t)).ContentHash {
		t.Error("the hash depends on a field that is not hashed")
	}
}
