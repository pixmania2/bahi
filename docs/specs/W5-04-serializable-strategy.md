# Spec W5-04: SERIALIZABLE with retry

- **Status:** Approved by the owner on 2026-12-24, by merging PR 61. Drafted by Claude (handbook D15). Q1 to Q3 are
  decided as recommended: option A, 10 attempts, option A.
- **Implements:** ADR-0001, comparison strategy C, for the benchmark (W6-03). The default stays lock first.
- **Changes no invariant.** Invariant 7 needs an extra step under this strategy (section 2).
- **Based on:** the steps P0 to P10 of `W3-01-posting-steps.md` and the scenarios of `W5-01-concurrency-scenarios.md`.

The issue says that only the isolation level, the balance lock and the retry differ, and that the ledger's advisory lock stays
as it is. A prototype of exactly that broke invariant 7, caused deadlocks and gave up too often on a hot account. This spec
says what else has to change.

## 1. What differs from lock first

| Id | Step | Lock first | Serializable |
|----|------|------------|--------------|
| S1 | P0, claim the key | READ COMMITTED | The same, and not retried. The claim is one short transaction that locks its own key row |
| S2 | P1, isolation level | READ COMMITTED | SERIALIZABLE |
| S3 | P3, period check | Advisory lock, then read the watermark | The same, plus a check that the watermark is not out of date (Q1) |
| S4 | P5, balance rows | Read and lock, in ascending account id | Read without a lock |
| S5 | P7, balance update | One statement for all rows | One statement per row, in ascending account id, sent together in one round trip |
| S6 | P1 to P10 | Run once | Run again from P1, in a new transaction, after SQLSTATE `40001` or `40P01` from any statement **or from `COMMIT`** |
| S7 | Retries used up | Does not happen | Release the key, answer `503 retry-exhausted` with `Retry-After: 1`. Nothing is stored |

- **Why S6 includes `COMMIT`.** Under SERIALIZABLE, PostgreSQL may find a conflict only when the transaction commits. Then
  nothing was written, so the attempt has to run again like any other.
- **Why S6 cannot post twice.** `40001` and `40P01` mean that the transaction rolled back. A lost connection does not mean
  that, so it is never retried inside the service. If the lease ran out and another attempt took the key, P9 finds that on
  the next run and stores nothing (T4).
- **Why S5.** Without the locks of P5, the single `UPDATE` reaches its rows in no fixed order and two postings can deadlock.
  ADR-0001 wants every path to lock rows in ascending account id. One statement per row in that order does this.
- Reads (balances, statements, single entries) do not change.

## 2. The closed-period gap

Under SERIALIZABLE a transaction sees the database as it was at its first statement, however long it waits afterwards.

1. A close holds the ledger's lock and is about to commit.
2. A posting dated in that period starts. Its view of the database is fixed now, before the close.
3. The posting waits for the ledger's lock. The close commits, and the posting goes on.
4. The posting reads the watermark in its old view, finds the period open, and commits.

In the prototype this answered `201`, and `verify` reported a violation of invariant 7. PostgreSQL does not
object, because the result equals running the posting before the close. Lock first has no such gap: each of its statements sees
the latest committed data. Scenario 6 passed with the gap in place, so it needs a test of its own (A2).

## 3. Decided questions

### Q1. How does a posting notice that its view is older than the last close?

| Option | For | Against |
|--------|-----|---------|
| **A. A close counter on the ledger row (chosen).** New column `ledgers.closes`. Every close raises it, under both strategies. A serializable posting locks the ledger row with `FOR SHARE`; if a close changed the row since the posting's view began, PostgreSQL answers `40001` and the posting runs again | PostgreSQL does the check. Postings do not wait for each other. In the prototype the case above answered `409 period-closed` | A migration. The app role gets `UPDATE` on this one column of `ledgers`, which it can only insert into today. One more statement per posting |
| **B. Take the ledger lock before the transaction starts,** as a session lock | No migration | A session lock outlives its transaction, so a missed unlock blocks closes until the connection ends. Commit and reversal must first look up their ledger. More round trips, which slows only this side of the benchmark |

### Q2. How many attempts before `503 retry-exhausted`?

The issue says 5. Prototype, 64 workers, 4 cores, one 5-second run each. "Gave up" counts `503` answers. A worker sends a refused
request up to 5 more times (W5-01, R9), and the scenario fails if all six are refused.

| Attempts, first wait | Hot account | Opposed pairs | Uniform |
|----------------------|-------------|---------------|---------|
| 5, up to 10 ms | gave up 1,004 times, **fails** | 1,486, **fails** | 30, passes |
| 5, up to 40 ms | 810, **fails** | 730, **fails** | 21, passes |
| **10, up to 40 ms (chosen)** | 53, passes | 69, passes | 0, passes |

The wait before each new attempt is random, between zero and a limit that doubles each time up to 500 ms. With 10 attempts all
six scenarios passed. The cost is latency: a request that uses all its attempts waits about 1.5 s on average before its `503`.

### Q3. How does the nightly run (256 workers) work under this strategy?

With 256 workers and 10 attempts, the hot account gave up 1,276 times and failed. With 15 attempts it passed.

| Option | For | Against |
|--------|-----|---------|
| **A. 64 workers for 2 minutes (chosen)** | Tests correctness for longer without turning a known slowdown into a red build. The benchmark also stops at 64 clients | 256 workers are never tested under this strategy |
| **B. 256 workers, and R9 allows any number of repeats** | Same load for both strategies | A request that never gets through no longer fails the run |

## 4. Tests

| Id | Test |
|----|------|
| A1 | Scenarios 1 to 6 pass under both strategies, with rules R1 to R9, no deadlock among them (R5) |
| A2 | The case of section 2, forced step by step: the posting answers `409 period-closed` and `verify` is clean. The same for a commit and a reversal |
| A3 | A hook makes every allowed attempt fail with `40001`: `503 retry-exhausted`, nothing stored. The same key again: `201` |
| A4 | A `40001` raised by `COMMIT` itself is retried, and the entry exists once |
| A5 | The store, API, property and fault tests pass under both strategies |

## 5. For the benchmark (W6-03)

- **Time-ordered ids cause conflicts between unrelated postings.** PostgreSQL tracks what a transaction read by index page.
  New entry ids are close together, so concurrent postings share a page. Uniform postings between 1,000 accounts still caused
  1,561 to 2,406 aborts in about 5 seconds.
- **Table statistics change the result.** Uniform runs of the same length ended with 861 to 2,943 entries. In a database without
  fresh statistics, a posting was seen to lock the whole `entries` table for conflict tracking. After `ANALYZE` it did not. The
  benchmark should control this.
