// Package dbmigrate applies the goose migrations in /migrations to a
// database. It is shared by cmd/bahi-migrate (make migrate) and
// internal/testdb, so tests and real databases get the same schema.
package dbmigrate

import (
	"context"
	"database/sql"
	"fmt"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/pressly/goose/v3"

	"github.com/pixmania2/bahi/migrations"
)

// Up connects to databaseURL and applies every migration not yet applied.
// The URL must name the role that owns the schema (bahi_owner), because
// whoever runs a CREATE TABLE owns the table.
//
// It returns the number of migrations it applied; 0 means the database was
// already up to date.
func Up(ctx context.Context, databaseURL string) (int, error) {
	// goose works on database/sql, so we open a database/sql handle through
	// pgx's adapter rather than a pgxpool.
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return 0, fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return 0, fmt.Errorf("load migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return 0, fmt.Errorf("apply migrations: %w", err)
	}
	return len(results), nil
}

// DownTo connects to databaseURL and rolls migrations back, newest first,
// until the database is at version (0 rolls back everything). It exists so
// tests can prove each migration's Down section reverses its Up section; the
// migration command does not expose it.
func DownTo(ctx context.Context, databaseURL string, version int64) error {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	if _, err := provider.DownTo(ctx, version); err != nil {
		return fmt.Errorf("roll back migrations: %w", err)
	}
	return nil
}
