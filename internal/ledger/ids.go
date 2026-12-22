package ledger

import "encoding/hex"

// The id types below are UUIDs as 16 raw bytes. They are separate types, so
// the compiler refuses an AccountID where an EntryID is expected.
//
// They are declared here instead of using uuid.UUID because
// github.com/google/uuid imports database/sql/driver, and this package may
// not depend on a database package (issue W2-05). uuid.UUID is also a
// [16]byte, so the store converts with ledger.EntryID(u) and uuid.UUID(id),
// which copies the bytes and cannot fail.
type (
	// LedgerID identifies a ledger.
	LedgerID [16]byte
	// AccountID identifies an account.
	AccountID [16]byte
	// EntryID identifies an entry. The zero EntryID means "no entry".
	EntryID [16]byte
)

// String returns the canonical 36-character UUID form.
func (id LedgerID) String() string { return formatUUID(id) }

// String returns the canonical 36-character UUID form.
func (id AccountID) String() string { return formatUUID(id) }

// String returns the canonical 36-character UUID form.
func (id EntryID) String() string { return formatUUID(id) }

// IsZero reports whether id is absent.
func (id EntryID) IsZero() bool { return id == EntryID{} }

func formatUUID(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
