# W3-03 · Two-phase entries: pending, commit, void

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 3 | W3-01 | **Owner spec:** the commit/void rules, including whether limits are re-checked on commit. Claude implements | Sonnet | 2 |

## Context
A pending entry reserves value: its lines go to the pending book (`N`) and add to `*_pending` totals. It is
resolved at most once by a new entry (design §6.2, §8.5; ADR-0005 Proposed):
- **commit**: a new entry of kind `commit` with `resolves_entry_id`, its own `effective_date`, and a copy of
  the pending lines in the posted book. Totals: `*_pending −= amount`, `*_posted += amount`.
- **void**: a new entry of kind `void` with `resolves_entry_id` and no lines. Totals: `*_pending −= amount`.
Limits are checked when the reservation is made (pending counts on the limited side), not again on commit.
Full amount only; no partial commit; no expiry.

## Scope
- `POST /v1/entries` with `mode: "pending"` → `201`, `status: "pending"`.
- `POST /v1/entries/{id}/commit` body `{effective_date, description?}` → `201` with the commit entry.
- `POST /v1/entries/{id}/void` body `{description?}` → `201` with the void entry.
- Both resolutions: idempotency helper; shared ledger lock; commit checks the watermark for its own date;
  lock the pending entry's accounts via `lockBalances` (same ordering as posting); then check no entry has
  `resolves_entry_id = id`; insert; move totals; outbox event (`ledger.entry.posted.v1` for commit with
  `resolves_entry_id`, `ledger.entry.voided.v1` for void; `ledger.entry.pending.v1` on creation).
- `GET /v1/entries/{id}` for a pending entry shows derived `status` (`pending`, `committed`, `voided`) and
  `resolved_by`.
- Errors: target not found → `404`; target not of kind `pending` → `422 not-pending`; already resolved →
  `409 already-resolved` with `resolved_by`; unique violation on `resolves_entry_id` maps to the same `409`.

## Out of scope
Partial commit, expiry, commit with different lines.

## Acceptance tests
- Pending D wallet 100 (limited, funded 100) → available 0, balance unchanged. A second pending of 1 → `409 limit-exceeded`.
- Commit → posted totals moved, pending totals zero, statement shows the lines on the **commit's** date.
- Void → pending totals zero, posted unchanged, available restored.
- Commit twice with different keys → second `409 already-resolved`. Commit then void → `409`.
- Commit retried with the same key → replay, one commit entry.
- 10 goroutines commit and 10 void the same pending entry → exactly one resolution; totals consistent.
- Commit dated on or before the watermark → `409 period-closed`, pending entry still open.
- Commit of a `post` entry → `422 not-pending`.

## Files likely touched
`internal/store/twophase.go`, `internal/store/queries/journal.sql`, `internal/api/entries.go`,
`internal/ledger/apply.go` (pending and resolution cases).

## Definition of done
- Tests pass with `-race`; the racing test passes 20 consecutive runs.
- The two store functions follow the owner's spec; the pull request explains why limits are not re-checked on commit.
