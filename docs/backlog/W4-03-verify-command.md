# W4-03 · `bahi verify`: invariant checks against the database

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 4 | W3-03, W4-01, W4-02 | **Owner spec:** one-line wording of each invariant. Claude writes the SQL, the command and output | Sonnet | 2 |

## Context
`bahi verify` is the oracle for concurrency tests, fault tests and benchmarks: a result without a clean
verify is not a result (design §9). It connects as `bahi_verify` (read-only, bypasses RLS) and runs one query
per invariant, printing violating rows. The invariant list and its wording belong to the owner (design §9,
open question Q2); the checks below are the mechanical form.

## Scope
`bahi verify [--tenant <id>] [--json]`, exit code 0 if clean, 2 if any violation, 1 on error. Checks:
1. Per entry of kind post/pending/commit, per asset: Σ D = Σ C and at least two lines.
2. Per ledger, per asset: Σ `debits_posted` = Σ `credits_posted` across accounts.
3. Drift: per account, `debits_posted`/`credits_posted` equal the sums of its `P` lines; `debits_pending`/
   `credits_pending` equal the sums of `N` lines of pending entries with no resolution.
4. Limit flags hold on every balance row.
5. No pending entry has more than one resolution; no `commit` line set differs from its pending entry's
   lines (account, direction, amount).
6. Every `idempotency_keys.entry_id` refers to an existing entry, and no `entry_id` appears under two keys.
7. No entry has `effective_date` ≤ a `closed_through` whose `closed_at` is earlier than the entry's
   `created_at`. This catches entries written after a close; it cannot catch every bad interleaving, so the
   racing test of W4-02 remains the proof.
8. Recompute `content_hash` for every entry (uses `ledger.Hash`) and compare.
11. No negative total. 12. Every entry and close has exactly one outbox row with a matching event type; no orphan outbox rows.
Numbers follow design §9 (9 and 10 are not database checks in M1). Output: one line per check with count
of violations, then up to 20 violating rows each.

## Out of scope
Repairing anything; reconciliation invariant 9 (M2); performance tuning for very large tables.

## Acceptance tests
For each check, a test that corrupts a copy of the data **as a superuser with triggers disabled**
(for example: change one line amount; bump one total; insert a second resolution; alter a description) and
asserts `verify` exits 2 and names that check and row. Plus: a clean database after the W3 and W4 test
scenarios → exit 0.

## Files likely touched
`cmd/bahi/verify.go`, `internal/verify/*.go`, `internal/verify/queries.sql`.

## Definition of done
- Tests pass; `make verify` target added.
- Each query has a one-line comment stating the invariant in the owner's words.
- Runs in under 5 seconds on a database with 100,000 entries (measure once, note the number in the pull request).
