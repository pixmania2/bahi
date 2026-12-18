# ADR-0001: Concurrency strategy and isolation level for posting

- **Status:** Accepted (2026-12-18)
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Posting an entry must, atomically, for every account the entry touches: read the current totals, check
limit flags and the closed state, write the lines, and move the totals. Two entries that share an account
must not both pass a limit check that only one of them can satisfy (double spend), must not lose an update,
and must not deadlock. This serves invariants 3 and 4 in `docs/design.md` §9.

Constraints: one PostgreSQL primary; one developer; the benchmark has to compare strategies, so more than
one must exist in code; the write path is the part of Bahi where a bug costs most.

Facts that shape the options:

- At READ COMMITTED, a row lock request that waits returns the **latest committed** version of the row
  once granted, so "lock, then read" sees fresh totals.
- An `UPDATE` that does not change key columns takes `FOR NO KEY UPDATE`. That is the weakest lock that
  still excludes other writers, and it does not block foreign-key checks on the row.
- A relative update (`set debits_posted = debits_posted + $1`) never loses an update at any isolation
  level. What an unlocked read-check-write loses is the **limit check**, not the arithmetic.
- SERIALIZABLE only guarantees anything if every transaction that touches the data runs at SERIALIZABLE.

## Options considered

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. Lock first.** READ COMMITTED; `select ... from account_balances where account_id = any($1) order by account_id for no key update`; check; write | Simple to reason about; no retries in the normal case; deadlock-free if every path locks in the same order; waiting is fair | Throughput on a hot account is serial; a lock-order mistake in any one path (commit, void, reverse) reintroduces deadlocks; one extra round trip | PostgreSQL docs, "Explicit Locking" and "Read Committed Isolation Level". To measure: W1/W2 |
| **B. Optimistic.** Read without lock; `update ... where account_id = $1 and version = $2`; zero rows means roll back and retry the whole transaction | No lock held while the service thinks; good when conflicts are rare | Retry storm on a hot account; work is thrown away; needs a retry loop with a bound and jitter; still takes row locks at the update, so deadlock order still matters | To measure: retry rate vs clients on W2 |
| **C. SERIALIZABLE and retry on 40001** | Least code: no explicit locks; the database finds the conflicts; also covers anomalies nobody thought of | Aborts under contention, including some false positives; every transaction must use it; retry must wrap the commit too; predicate-lock memory; hardest to predict | PostgreSQL docs, "Serializable Isolation Level". To measure: abort rate on W1 and W2 |
| **D. Conditional update only.** No prior read; relative `update` per account in id order; limit flags enforced by `CHECK` constraints on the row | Fewest round trips; the database enforces the limit at the moment of the write | Error reporting is cruder (a constraint name instead of "which line"); closed-account and asset checks still need a read; pushes business rules into constraint definitions | Not planned as a strategy. Its `CHECK` constraints are adopted as a backstop for every strategy (ADR-0002) |
| **E. Single writer.** One goroutine per ledger (or one advisory lock per ledger) applies entries in sequence | No row-lock contention; trivially ordered; this is how purpose-built ledgers get their speed | Assumes one service process, or needs leader election; a ledger's throughput is one core; a different architecture, not a strategy behind a switch | Out of scope for MVP; revisit with ADR-0006 |

## Recommendation (reviewer)

**A as the default**, with `FOR NO KEY UPDATE` rather than `FOR UPDATE`, and one helper that every mutating
path uses to lock balance rows (so the ordering rule lives in one place). Keep the `CHECK` constraints from
D in the schema whatever is chosen.

For the benchmark, implement **C before B**. C is the smallest change from A (set the isolation level, drop
the lock query, wrap in a retry loop) and it is the comparison most worth explaining. B needs its own SQL
and is the least interesting result. If time is short, the benchmark ships with A and C only.

Things this recommendation costs: each extra strategy runs the full property and concurrency suites, which
multiplies CI time and the number of failures to understand. That is the price of the headline comparison.

## Decision

Decided by Hardik Agrawal on 2026-12-18, in his words, edited for the record:

- **Default strategy: A, lock first**, at READ COMMITTED, with `FOR NO KEY UPDATE` on the balance rows and one
  helper that every mutating path uses to take those locks. Postings wait for each other instead of failing.
- **Comparison strategy for the benchmark: C, SERIALIZABLE with retry.** The headline result is lock-first
  against serializable with N writers on one hot account. Optimistic (B) waits for milestone M2.
- **Deadlocks are prevented, not handled:** every path locks balance rows in ascending account-id order, so
  no two transactions can each hold a row the other wants. A deadlock can only appear if a code path skips
  the helper, which is why the helper is the only place allowed to lock or update balance rows.
- The `CHECK` constraints from option D stay in the schema whatever the strategy.

## Consequences

- Positive: simple to reason about; no retries in the normal case; fair waiting; deadlock-free by
  construction; limit flags hold even if a strategy is wrong, because the database checks them.
- Negative / accepted risks: a hot account serialises its postings, which is the collapse the benchmark
  measures; every extra strategy runs the full test suites, multiplying CI time; the ordering rule is a
  convention that only the helper and its tests enforce.
- Follow-ups: a test that fails when a store function touches `account_balances` without the helper;
  `lock_timeout` in every transaction; a deadlock counter that must stay at zero; the SERIALIZABLE strategy
  (W5-04) with a retry loop that includes `COMMIT`.

## How we'll know we were wrong

Proposed signals, to be confirmed by the owner:

- Any deadlock (40P01) in the concurrency suite or a benchmark run under strategy A.
- On W1 at 64 clients, another strategy beats A's throughput by more than the run-to-run spread while its
  retry rate stays below a few percent.
- Lock wait dominates p99 on W1 (uniform accounts), which would mean contention is not where the design
  assumes it is.
