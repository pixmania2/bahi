package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/verify"
)

// envVerifyDatabaseURL is the connection of `bahi verify`: bahi_verify,
// which can only read and sees every tenant.
const envVerifyDatabaseURL = "BAHI_VERIFY_DATABASE_URL"

// exitViolation says that verify ran and found a violation. It is the same
// number as exitUsage, so `bahi verify` answers wrong flags with exitError:
// a script can then rely on 2 meaning a broken ledger.
const exitViolation = 2

// runVerify runs `bahi verify [--tenant <id>] [--json]`. The report goes to
// stdout, errors to stderr. Exit code 0 means every invariant holds, 2 that
// at least one is broken, and 1 that the checks could not run.
func runVerify(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tenantArg := fs.String("tenant", "", "check only this tenant id (default: all tenants)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: bahi verify [--tenant <tenant id>] [--json]")
		fs.PrintDefaults()
		_, _ = fmt.Fprintf(stderr, "Environment: %s (required), a connection as bahi_verify.\n", envVerifyDatabaseURL)
		_, _ = fmt.Fprintln(stderr, "Exit code: 0 clean, 2 violations found, 1 error.")
	}
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		return exitOK
	} else if err != nil {
		return exitError
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitError
	}
	var tenant uuid.UUID
	if *tenantArg != "" {
		var err error
		if tenant, err = uuid.Parse(*tenantArg); err != nil || tenant == uuid.Nil {
			_, _ = fmt.Fprintln(stderr, "bahi verify: --tenant must be a tenant id (UUID)")
			return exitError
		}
	}

	// Ctrl-C cancels the running query instead of leaving it to finish in
	// the database.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	report, err := verifyDatabase(ctx, getenv(envVerifyDatabaseURL), tenant)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bahi verify: %v\n", err)
		return exitError
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(report)
	} else {
		err = printReport(stdout, report)
	}
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(stderr, "bahi verify: write report: %v\n", err)
		return exitError
	case !report.Clean:
		return exitViolation
	}
	return exitOK
}

func verifyDatabase(ctx context.Context, url string, tenant uuid.UUID) (verify.Report, error) {
	if url == "" {
		return verify.Report{}, fmt.Errorf("%s is not set", envVerifyDatabaseURL)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return verify.Report{}, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	return verify.Run(ctx, conn, tenant)
}

// printReport writes one line per check, then the violating rows of a check
// that failed, then a summary.
func printReport(w io.Writer, r verify.Report) error {
	var err error
	printf := func(format string, args ...any) {
		if err == nil { // keep the first error and stop writing
			_, err = fmt.Fprintf(w, format, args...)
		}
	}
	failed := 0
	for _, c := range r.Checks {
		if c.Violations == 0 {
			printf("ok    %2d  %s\n", c.Invariant, c.Name)
			continue
		}
		failed++
		printf("FAIL  %2d  %s: %d violation(s)\n", c.Invariant, c.Name, c.Violations)
		for _, v := range c.Rows {
			printf("          tenant %s  %s: %s\n", v.Tenant, v.Subject, v.Detail)
		}
		if more := c.Violations - len(c.Rows); more > 0 {
			printf("          and %d more\n", more)
		}
	}
	if failed == 0 {
		printf("clean: %d checks on %d entries\n", len(r.Checks), r.Entries)
	} else {
		printf("violations: %d of %d checks failed on %d entries\n", failed, len(r.Checks), r.Entries)
	}
	return err
}
