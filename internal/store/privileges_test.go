package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/testdb"
)

// W5-03: what each database role can and cannot do (design §11, "Database
// roles"). These tests log in as the role and try; TestJournalGrants reads
// the grants from the catalog instead.

// privilegeMatrix is everything each role may do in the public schema, one
// "table: operations" line per table. What is not listed must be refused.
// UPDATE(x) is an UPDATE of column x alone; UPDATE is every column.
var privilegeMatrix = map[testdb.Role][]string{
	testdb.App: {
		"account_balances: SELECT INSERT UPDATE",
		"accounts: SELECT INSERT",
		"api_keys: SELECT",
		"assets: SELECT INSERT",
		"entries: SELECT INSERT",
		"entry_lines: SELECT INSERT",
		"idempotency_keys: SELECT INSERT UPDATE",
		"ledgers: SELECT INSERT UPDATE(closes)",
		"outbox: INSERT",
		"period_closes: SELECT INSERT",
		"tenants: SELECT",
	},
	testdb.Relay: {"outbox: SELECT UPDATE(published_at) DELETE"},
	testdb.Maint: {"idempotency_keys: SELECT DELETE"},
	testdb.Verify: {
		"account_balances: SELECT",
		"accounts: SELECT",
		"api_keys: SELECT",
		"assets: SELECT",
		"entries: SELECT",
		"entry_lines: SELECT",
		"idempotency_keys: SELECT",
		"ledgers: SELECT",
		"outbox: SELECT",
		"period_closes: SELECT",
		"tenants: SELECT",
	},
}

// tryAs runs one statement as role in a transaction that is always rolled
// back, and returns the statement's error.
func tryAs(t *testing.T, role testdb.Role, sql string, args ...any) error {
	t.Helper()
	ctx := context.Background()
	tx, err := testdb.Pool(t, role).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, sql, args...)
	return err
}

// allowed reports whether role may run sql. Any error other than "permission
// denied" fails the test: it would mean that the probe itself is wrong.
func allowed(t *testing.T, role testdb.Role, sql string) bool {
	t.Helper()
	err := tryAs(t, role, sql)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == permissionDenied {
		return false
	}
	if err != nil {
		t.Fatalf("%s as %s: %v", sql, role, err)
	}
	return true
}

