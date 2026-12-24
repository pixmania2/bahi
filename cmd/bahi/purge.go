package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/store"
)

// envMaintDatabaseURL is the connection of `bahi purge`: bahi_maint, which
// can only read and delete idempotency keys and sees every tenant.
const envMaintDatabaseURL = "BAHI_MAINT_DATABASE_URL"

// runPurge runs `bahi purge` once. A scheduler, for example cron, runs it
// every day. It has no flag for the age: the API contract promises 7 days.
func runPurge(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi purge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: bahi purge")
		_, _ = fmt.Fprintf(stderr, "Environment: %s (required), a connection as bahi_maint.\n", envMaintDatabaseURL)
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return exitOK
	} else if err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitUsage
	}

	// Ctrl-C cancels the running statement. What was purged stays purged.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	n, err := purgeDatabase(ctx, getenv(envMaintDatabaseURL))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bahi purge: %v (%d keys deleted before that)\n", err, n)
		return exitError
	}
	_, _ = fmt.Fprintf(stdout, "deleted %d idempotency keys older than 7 days\n", n)
	return exitOK
}

func purgeDatabase(ctx context.Context, url string) (int64, error) {
	if url == "" {
		return 0, fmt.Errorf("%s is not set", envMaintDatabaseURL)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return 0, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return store.PurgeKeys(ctx, conn)
}
