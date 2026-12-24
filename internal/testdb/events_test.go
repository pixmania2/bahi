package testdb

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The check that runs after every package's tests must find a bad event. It
// has its own database, because Start checks the shared one.
func TestCheckEventsFindsAnInvalidEvent(t *testing.T) {
	ctx := context.Background()
	urls := NewDatabase(t, "invalid_event")
	if err := checkEvents(ctx, urls[Verify]); err != nil {
		t.Fatalf("empty outbox: %v", err)
	}

	conn, err := pgx.Connect(ctx, urls[Owner])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tenant, event := uuid.New(), uuid.New()
	if _, err := conn.Exec(ctx, `insert into tenants (id, name) values ($1, 'tenant')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `insert into outbox (event_id, tenant_id, topic, partition_key, type, subject, payload)
		values ($1, $2, 'ledger.entries.v1', 'k', 'ledger.entry.posted.v1', 's', '{"specversion":"1.0"}')`, event, tenant); err != nil {
		t.Fatal(err)
	}
	if err := checkEvents(ctx, urls[Verify]); err == nil || !strings.Contains(err.Error(), event.String()) {
		t.Errorf("error %v does not name event %s", err, event)
	}
}
