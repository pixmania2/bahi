# ADR-0010: Tenancy and row-level security

- **Status:** Proposed
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

One Bahi deployment serves several tenants: businesses, and the simulated bank, settlement book and
depository. A tenant must never read, change or reference another tenant's data (proposed invariant 10),
and that must hold when the application has a bug, not only when it is correct. The project rule is that
the tenant comes from the authenticated principal and is enforced by PostgreSQL row-level security through
a session setting `app.tenant_id`.

RLS has well-known ways to leak or to fail open. The decision is less "RLS or not" than "which of these
holes are closed, and by what".

## Options considered

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. Shared schema, `tenant_id` on every table, RLS policies** | One schema to migrate; isolation enforced below the application; cheap to add tenants (tests can create one per test) | Policies must be on every table and are easy to forget on a new one; several side channels (below); a small per-query cost | PostgreSQL docs, "Row Security Policies". To measure: W1 with policies on and off |
| **B. Shared schema, tenant filter in application queries only** | No database feature to learn | One missing `where` is a breach; nothing to demonstrate | Rejected |
| **C. Schema per tenant** | Strong separation; per-tenant backup and drop | Migrations run N times; connection `search_path` handling is its own leak risk; thousands of schemas strain catalogs; tenant-per-test becomes slow | |
| **D. Database or deployment per tenant** | Strongest isolation; simplest queries | Operational cost per tenant; the simulators would each need their own stack; shows nothing about multi-tenant design | Reasonable for a real bank core, not for this project |

Sub-decisions under A, each closing a specific hole:

| Hole | Options | Proposal |
|------|---------|----------|
| Table owner bypasses RLS | Trust the owner vs `FORCE ROW LEVEL SECURITY` | `FORCE` on every tenant table. Migrations that touch data set the tenant or run as a role with `BYPASSRLS` explicitly |
| Setting leaks across pooled connections | `SET` per session vs `set_config('app.tenant_id', $1, true)` per transaction | Transaction-local, set by the single helper that opens transactions. Also keeps the door open for transaction-mode connection pooling |
| Setting missing | Policy errors vs policy matches nothing | `tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid`. Missing or empty yields null, so no rows are visible and no insert passes |
| Foreign keys ignore RLS | Plain keys vs composite keys with `tenant_id` | Composite `(tenant_id, id)` references everywhere a tenant table points at another |
| Unique violations reveal other tenants' values | Global unique indexes vs tenant-scoped | Every unique constraint includes `tenant_id` or `ledger_id` |
| Existence leak through status codes | `403` vs `404` for another tenant's id | `404` |
| Functions and views | `SECURITY DEFINER` and owner-run views bypass RLS | None in MVP. If one is added it must filter by tenant itself and be covered by the attack suite |
| Cross-tenant workers | Give the relay and the verifier `BYPASSRLS` vs keep their tables out of RLS | `outbox` has no RLS and the application can only insert into it; the relay has rights on `outbox` alone. `verify` and the key purge use dedicated roles with `BYPASSRLS` and the narrowest grants (read-only; delete on one table) |
| New table without a policy | Convention vs a test | A test that lists every table with a `tenant_id` column and fails if RLS is not enabled and forced on it |
| Policy evaluation cost | Call the setting per row vs once per statement | Wrap the setting in a scalar subquery so it is evaluated once per statement; confirm with `EXPLAIN` |

Tenant versus ledger: a tenant is the isolation boundary; a ledger is a book inside it. Most tenants will
have one ledger. Keeping both costs one column and one join and leaves room for a tenant with several
books (a bank with a customer book and a settlement book) without widening the isolation boundary.

## Recommendation (reviewer)

**A**, with every sub-proposal. The value of this decision is in the attack suite, not the policy text:
a set of tests that connect as the real application role as tenant A and try to read, insert, update,
reference by foreign key, and collide on unique keys with tenant B's rows, plus the bare-connection and
missing-policy tests. If the suite is thin, the claim "isolation is enforced by the database" is not
supported.

One limit to state plainly wherever isolation is claimed: all tenants share one database and one set of
resources. A tenant can slow others down, and a superuser sees everything. RLS here is tenant
*confidentiality and integrity*, not performance isolation.

## Decision

_To be written by the owner._

## Consequences

- Positive: _owner_
- Negative / accepted risks: _owner_
- Follow-ups if A is chosen: the attack suite; the missing-policy test; a measured RLS overhead number for
  the benchmark report.

## How we'll know we were wrong

Proposed signals:

- The attack suite, or a later review, finds a channel that the schema cannot close.
- Measured RLS overhead on W1 is large enough to distort the benchmark comparison.
- A simulator needs isolation RLS does not give (its own resource limits or its own schema version).
