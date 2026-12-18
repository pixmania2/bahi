package testdb

import (
	"context"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/dbmigrate"
)

// Every migration applies to an empty database, `goose down` reverses all
// of them, and they apply again afterwards. It runs in a database of its own
// so the shared test database is never rolled back under other tests.
func TestMigrationsRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the database")
	}
	ctx := context.Background()
	const db = "bahi_roundtrip"

	// CREATE DATABASE needs a role with CREATEDB; only the superuser has it.
	superURL, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	super, err := pgx.Connect(ctx, superURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	if _, err := super.Exec(ctx, "create database "+db); err != nil {
		t.Fatal(err)
	}
	if err := runBootstrap(ctx, db); err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(roleURLs[Owner])
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + db
	ownerURL := u.String()

	if _, err := dbmigrate.Up(ctx, ownerURL); err != nil {
		t.Fatalf("up on an empty database: %v", err)
	}
	if n := countTables(t, ownerURL); n == 0 {
		t.Fatal("no tables after up")
	}
	if err := dbmigrate.DownTo(ctx, ownerURL, 0); err != nil {
		t.Fatalf("down: %v", err)
	}
	if n := countTables(t, ownerURL); n != 0 {
		t.Errorf("%d tables left after down, want 0", n)
	}
	if _, err := dbmigrate.Up(ctx, ownerURL); err != nil {
		t.Fatalf("up after down: %v", err)
	}
}

// countTables counts the tables in schema public other than goose's own
// version table.
func countTables(t *testing.T, dsn string) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var n int
	err = conn.QueryRow(ctx,
		`select count(*) from pg_tables where schemaname = 'public' and tablename <> 'goose_db_version'`).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
