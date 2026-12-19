package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/store/db"
)

// Environment variables read by `bahi admin`.
const (
	envAdminDatabaseURL = "BAHI_ADMIN_DATABASE_URL" // owner-level connection (bahi_owner)
	envKeyPepper        = "BAHI_KEY_PEPPER"         // secret mixed into every key hash
)

// adminTimeout bounds one admin command, connection included.
const adminTimeout = 30 * time.Second

// PostgreSQL error codes (SQLSTATE) the admin commands translate.
const (
	uniqueViolation     = "23505"
	foreignKeyViolation = "23503"
)

// runAdmin runs `bahi admin <sub-command> [flags]`.
//
// Results go to stdout (a tenant id, or a key id and the key); messages and
// errors go to stderr. The key is written only to stdout, once.
func runAdmin(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		adminUsage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "-help", "--help", "help":
		adminUsage(stdout)
		return exitOK
	case "create-tenant":
		return createTenant(args[1:], getenv, stdout, stderr)
	case "create-key":
		return createKey(args[1:], getenv, stdout, stderr)
	case "revoke-key":
		return revokeKey(args[1:], getenv, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "bahi admin: unknown sub-command %q\n\n", args[0])
		adminUsage(stderr)
		return exitUsage
	}
}

func adminUsage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Usage:")
	_, _ = fmt.Fprintln(w, "  bahi admin create-tenant --name <name>")
	_, _ = fmt.Fprintln(w, "  bahi admin create-key --tenant <tenant id> --scopes <scope,...> --label <label>")
	_, _ = fmt.Fprintln(w, "  bahi admin revoke-key --key-id <key id>")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintf(w, "Scopes: %s\n", strings.Join(auth.KnownScopes, ", "))
	_, _ = fmt.Fprintf(w, "Environment: %s (owner-level database URL); create-key also needs %s.\n",
		envAdminDatabaseURL, envKeyPepper)
}

// createTenant inserts a tenant and prints its id.
func createTenant(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi admin create-tenant", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "", "tenant name (unique)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 || strings.TrimSpace(*name) == "" {
		_, _ = fmt.Fprintln(stderr, "bahi admin create-tenant: --name is required and no other arguments are allowed")
		return exitUsage
	}

	id, err := uuid.NewV7() // ADR-0009: ids are UUIDv7 made by the service
	if err != nil {
		return fail(stderr, "create-tenant", err)
	}
	err = withAdminDB(getenv, func(ctx context.Context, q *db.Queries) error {
		_, err := q.InsertTenant(ctx, db.InsertTenantParams{ID: id, Name: strings.TrimSpace(*name)})
		return err
	})
	if hasCode(err, uniqueViolation) {
		return fail(stderr, "create-tenant", errors.New("a tenant with that name already exists"))
	}
	if err != nil {
		return fail(stderr, "create-tenant", err)
	}
	_, _ = fmt.Fprintln(stdout, id)
	return exitOK
}

// createKey makes a new random key for a tenant, stores only its hash, and
// prints the key id and the key. The key cannot be shown again.
func createKey(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi admin create-key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tenantArg := fs.String("tenant", "", "tenant id")
	scopesArg := fs.String("scopes", "", "comma-separated scopes")
	label := fs.String("label", "", "what the key is for (shown in listings, never secret)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "bahi admin create-key: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	tenantID, err := uuid.Parse(*tenantArg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bahi admin create-key: --tenant must be a tenant id (UUID)")
		return exitUsage
	}
	scopes, err := auth.ParseScopes(*scopesArg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bahi admin create-key: --scopes: %v\n", err)
		return exitUsage
	}
	if strings.TrimSpace(*label) == "" {
		_, _ = fmt.Fprintln(stderr, "bahi admin create-key: --label is required")
		return exitUsage
	}
	pepper := []byte(getenv(envKeyPepper))
	if err := auth.CheckPepper(pepper); err != nil {
		return fail(stderr, "create-key", err)
	}

	key, err := auth.GenerateKey()
	if err != nil {
		return fail(stderr, "create-key", err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fail(stderr, "create-key", err)
	}
	err = withAdminDB(getenv, func(ctx context.Context, q *db.Queries) error {
		_, err := q.InsertAPIKey(ctx, db.InsertAPIKeyParams{
			ID:       id,
			TenantID: tenantID,
			KeyHash:  auth.HashKey(pepper, key),
			Scopes:   scopes,
			Label:    strings.TrimSpace(*label),
		})
		return err
	})
	if hasCode(err, foreignKeyViolation) {
		return fail(stderr, "create-key", errors.New("no tenant with that id"))
	}
	if err != nil {
		return fail(stderr, "create-key", err)
	}

	_, _ = fmt.Fprintf(stdout, "key_id: %s\nkey: %s\n", id, key)
	_, _ = fmt.Fprintln(stderr, "The key is shown only once and is not stored. Save it now.")
	return exitOK
}

// revokeKey revokes a key by its id (the key_id create-key printed). The
// key stops working on its next request: every request looks the key up,
// nothing caches it. Revoking twice keeps the first time and succeeds.
func revokeKey(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi admin revoke-key", flag.ContinueOnError)
	fs.SetOutput(stderr)
	idArg := fs.String("key-id", "", "key id (from create-key's key_id line)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "bahi admin revoke-key: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	id, err := uuid.Parse(*idArg)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bahi admin revoke-key: --key-id must be a key id (UUID), not the key itself")
		return exitUsage
	}

	var row db.RevokeAPIKeyRow
	err = withAdminDB(getenv, func(ctx context.Context, q *db.Queries) error {
		row, err = q.RevokeAPIKey(ctx, id)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(stderr, "revoke-key", errors.New("no key with that id"))
	}
	if err != nil {
		return fail(stderr, "revoke-key", err)
	}
	_, _ = fmt.Fprintf(stdout, "key_id: %s\nrevoked_at: %s\n", row.ID, row.RevokedAt.Time.UTC().Format(time.RFC3339))
	return exitOK
}

// withAdminDB connects with BAHI_ADMIN_DATABASE_URL, runs fn, and closes
// the connection.
func withAdminDB(getenv func(string) string, fn func(context.Context, *db.Queries) error) error {
	url := getenv(envAdminDatabaseURL)
	if url == "" {
		return fmt.Errorf("%s is not set", envAdminDatabaseURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), adminTimeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		// pgx's connect errors can include the host and user, never the
		// password; still, keep the message short.
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return fn(ctx, db.New(conn))
}

// hasCode reports whether err is a PostgreSQL error with the given SQLSTATE.
func hasCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func fail(stderr io.Writer, sub string, err error) int {
	_, _ = fmt.Fprintf(stderr, "bahi admin %s: %v\n", sub, err)
	return exitError
}
