package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/store/db"
)

const (
	// KeyRetention is how long an idempotency key is remembered. The API
	// contract promises it, so it is not a setting.
	KeyRetention = 7 * 24 * time.Hour
	// purgePageSize is how many keys one statement of the purge looks at. It
	// bounds how long a request with a key of that page can wait for it.
	purgePageSize = 1000
)

// ErrPurgeRole: row-level security would hide the keys, and the purge would
// report success without deleting anything.
var ErrPurgeRole = errors.New("store: the purge must connect as bahi_maint, which bypasses row-level security")

// PurgeKeys deletes the idempotency keys of every tenant whose last claim is
// older than KeyRetention, and returns how many. conn must be logged in as
// bahi_maint; the application role cannot delete keys.
//
// It walks once through the table in primary key order, one page per
// transaction, so it never holds many locks and can run while the API is
// serving. If it stops halfway, the pages it finished stay purged and the next
// run does the rest.
func PurgeKeys(ctx context.Context, conn *pgx.Conn) (int64, error) {
	return purgeKeys(ctx, conn, purgePageSize)
}

func purgeKeys(ctx context.Context, conn *pgx.Conn, pageSize int32) (int64, error) {
	// Written here and not in queries, because sqlc does not know pg_roles.
	var bypasses bool
	if err := conn.QueryRow(ctx,
		`SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypasses); err != nil {
		return 0, wrap("read role", err)
	}
	if !bypasses {
		return 0, ErrPurgeRole
	}
	q := db.New(conn)
	var total int64
	// The zero id and the empty key sort before every key.
	next := db.PurgeKeysPageParams{AfterTenant: uuid.Nil, PageSize: pageSize, RetentionSeconds: KeyRetention.Seconds()}
	for {
		// A single statement outside a transaction block commits by itself.
		page, err := q.PurgeKeysPage(ctx, next)
		if errors.Is(err, pgx.ErrNoRows) {
			return total, nil
		}
		if err != nil {
			return total, fmt.Errorf("store: purge idempotency keys: %w", err)
		}
		total += page.Purged
		next.AfterTenant, next.AfterKey = page.TenantID, page.Key
	}
}
