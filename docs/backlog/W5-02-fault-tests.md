# W5-02 · Fault tests: death before commit, lost response after commit

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 5 | W3-01, W4-03 | AI draft, owner review | Sonnet | 3 |

## Context
Design §8.3 lists what happens when a request dies part-way. Two cases carry the whole guarantee, and this
issue tests exactly those two; it is not a fault-injection framework.
- **Before commit:** the transaction is rolled back; no entry, no idempotency key, no outbox row. A retry
  with the same key executes once.
- **After commit, before the response arrives:** everything is committed; the client does not know. A
  retry with the same key replays the stored response.

## Scope
- A test-only hook interface in the store (no-op in production builds) with two points:
  `BeforeCommit` and `AfterCommit`.
- Test A: at `BeforeCommit`, the test terminates the transaction's backend from another connection
  (`select pg_terminate_backend(pid)`); the request fails with `5xx`; assert nothing was stored; resend
  with the same key → `201`; exactly one entry; verify clean.
- Test B: at `AfterCommit`, the handler's connection to the client is closed (use a custom
  `http.ResponseWriter`/hijack or cancel the client) so the client sees an error; resend with the same key →
  same entry id, `Idempotent-Replayed: true`; exactly one entry and one outbox row; verify clean.
- Run both tests for `post`, `commit` and `reverse`.

## Out of scope
Toxiproxy, network partitions, relay faults (M2), disk faults.

## Acceptance tests
The two tests above across the three operations (six cases), deterministic, no sleeps, passing 20
consecutive runs.

## Files likely touched
`internal/store/hooks.go`, `tests/fault/*_test.go`.

## Definition of done
- Hooks add no dependency and no measurable cost when unset (a nil check).
- Nightly workflow runs the fault tests; push CI may skip them if they exceed the time budget.
- Pull request explains why the "commit outcome unknown" case reduces to one of these two.
