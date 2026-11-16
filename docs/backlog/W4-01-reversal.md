# W4-01 · Reversal

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 4 | W3-01 | AI draft on top of `ledger.Reverse`, owner review | Sonnet | 2 |

## Context
Entries are never edited. A correction is a new `post` entry with every line's direction flipped and
`reverses_entry_id` set (design §8.5). It has its own `effective_date`, which must be after the close
watermark even when the original is in a closed period. An entry can be reversed at most once (unique index);
a reversal cannot itself be reversed. Whether a reversal must obey limit flags is open question Q4; the
proposal, implemented here, is **yes**: it goes through the normal posting path.

## Scope
- `POST /v1/entries/{id}/reverse` body `{effective_date, description?}` → `201` with the reversal entry.
- Store function that loads the original (same tenant), calls `ledger.Reverse`, then reuses the posting path
  of W3-01 (same locks, idempotency, outbox event `ledger.entry.posted.v1` with `reverses_entry_id`).
- `GET /v1/entries/{id}` shows `reversed_by` on the original and `reverses_entry_id` on the reversal.
- Errors: `404`; `422 not-reversible` for `pending`, `void`, or an entry that is itself a reversal;
  `409 already-reversed` with `reversed_by` (also from the unique violation).

## Out of scope
Partial reversal; "force" reversal that bypasses limits.

## Acceptance tests
- Post, then reverse → each account's `debits_posted − credits_posted` is back to its value before the post;
  both cumulative totals have grown (totals never decrease).
- Reverse twice with different keys → `409 already-reversed`; with the same key → replay.
- Two goroutines reverse the same entry → exactly one reversal.
- Reverse a reversal → `422`. Reverse a pending entry → `422`. Reverse a `commit` entry → `201`.
- Original dated in a closed period, reversal dated after the watermark → `201`; reversal dated inside → `409 period-closed`.
- Reversal that would overdraw a limited account → `409 limit-exceeded`, original still not reversed.
- The cheque-bounce sequence from `docs/reference/from-accounting-product.md` §3 (receipt, then reversal on
  the bounce date) yields the expected balances.

## Files likely touched
`internal/store/reversal.go`, `internal/api/entries.go`, `internal/store/queries/journal.sql`.

## Definition of done
- Tests pass with `-race`. No new code path updates `account_balances` outside `lockBalances`.
- Pull request states the Q4 behaviour implemented so it is easy to find if the decision changes.
