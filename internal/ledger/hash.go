package ledger

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"slices"
)

// hashPrefix names the encoding. A changed encoding needs a new prefix, and
// old entries keep their v1 hash (spec H7).
const hashPrefix = "bahi-entry-v1"

// Hash returns the entry's content hash: SHA-256 over the canonical encoding
// of spec §5, which is
//
//	"bahi-entry-v1"
//	id, ledger_id               16 raw bytes each
//	kind                        text
//	effective_date              text, YYYY-MM-DD
//	description                 text
//	external_ref.system, .id    text each
//	reverses_entry_id           optional id
//	resolves_entry_id           optional id
//	number of lines             integer
//	then for each line, in line_no order:
//	  line_no                   integer
//	  account_id                16 raw bytes
//	  asset                     text
//	  direction                 text, "D" or "C"
//	  amount_minor              integer
//
// where an integer is 8 bytes big-endian; text is its length in bytes, as 4
// bytes big-endian, followed by the UTF-8 bytes; and an optional id is
// encoded like text, with length 16 and the raw bytes, or length 0 if
// absent. The lengths are what make the encoding unambiguous: without them,
// moving a letter from one field to the next would give the same bytes.
//
// Hash reads neither e.ContentHash nor ReversedBy and ResolvedBy. It never
// fails, so `bahi verify` can use it on an entry that has been damaged.
func Hash(e Entry) [32]byte {
	return sha256.Sum256(encode(e))
}

func encode(e Entry) []byte {
	b := []byte(hashPrefix)
	b = append(b, e.ID[:]...)
	b = append(b, e.LedgerID[:]...)
	b = appendText(b, string(e.Kind))
	b = appendText(b, e.EffectiveDate.String())
	b = appendText(b, e.Description)
	b = appendText(b, e.ExternalRef.System)
	b = appendText(b, e.ExternalRef.ID)
	b = appendOptionalID(b, e.Reverses)
	b = appendOptionalID(b, e.Resolves)

	lines := slices.Clone(e.Lines) // sorting works in place; leave the caller's order alone
	slices.SortStableFunc(lines, func(x, y Line) int { return cmp.Compare(x.LineNo, y.LineNo) })
	b = appendInt(b, int64(len(lines)))
	for _, l := range lines {
		b = appendInt(b, int64(l.LineNo))
		b = append(b, l.AccountID[:]...)
		b = appendText(b, l.Asset)
		b = appendText(b, string(l.Direction))
		b = appendInt(b, l.AmountMinor)
	}
	return b
}

func appendInt(b []byte, n int64) []byte {
	return binary.BigEndian.AppendUint64(b, uint64(n)) // #nosec G115 -- keeps the same 64 bits
}

func appendText(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s))) // #nosec G115 -- a request body is far below 4 GiB
	return append(b, s...)
}

func appendOptionalID(b []byte, id EntryID) []byte {
	if id.IsZero() {
		return appendText(b, "")
	}
	return appendText(b, string(id[:]))
}
