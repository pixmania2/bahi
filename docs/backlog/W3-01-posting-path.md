# W3-01 · Posting path: `POST /v1/entries` with idempotency and outbox

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 3 | W2-03, W2-04, W2-05 | **Owner spec:** step order and lock order (from ADR-0001), approved before the session. Claude implements | Sonnet | 3 |

## Context
This is the headline path. One transaction at READ COMMITTED does everything (design §8.1; ADR-0001,
ADR-0003, ADR-0004, all Proposed). The order of steps is part of the design:
1. `set_config('app.tenant_id', ...)` (already done by `InTenantTx`).
2. Before this transaction, the **claim** transaction of design §7.1 (ADR-0003 option B) has inserted or
   taken over the key as `in_progress` with this attempt's `lease_token`, or answered the request already
   (replay, `idempotency-key-reused`, `idempotency-key-in-progress`). Take a savepoint here.
3. Shared advisory lock on the ledger (`pg_advisory_xact_lock_shared`, two-integer form: a constant class
   id and a hash of the ledger id), then read the close watermark (`max(closed_through)`).
   `effective_date` on or before it → `409 period-closed`. The entry's `created_at` is `clock_timestamp()`
   read **after** this lock is held (not `now()`, which is the transaction start time).
4. Resolve accounts (by id, or by code within the ledger). Lock their `account_balances` rows with
   `SELECT ... WHERE account_id = ANY($1) ORDER BY account_id FOR NO KEY UPDATE`.
5. `ledger.NewEntry` and `ledger.Apply` against the locked rows.
6. Insert the entry and its lines; update the balance rows (relative update, `version = version + 1`).
7. Insert one `outbox` row. **This must come after step 4.**
8. `UPDATE idempotency_keys ... SET status = 'completed', response ... WHERE lease_token = $mine`; zero rows →
   roll back (another attempt owns the key). On a business error (`409`/`422`): roll back to the savepoint,
   store the problem response the same way, commit. Commit.

The request hash is SHA-256 over method, route pattern and a deterministic re-encoding of the validated
request struct (not the raw bytes). The entry id is a UUIDv7 generated in the service (ADR-0009).

## Scope
- `internal/store`: `lockBalances(tx, accountIDs)`: the only function allowed to lock or update
  `account_balances`; `PostEntry(ctx, principal, input, key, hash) (EntryResult, replayed bool, err)`.
- Shared idempotency helper used by this and every later mutation (`begin`, `finish`).
- `POST /v1/entries` with body `{ledger_id, effective_date, description, external_ref{system,id}?, mode, lines[]}`
  where a line is `{account_id | account_code, direction: "debit"|"credit", amount_minor}`. Only
  `mode: "post"` in this issue; `"pending"` returns `400` until W3-03.
- `GET /v1/entries/{id}` returning header, lines, `status` (`posted` here), `reverses_entry_id`, `reversed_by`.
- Outbox row: topic `ledger.entries.v1`, partition key = ledger id, type `ledger.entry.posted.v1`, a
  CloudEvents 1.0 envelope with `data` = entry header, lines (account id, code, asset, direction, amount)
  and each touched account's `version` after the entry; `traceparent` copied from the request.
- UUIDv7 generation: propose library or local code in the pull request and wait for the owner's choice.
- Map database errors: unique violation on external ref → `409 duplicate-external-ref` with `entry_id`;
  check violation on a limit constraint → `409 limit-exceeded`; `lock_timeout` → `503 retry-exhausted`.

## Out of scope
Pending entries, reversal, close endpoint, relay, other concurrency strategies.

## Acceptance tests
Through the HTTP handler against Testcontainers:
- Balanced two-line entry → `201`; balances moved; one outbox row; one idempotency row.
- Same key and body again → same body, `Idempotent-Replayed: true`, still one entry and one outbox row.
- Same key, body with keys in a different order → replay. Same key, different amount → `409`.
- Different key, same `external_ref` → `409 duplicate-external-ref` carrying the first entry's id.
- Unbalanced → `422 unbalanced-entry` with asset and both sums; no entry stored; the `422` is remembered under the key
  (ADR-0003 option B).
- Unknown account → `422`; account of another tenant → `422 unknown-account` (indistinguishable from unknown).
- Limited account that would go negative → `409 limit-exceeded`; retry with the same key after funding → the
  same `409`, replayed; with a new key → `201` (ADR-0003 option B).
- 20 goroutines post with the **same** key → exactly one entry. A request that arrives while the first is
  running gets `409 idempotency-key-in-progress`; after retrying, all 20 have the same entry id.
- 50 goroutines post distinct entries debiting one limited account funded for exactly 10 of them → exactly
  10 succeed, 40 get `409`, final balance is zero, no deadlock errors.
- Entry dated on the watermark → `409 period-closed` (insert a `period_closes` row directly in the test).

## Files likely touched
`internal/store/posting.go`, `internal/store/idempotency.go`, `internal/store/locks.go`,
`internal/store/queries/journal.sql`, `internal/api/entries.go`, `internal/ids/uuidv7.go`.

## Definition of done
- All acceptance tests pass with `-race`, 20 consecutive runs of the two concurrency tests without a failure.
- A source-grep test fails if any file other than `locks.go` mentions `account_balances` in an `UPDATE` or lock.
- `PostEntry` and `lockBalances` follow the owner's step-order spec; the pull request explains the step order and what breaks
  if steps 4 and 7 are swapped.
