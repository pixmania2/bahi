# W2-04 · Schema: journal, close log, idempotency keys, outbox

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 2 | W1-04 | AI draft, owner review line by line | Sonnet | 3 |

## Context
The journal is insert-only (ADR-0005, Proposed). An entry has a `kind`: `post`, `pending`, `commit` or
`void`. Lines live in one of two books: `P` (posted) or `N` (pending). A `commit` or `void` points at the
pending entry through `resolves_entry_id` under a unique index, which is what makes "committed or voided at
most once" a database fact. The database itself rejects an unbalanced entry through a deferred constraint
trigger. See design §6.2 and §6.3 for the column lists.

## Scope
One goose migration creating:
- `entries`, `entry_lines`, `period_closes`, `idempotency_keys`, `outbox` as sketched in design §6.2–6.3,
  with RLS enabled and forced on all except `outbox`.
- Partial unique indexes: `(ledger_id, external_system, external_id) where external_id is not null`;
  `(resolves_entry_id) where resolves_entry_id is not null`; `(reverses_entry_id) where reverses_entry_id is not null`.
- Index `entry_lines (account_id, effective_date, entry_id, line_no) where book = 'P'`; `outbox (seq) where published_at is null`.
- Check constraints: `kind` values; a `void` or `commit` must have `resolves_entry_id`; `post` and `pending`
  must not; `reverses_entry_id` only on `post`.
- Constraint trigger on `entries`, `DEFERRABLE INITIALLY DEFERRED`, for each row: for kinds `post`,
  `pending`, `commit`, raise unless the entry has at least two lines and, for every `asset_code`, the sum of
  `D` amounts equals the sum of `C` amounts; for kind `void`, raise if it has any line. Also raise if any
  line's `book` is wrong for the kind (`pending` → `N`; `post`, `commit` → `P`).
- Trigger on `entries` and `entry_lines` that raises on any `UPDATE` or `DELETE`, and on `TRUNCATE`.
- Trigger on `period_closes`: a new `closed_through` must be greater than the ledger's current maximum.
- `idempotency_keys` carries `status`, `lease_token`, `lease_until` (design §6.3, ADR-0003 option B).
- Grants: `bahi_app` `SELECT, INSERT` on `entries`, `entry_lines`, `period_closes`; `SELECT, INSERT, UPDATE`
  on `idempotency_keys`; `INSERT` only on `outbox`. `bahi_relay`: `SELECT, UPDATE (published_at), DELETE` on
  `outbox`. `bahi_maint`: `SELECT, DELETE` on `idempotency_keys`. `bahi_verify`: `SELECT` on all.

## Out of scope
Go code that writes entries (W3-01); reconciliation tables (M2).

## Acceptance tests
SQL-level, as `bahi_app` with a tenant set, each in its own transaction:
- Entry `post` with lines D 100 / C 100 in `INR`, book `P` → commits.
- D 100 / C 90 → fails **at commit** with the trigger's error. One line only → fails. Zero amount → check violation.
- Two assets: `INR` D 100 / C 100 and a security D 5 / C 5 → commits; `INR` D 100 / security C 100 → fails.
- `pending` entry with book `P` lines → fails. `void` entry with a line → fails.
- Two `commit` entries with the same `resolves_entry_id` → second fails with unique violation.
- `UPDATE entries`, `DELETE FROM entry_lines` as `bahi_app` → permission denied; as `bahi_owner` → trigger error.
- `SELECT * FROM outbox` as `bahi_app` → permission denied; `INSERT` → ok.
- `period_closes`: insert 2026-03-31, then 2026-02-28 → trigger error; then 2026-04-30 → ok.

## Files likely touched
`migrations/0000N_journal.sql`, `internal/store/journal_schema_test.go`.

## Definition of done
- Tests pass; `goose down` reverses the migration.
- Pull request explains what "deferred" means for the balance trigger and why it is attached to `entries`
  rather than to `entry_lines`.
- Owner can explain each trigger without the file open.
