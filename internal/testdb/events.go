package testdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/eventschema"
)

// maxEventErrors limits the report: one mistake usually spoils every event.
const maxEventErrors = 5

// checkEvents validates every event in the outbox of the database at url
// against the contract.
func checkEvents(ctx context.Context, url string) error {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return fmt.Errorf("check events: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	rows, err := conn.Query(ctx, `select event_id::text, payload::text from outbox order by seq`)
	if err != nil {
		return fmt.Errorf("check events: %w", err)
	}
	defer rows.Close()
	var invalid []error
	for rows.Next() && len(invalid) < maxEventErrors {
		var id, payload string
		if err := rows.Scan(&id, &payload); err != nil {
			return fmt.Errorf("check events: %w", err)
		}
		if err := eventschema.Validate([]byte(payload)); err != nil {
			invalid = append(invalid, fmt.Errorf("event %s does not fit the contract: %w\n%s", id, err, payload))
		}
	}
	// rows.Err tells a finished read from one that broke off halfway.
	return errors.Join(append(invalid, rows.Err())...)
}
