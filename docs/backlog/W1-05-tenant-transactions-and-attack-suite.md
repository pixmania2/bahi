# W1-05 · Tenant-scoped transactions and the cross-tenant attack suite

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 1 | W1-04 | AI draft, owner review line by line | Sonnet | 3 |

## Context
The tenant never comes from a request body. The store sets `app.tenant_id` with
`select set_config('app.tenant_id', $1, true)` at the start of every transaction; `true` makes it
transaction-local so a pooled connection cannot carry it to the next request (ADR-0010). This issue adds the
one helper allowed to open transactions and the tests that prove isolation (proposed invariant 10,
threat T1 in design §11).

## Scope
- `internal/store`: `type Store struct{ pool *pgxpool.Pool }` and
  `func (s *Store) InTenantTx(ctx, tenantID uuid, fn func(pgx.Tx) error) error`: begin (READ COMMITTED),
  set the tenant, set `lock_timeout` and `statement_timeout` from config, run `fn`, commit or roll back.
- `sqlc` configured for `pgx/v5` with first queries: insert/get ledger, asset, account (+ balance row in the
  same statement via a CTE), get balance.
- Attack suite `internal/store/tenancy_test.go`, connecting as `bahi_app`, with tenants A and B:
  1. A selects B's ledgers, accounts, balances by id → zero rows.
  2. A inserts a row carrying B's `tenant_id` → policy violation.
  3. A inserts an account pointing at B's ledger id → rejected.
  4. A updates B's balance row by id → zero rows affected.
  5. A creates a ledger with the same name as B's → succeeds (unique is tenant-scoped; no leak).
  6. A connection with no tenant set selects from every tenant table → zero rows; an insert → rejected.
  7. After `InTenantTx(A)` returns, on the same physical connection (pool size 1)
     `current_setting('app.tenant_id', true)` is null or empty and tenant tables show zero rows.
  8. Catalog test: every table that has a `tenant_id` column has RLS enabled **and** forced, except an
     explicit allow-list (`outbox`, `api_keys`), read from `pg_class`.

## Out of scope
HTTP; authentication; journal tables (their attack cases are added in W5-03).

## Acceptance tests
The eight cases above, all green. Case 8 must fail if a later migration adds a tenant table without a policy.

## Files likely touched
`internal/store/store.go`, `internal/store/queries/*.sql`, `sqlc.yaml`, generated `internal/store/db/*`,
`internal/store/tenancy_test.go`.

## Definition of done
- Tests pass with `-race`; generated sqlc code is committed and CI checks it is up to date.
- No code outside `InTenantTx` calls `pool.Begin` or `pool.Exec` (add a simple source-grep test).
- Pull request explains the difference between `SET`, `SET LOCAL` and `set_config(..., true)`.
