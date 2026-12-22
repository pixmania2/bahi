package ledger

import (
	"encoding/hex"
	"strings"
	"testing"
)

// H2 to H4: one entry's exact bytes, written out by hand from the spec, and
// their SHA-256, computed outside Go (Python's hashlib). If this test fails,
// the encoding has changed and every stored hash is wrong: do not update the
// values, introduce bahi-entry-v2 (H7).
func TestHashKnownValue(t *testing.T) {
	e := Entry{
		ID: entry(4), LedgerID: LedgerID{15: 1}, Kind: KindPost,
		EffectiveDate: mustDate(t, "2026-05-02"),
		Description:   "₹ back",
		Reverses:      entry(1),
		Lines: []Line{
			{1, acct(1), "INR", Credit, 100},
			{2, acct(2), "INR", Debit, 100},
		},
	}
	encoded := strings.Join([]string{
		"626168692d656e7472792d7631",                    // bahi-entry-v1
		"00000000000000000000000000000004",              // id
		"00000000000000000000000000000001",              // ledger_id
		"00000004" + "706f7374",                         // kind: post
		"0000000a" + "323032362d30352d3032",             // effective_date: 2026-05-02
		"00000008" + "e282b9206261636b",                 // description: the rupee sign is 3 bytes
		"00000000",                                      // external_ref.system: absent
		"00000000",                                      // external_ref.id: absent
		"00000010" + "00000000000000000000000000000001", // reverses_entry_id: length 16, raw bytes
		"00000000",         // resolves_entry_id: absent
		"0000000000000002", // number of lines

		"0000000000000001",                 // line_no
		"00000000000000000000000000000001", // account_id
		"00000003" + "494e52",              // asset: INR
		"00000001" + "43",                  // direction: C
		"0000000000000064",                 // amount_minor: 100

		"0000000000000002",
		"00000000000000000000000000000002",
		"00000003" + "494e52",
		"00000001" + "44", // direction: D
		"0000000000000064",
	}, "")
	if got := hex.EncodeToString(encode(e)); got != encoded {
		t.Errorf("encoding\ngot  %s\nwant %s", got, encoded)
	}
	const sum = "5d7d9d5adf39fdf0da6d7016e8a84056cc1f8ae8ddfb710dbe8a863dd9262432"
	if h := Hash(e); hex.EncodeToString(h[:]) != sum {
		t.Errorf("hash = %x, want %s", h, sum)
	}
}

// The length prefixes keep neighbouring fields apart.
func TestHashFieldBoundaries(t *testing.T) {
	a := Hash(Entry{ExternalRef: ExternalRef{System: "ab", ID: "c"}})
	b := Hash(Entry{ExternalRef: ExternalRef{System: "a", ID: "bc"}})
	if a == b {
		t.Error("moving a letter between two fields gives the same hash")
	}
	if Hash(Entry{Reverses: entry(1)}) == Hash(Entry{Resolves: entry(1)}) {
		t.Error("a reversal and a resolution of the same entry give the same hash")
	}
}
