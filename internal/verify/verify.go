// Package verify checks the ledger invariants of design §9 against the
// database (W4-03). It only reads.
//
// Each check is one SQL query in queries/, named after the number of its
// invariant. A query returns one row per violation, with the columns
// tenant_id, subject (which row) and detail (what is wrong), so a clean
// ledger gives no rows. Check 8 has a second half in Go, because the content
// hash is computed in Go (hash.go).
//
// Invariants 9, 10 and 13 have no check: 9 arrives with reconciliation in
// milestone M2, and 10 and 13 cannot be seen in the current data.
package verify

import (
	"context"
	"embed"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MaxRows is how many violations of one check a report lists. The count
// covers all of them.
const MaxRows = 20

// ErrUnknownTenant is returned for a tenant id that does not exist. Without
// it a mistyped id would find nothing to check and report a clean ledger.
var ErrUnknownTenant = errors.New("verify: no tenant with that id")

// ErrRowSecurity is returned if row-level security applies to the database
// role. Every table would look empty, and the report would be clean.
var ErrRowSecurity = errors.New("verify: the database role must bypass row-level security; connect as bahi_verify")

// Violation is one row that breaks an invariant.
type Violation struct {
	Tenant  uuid.UUID `json:"tenant_id"`
	Subject string    `json:"subject"` // for example "entry 0198..."
	Detail  string    `json:"detail"`
}

// Result is the outcome of one check.
type Result struct {
	Invariant  int         `json:"invariant"` // number in design §9
	Name       string      `json:"name"`
	Violations int         `json:"violations"`
	Rows       []Violation `json:"rows"` // the first MaxRows
}

// Report is the outcome of all checks.
type Report struct {
	Clean   bool     `json:"clean"`
	Entries int      `json:"entries"` // how many entries were checked
	Checks  []Result `json:"checks"`
}

//go:embed queries/*.sql
var queries embed.FS

// checks lists the checks in the order they run and are reported.
var checks = []struct {
	invariant int
	name      string // as in design §9
}{
	{1, "Balanced entries"},
	{2, "Balanced ledger"},
	{3, "No drift"},
	{4, "Limits"},
	{5, "One resolution"},
	{6, "Idempotency"},
	{7, "Closed periods"},
	{8, "Immutable journal"},
	{11, "Totals"},
	{12, "Events"},
	{14, "One reversal"},
}

// Beginner starts a transaction. Both *pgx.Conn and *pgxpool.Pool do.
type Beginner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// Run runs every check on one tenant, or on all tenants if tenant is
// uuid.Nil.
//
// All checks run in one REPEATABLE READ transaction, so they see the same
// snapshot: Run can check a ledger that is being posted to without
// mistaking a posting that commits halfway for a violation. READ ONLY makes
// the database refuse any write. It takes no lock that a posting waits for.
func Run(ctx context.Context, conn Beginner, tenant uuid.UUID) (Report, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Report{}, fmt.Errorf("verify: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // nothing to commit
	return run(ctx, tx, tenant)
}

func run(ctx context.Context, tx pgx.Tx, tenant uuid.UUID) (Report, error) {
	var bypasses, known bool
	report := Report{Clean: true}
	err := tx.QueryRow(ctx, `
		SELECT (SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user),
		       $1 = '00000000-0000-0000-0000-000000000000'::uuid OR EXISTS (SELECT 1 FROM tenants WHERE id = $1),
		       (SELECT count(*) FROM entries
		         WHERE $1 = '00000000-0000-0000-0000-000000000000'::uuid OR tenant_id = $1)`,
		tenant).Scan(&bypasses, &known, &report.Entries)
	switch {
	case err != nil:
		return Report{}, fmt.Errorf("verify: read role, tenant and entry count: %w", err)
	case !bypasses:
		return Report{}, ErrRowSecurity
	case !known:
		return Report{}, ErrUnknownTenant
	}

	// PostgreSQL has no statistics on rows newer than the last ANALYZE. It
	// can then expect one row where there are thousands, and compare every
	// row of one table with every row of another (a nested loop). Checking a
	// new tenant with 10,000 entries took minutes that way. With other joins
	// the time grows in step with the rows. The setting ends with the
	// transaction.
	if _, err := tx.Exec(ctx, `SET LOCAL enable_nestloop = off`); err != nil {
		return Report{}, fmt.Errorf("verify: plan settings: %w", err)
	}

	for _, c := range checks {
		r := Result{Invariant: c.invariant, Name: c.name, Rows: []Violation{}}
		if err := r.query(ctx, tx, tenant); err != nil {
			return Report{}, fmt.Errorf("verify: invariant %d: %w", c.invariant, err)
		}
		if c.invariant == 8 {
			if err := r.checkHashes(ctx, tx, tenant); err != nil {
				return Report{}, fmt.Errorf("verify: invariant %d: %w", c.invariant, err)
			}
		}
		report.Clean = report.Clean && r.Violations == 0
		report.Checks = append(report.Checks, r)
	}
	return report, nil
}

// oneTenant goes in front of a query to run it on one tenant, $1. A name
// defined in WITH hides the table of that name, so the query itself, which
// says FROM entries, now reads only this tenant's entries. NOT MATERIALIZED
// makes PostgreSQL treat each one as part of the query, so indexes still work.
//
// Lines and balance rows have no index on tenant_id, so they are found
// through their entry or account. = ANY (ARRAY(...)) collects those ids first
// and then looks each one up in the primary key. The outbox has no index that
// helps, so it is read in full and filtered. An index would only serve this
// command, and every posting would pay for it.
//
// Every table that a query names must be here. TestReadsOneTenant fails if
// one is missing.
const oneTenant = `
	WITH entries AS NOT MATERIALIZED (
	    SELECT * FROM public.entries WHERE tenant_id = $1
	), accounts AS NOT MATERIALIZED (
	    SELECT * FROM public.accounts WHERE tenant_id = $1
	), entry_lines AS NOT MATERIALIZED (
	    SELECT * FROM public.entry_lines
	     WHERE entry_id = ANY (ARRAY(SELECT id FROM public.entries WHERE tenant_id = $1))
	), account_balances AS NOT MATERIALIZED (
	    SELECT * FROM public.account_balances
	     WHERE account_id = ANY (ARRAY(SELECT id FROM public.accounts WHERE tenant_id = $1))
	), idempotency_keys AS NOT MATERIALIZED (
	    SELECT * FROM public.idempotency_keys WHERE tenant_id = $1
	), period_closes AS NOT MATERIALIZED (
	    SELECT * FROM public.period_closes WHERE tenant_id = $1
	), outbox AS NOT MATERIALIZED (
	    SELECT * FROM public.outbox WHERE tenant_id = $1
	)`

// scope returns what to put in front of a query, and its arguments. For all
// tenants that is nothing: the query reads the tables themselves.
func scope(tenant uuid.UUID) (with string, args []any) {
	if tenant == uuid.Nil {
		return "", nil
	}
	return oneTenant, []any{tenant}
}

// query runs the check's SQL and records the rows it returns.
func (r *Result) query(ctx context.Context, tx pgx.Tx, tenant uuid.UUID) error {
	sql, err := queries.ReadFile(fmt.Sprintf("queries/%02d.sql", r.Invariant))
	if err != nil {
		return err
	}
	with, args := scope(tenant)
	// The text comes from this package only. The window function
	// count(*) OVER () counts every row, before LIMIT cuts them.
	rows, err := tx.Query(ctx, with+fmt.Sprintf(`
		SELECT tenant_id, subject, detail, count(*) OVER ()
		  FROM (%s) AS violations
		 ORDER BY tenant_id, subject, detail
		 LIMIT %d`, sql, MaxRows), args...)
	if err != nil {
		return err
	}
	var v Violation
	_, err = pgx.ForEachRow(rows, []any{&v.Tenant, &v.Subject, &v.Detail, &r.Violations}, func() error {
		r.Rows = append(r.Rows, v)
		return nil
	})
	return err
}

// add records a violation found in Go.
func (r *Result) add(v Violation) {
	r.Violations++
	if len(r.Rows) < MaxRows {
		r.Rows = append(r.Rows, v)
	}
}
