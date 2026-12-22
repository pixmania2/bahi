# W4-02 · Period close

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 4 | W3-01 | AI draft, owner review line by line | Sonnet | 3 |

## Context
A ledger has a forward-only close watermark: the greatest `closed_through` in the append-only
`period_closes` table (ADR-0011 Proposed). An entry needs `effective_date > watermark`. The race to prevent:
a posting reads the old watermark, a close commits, the posting then commits an entry dated inside the closed
period. Postings take a **shared** transaction-level advisory lock on the ledger (already in W3-01); the
close takes the same lock **exclusively**, so it waits for in-flight postings and later postings see the new
watermark. Open pending entries do not block a close. There is no re-open.

## Scope
- `POST /v1/ledgers/{id}/close` body `{closed_through: "YYYY-MM-DD"}` → `201` `{ledger_id, closed_through,
  previous_closed_through, closed_at, closed_by}` (contract `bahi/v1`). On or before the watermark →
  `422 close-not-forward`; later than today in Asia/Kolkata → `409 close-in-future`. Scope `ledger:close`. Idempotency helper.
- Store function: exclusive advisory lock (same key derivation as postings: one shared helper), then read
  `closed_at` from `clock_timestamp()` (after the lock is held, so it is later than the `created_at` of every
  posting that got in first), check
  `closed_through` > current watermark else `422 close-not-forward` with the current value, insert the
  `period_closes` row, insert outbox event `ledger.period.closed.v1`.
- `GET /v1/ledgers/{id}` includes `closed_through` (null if never closed).

## Out of scope
Re-open; period definitions; blocking on pending entries; closing-entries (income to equity) automation.

## Acceptance tests
- Close through 31 March → posting dated 31 March `409 period-closed`; dated 1 April `201`.
- Close through 28 February after that → `422 close-not-forward`. Same date again with a new key → `422`; with the same key → replay.
- Pending entry created in March, ledger closed through March, commit dated 2 April → `201`; commit dated 30 March → `409`.
- **Racing test:** a test hook (channel) pauses a posting dated 15 March after it has taken the shared lock
  and read the watermark; a close through 31 March is started and must block; release the posting; then the
  close completes. Afterwards the March entry exists, and `created_at` of the entry is earlier than
  `closed_at`. Repeat with the posting started after the close holds the lock → posting gets `409`.
- Stress: 32 goroutines post entries with random March/April dates while one closes March; afterwards no
  entry dated ≤ 31 March has `created_at` later than the close's `closed_at`.

## Files likely touched
`internal/store/close.go`, `internal/store/locks.go` (ledger lock helper), `internal/api/ledgers.go`.

## Definition of done
- Tests pass with `-race`; the racing test is deterministic (hooks, no sleeps).
- Every mutating store function goes through the ledger-lock helper (source-grep or lint test).
- Pull request explains why a shared row lock on the ledger row was not used.
