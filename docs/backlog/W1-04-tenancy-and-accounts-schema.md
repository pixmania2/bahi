# W1-04 · Schema: tenants, ledgers, assets, accounts, balances, RLS

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 1 | W1-03 | AI draft, owner review line by line | Sonnet | 3 |

## Context
Design §6.1 and ADR-0002, ADR-0008, ADR-0010 (all Proposed; this issue implements the recommendations).
Every tenant-owned table has `tenant_id` and a row-level security policy. Static account data (`accounts`)
is separate from mutable totals (`account_balances`), which is the only ledger table the application role
may update.

## Scope
One goose migration creating:
- `tenants`, `ledgers`, `assets`, `accounts`, `account_balances` exactly as sketched in design §6.1,
  including composite foreign keys that carry `tenant_id`, `unique (tenant_id, id)` where referenced, and the
  two `CHECK` constraints that enforce limit flags on `account_balances`.
- `account_balances` with `fillfactor = 70`.
- On every table except `tenants`: `ENABLE` and `FORCE ROW LEVEL SECURITY` and one policy, for all commands:
  `tenant_id = (select nullif(current_setting('app.tenant_id', true), '')::uuid)` as both `USING` and `WITH CHECK`.
- Grants for `bahi_app`: `SELECT, INSERT` on `ledgers`, `assets`, `accounts`; `SELECT, INSERT, UPDATE` on
  `account_balances`; `SELECT` on `tenants`. No `DELETE` or `TRUNCATE` anywhere. `bahi_verify`: `SELECT` on all.
- Flag bit constants documented in a comment: 1 = DEBITS_MUST_NOT_EXCEED_CREDITS,
  2 = CREDITS_MUST_NOT_EXCEED_DEBITS, 4 = SYSTEM_ONLY (reserved, not enforced yet).
- Complete `testdb.NewTenant(t)`.

## Out of scope
Journal tables (W2-04); Go store code (W1-05); API.

## Acceptance tests
SQL-level tests run through `testdb`, as `bahi_app` with the tenant setting applied unless stated:
- Insert a ledger, an `INR` asset, an account and its balance row → succeeds.
- Asset with scale 9 → check violation. Account type `foo` → check violation.
- Balance row with `limit_debits = true`: update to `debits_posted = 1, credits_posted = 0` → check violation;
  `debits_pending = 1, credits_posted = 0` → check violation; `credits_posted = 5, debits_posted = 3,
  debits_pending = 2` → ok.
- `UPDATE accounts ...`, `UPDATE assets ...`, `DELETE FROM accounts`, `TRUNCATE account_balances` → permission denied.
- Account referring to a ledger of another tenant (correct ledger id, own `tenant_id`) → foreign key violation.

## Files likely touched
`migrations/00002_tenancy_accounts.sql`, `internal/testdb/tenant.go`, `internal/store/schema_test.go`.

## Definition of done
- Tests pass; migration applies to an empty database and `goose down` reverses it.
- Pull request explains why foreign keys include `tenant_id` and what `FORCE ROW LEVEL SECURITY` changes.
- Owner can explain each constraint without the file open (review checkpoint, not automatable).