// Threat T2 (a stolen or buggy application credential rewrites history), and
// the same question for the other roles. Every role tries every operation on
// every table that exists, so a new table, or a grant added by a later
// migration, fails this test until privilegeMatrix says that it is meant.
//
// The probes touch no rows ("where false"). PostgreSQL checks privileges
// before it looks for rows, and with no row there is no row-level security
// check, which reports the same SQLSTATE as a missing privilege.
func TestPrivilegeMatrix(t *testing.T) {
	type table struct {
		Name    string
		Columns []string
	}
	rows, err := testdb.Pool(t, testdb.Owner).Query(context.Background(),
		`select c.relname, array_agg(a.attname::text order by a.attnum)
		   from pg_class c join pg_attribute a on a.attrelid = c.oid
		  where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f')
		    and a.attnum > 0 and not a.attisdropped
		  group by c.relname order by c.relname collate "C"`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[table])
	if err != nil {
		t.Fatal(err)
	}

	for role, want := range privilegeMatrix {
		t.Run(string(role), func(t *testing.T) {
			var got []string
			for _, tbl := range tables {
				name := pgx.Identifier{tbl.Name}.Sanitize()
				var ops []string
				try := func(op, sql string) {
					if allowed(t, role, sql) {
						ops = append(ops, op)
					}
				}
				try("SELECT", `select from `+name+` where false`)
				try("INSERT", `insert into `+name+` select where false`)

				var columns []string
				for _, c := range tbl.Columns {
					if allowed(t, role, `update `+name+` set `+pgx.Identifier{c}.Sanitize()+` = default where false`) {
						columns = append(columns, c)
					}
				}
				switch len(columns) {
				case 0:
				case len(tbl.Columns):
					ops = append(ops, "UPDATE")
				default:
					ops = append(ops, "UPDATE("+strings.Join(columns, ",")+")")
				}

				try("DELETE", `delete from `+name+` where false`)
				try("TRUNCATE", `truncate `+name+` cascade`)
				if len(ops) > 0 {
					got = append(got, tbl.Name+": "+strings.Join(ops, " "))
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s may do\n  %s\nwant\n  %s", role, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
		})
	}
}

// Threat T2: the application role cannot switch the protections off either.
// The append-only triggers and row-level security are only as good as the
// right to disable them.
func TestAppCannotDisableProtections(t *testing.T) {
	for _, sql := range []string{
		`alter table entries disable trigger all`,
		`alter table entries no force row level security`,
		`alter table entries disable row level security`,
		`drop policy tenant_isolation on entries`,
		`drop table entry_lines`,
		`set session_replication_role = replica`, // would skip every trigger
		`set role bahi_owner`,
		`create table planted (id int)`,
	} {
		t.Run(sql, func(t *testing.T) {
			wantCode(t, tryAs(t, testdb.App, sql), permissionDenied)
		})
	}
}

// Threat T2, on real rows: the relay can mark an event as published but not
// change what it says, and it cannot read the journal.
func TestRelayPrivileges(t *testing.T) {
	f := newFixture(t, false)
	event := newID(t)
	mustExecAs(t, f.tenant, insertOutbox, event, f.tenant, exampleEvent(t))

	ctx := context.Background()
	relay := testdb.Pool(t, testdb.Relay)
	tag, err := relay.Exec(ctx, `update outbox set published_at = now() where event_id = $1`, event)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("mark as published: %d rows, %v; want 1 row", tag.RowsAffected(), err)
	}
	wantCode(t, tryAs(t, testdb.Relay, `update outbox set payload = '{}' where event_id = $1`, event), permissionDenied)
	wantCode(t, tryAs(t, testdb.Relay, `select * from entries`), permissionDenied)
}

// Threats T1 and T2: bahi_maint and bahi_verify bypass row-level security, so
// their grants are all that limits them. Each does its job across tenants,
// and cannot do anything else to the same rows.
func TestBypassRolesPrivileges(t *testing.T) {
	s := newStore(t, Config{})
	a, b := seedTenant(t, s), seedTenant(t, s)
	ctx := context.Background()

	t.Run("maint purges keys of every tenant", func(t *testing.T) {
		tx, err := testdb.Pool(t, testdb.Maint).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		tag, err := tx.Exec(ctx, `delete from idempotency_keys where tenant_id in ($1, $2)`, a.tenant, b.tenant)
		if err != nil || tag.RowsAffected() != 2 {
			t.Errorf("purge: %d rows, %v; want 2 rows", tag.RowsAffected(), err)
		}
	})
	t.Run("maint cannot change a stored response", func(t *testing.T) {
		wantCode(t, tryAs(t, testdb.Maint,
			`update idempotency_keys set response_body = '{}' where tenant_id = $1`, a.tenant), permissionDenied)
	})
	t.Run("verify reads the journal of every tenant", func(t *testing.T) {
		if n := query[int](t, `select count(*) from entries where tenant_id in ($1, $2)`, a.tenant, b.tenant); n != 2 {
			t.Errorf("%d entries, want 2", n)
		}
	})
	t.Run("verify cannot write", func(t *testing.T) {
		for _, sql := range []string{
			fmt.Sprintf(`insert into ledgers (id, tenant_id, name) values ('%s', '%s', 'planted')`, newID(t), a.tenant),
			`update account_balances set version = version + 1`,
			`delete from idempotency_keys`,
		} {
			wantCode(t, tryAs(t, testdb.Verify, sql), permissionDenied)
		}
	})
}
