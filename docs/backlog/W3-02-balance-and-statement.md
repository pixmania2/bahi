# W3-02 · Balance and statement endpoints

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 3 | W3-01 | AI draft, owner review | Sonnet | 2 |

## Context
Balances are stored as four cumulative totals per account (ADR-0002). The signed balance is derived from the
account type: asset and expense accounts are debit-normal (`debits − credits`); liability, equity and income
are credit-normal (`credits − debits`). *Available* subtracts pending amounts on the side that reduces the
balance. A balance "as of" a business date is computed from posted lines (`book = 'P'`) with
`effective_date ≤ date`; there is no snapshot table in MVP. Statements list posted lines in
`(effective_date, entry_id, line_no)` order with a running balance.

## Scope
- `GET /v1/accounts/{id}/balance` → `{account_id, asset, debits_posted, credits_posted, debits_pending,
  credits_pending, balance_minor, available_minor, version}`.
- `GET /v1/accounts/{id}/balance?as_of=YYYY-MM-DD` → posted totals and `balance_minor` as of that date
  (no pending, no version).
- `GET /v1/accounts/{id}/statement?from=&to=&limit=&cursor=` → `{opening_balance_minor, lines: [{entry_id,
  line_no, effective_date, description, direction, amount_minor, running_balance_minor}], next_cursor}`.
  `limit` default 100, maximum 500. The cursor is opaque (base64 of the last key and the running balance).
- Totals are returned as base-10 integer strings (design Q15); checked arithmetic overflow → `500` with a
  dedicated log line (cannot occur in tests; guard only).

## Out of scope
Trial balance and other reports; snapshots; filtering by description.

## Acceptance tests
- Asset account after D 500, C 200 → balance 300. Liability account after C 500, D 200 → balance 300.
- Liability with `limit_debits`, C 500 posted, D 200 pending → balance 500, available 300.
- Entries dated 1st, 5th, 9th: `as_of` the 5th includes the first two; `as_of` before the 1st → zero.
- A back-dated entry (created last, dated the 3rd) appears in date order in the statement and changes
  `as_of` the 5th.
- Statement of 250 lines paged with `limit=100` → three pages, running balance continuous across pages,
  last running balance equals `as_of` the `to` date.
- Pending lines never appear in a statement.
- Account of another tenant → `404`.

## Files likely touched
`internal/api/balances.go`, `internal/api/statements.go`, `internal/store/queries/balances.sql`.

## Definition of done
- Tests pass; `EXPLAIN` of the as-of and statement queries (pasted in the pull request) shows the partial
  index on `entry_lines` being used.
- Read-only transactions; scope `ledger:read`.
