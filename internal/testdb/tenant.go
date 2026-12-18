package testdb

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// NewTenant inserts a fresh tenant and returns its id, so each test works in
// its own tenant and tests never see each other's rows.
//
// It inserts as bahi_owner: the application role may only read tenants
// (tenants are created by an operator command, W2-01), and the tenants table
// has no row-level security because it is the list of tenants itself.
//
// In -short mode NewTenant skips the calling test.
func NewTenant(tb testing.TB) uuid.UUID {
	tb.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		tb.Fatalf("testdb: new tenant id: %v", err)
	}
	// The name only has to be unique; the id makes it so.
	_, err = Pool(tb, Owner).Exec(context.Background(),
		`insert into tenants (id, name) values ($1, $2)`, id, "test-tenant-"+id.String())
	if err != nil {
		tb.Fatalf("testdb: insert tenant: %v", err)
	}
	return id
}
