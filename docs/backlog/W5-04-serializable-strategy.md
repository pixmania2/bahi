# W5-04 · Second concurrency strategy: SERIALIZABLE with retry

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 5 | W5-01 | Claude writes the retry loop, the switch and the CI matrix; owner checks the retry covers `COMMIT` | Sonnet | 2 |

## Context
The benchmark compares concurrency strategies (ADR-0001 Proposed). The default locks balance rows first at
READ COMMITTED. This issue adds the comparison: SERIALIZABLE isolation with no explicit balance locks,
retrying on serialization failure. Everything else in the write path is shared. (A third, optimistic
version-check strategy is deferred to milestone M2.)

Facts to respect:
- SQLSTATE `40001` (and `40P01`) can be raised by **any** statement, including `COMMIT`. The retry must
  wrap the whole transaction, including the idempotency insert.
- A retry reruns the function with a fresh transaction; it must not reuse the entry id's side effects
  (the id itself may be reused; nothing was committed).
- Retries are bounded (default 5) with jittered backoff; after that return `503 retry-exhausted` with
  `Retry-After`. The client may retry with the same idempotency key.
- The outbox insert still happens after the balance updates, which preserves per-account event order.

## Scope
- Config `BAHI_CONCURRENCY_STRATEGY=lock|serializable` (default `lock`), read once at start.
- `InTenantTx` gains an options struct: isolation level and retry policy. The posting, two-phase,
  reversal and close paths call one `withStrategy` wrapper.
- Under `serializable`, `lockBalances` reads the rows without a lock clause; the ledger advisory lock for
  period close is kept as is.
- Metrics hooks (counters only; exported in W6-02): retries by reason, retry-exhausted.
- CI matrix: the property (push budget), concurrency and fault suites run under both strategies.

## Out of scope
Optimistic strategy; changing the default; benchmark runs (W6-03).

## Acceptance tests
- All of W3-01, W3-03, W4-01, W4-02 acceptance tests pass under `serializable`.
- Concurrency scenarios 1 to 6 pass under `serializable` (successes may come after retries; counts and
  verify must still be exact).
- A test with a hook forcing five consecutive `40001` errors → `503 retry-exhausted`, nothing stored; then
  a retry with the same key → `201`.
- The concurrent same-key test passes under `serializable` (the second request may see a serialization
  failure first; after retry it must replay).

## Files likely touched
`internal/store/store.go`, `internal/store/strategy.go`, `internal/store/locks.go`, `.github/workflows/ci.yml`.

## Definition of done
- Both strategies green in CI; push CI total under five minutes (move long cases to nightly if needed).
- The pull request explains why the retry must include `COMMIT`, and the owner has confirmed it in review.
