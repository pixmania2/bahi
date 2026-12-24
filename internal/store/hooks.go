package store

import "context"

// Hooks lets the fault tests (tests/fault, W5-02) act at the two moments that
// decide what a retry finds. Only tests set Config.Hooks. The service leaves it
// nil, and then the only cost is one nil check at each point.
//
// Both methods run on the goroutine of the request, which waits for them.
// They run only when an attempt does the work, not for a replay. BeforeCommit
// runs again if the Serializable strategy runs the mutation again.
type Hooks interface {
	// BeforeCommit runs when the entry, its event and the stored response are
	// written, and the next thing sent to the database is COMMIT. backendPID
	// is the PostgreSQL process that holds the transaction.
	BeforeCommit(ctx context.Context, backendPID uint32)
	// AfterCommit runs when the database has confirmed the COMMIT and nothing
	// has been sent to the client yet.
	AfterCommit(ctx context.Context)
}
