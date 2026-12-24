# Spec W5-01: concurrency scenarios and the deliberate race

- **Status:** Draft, waiting for the owner's approval. Drafted by Claude (handbook D15). The owner decided
  Q1 to Q3 on 2026-12-23 and 2026-12-24.
- **Implements:** design §13 (concurrency row, "the deliberate race"); ADR-0001 (lock first, no deadlocks). It tests
  invariants 1 to 8, 11, 12 and 14 of design §9 and changes none of them.
- **Used by:** W5-01, then W5-04, which runs the same scenarios under SERIALIZABLE.

The scenarios send real HTTP requests to the real handler, store and PostgreSQL, from many workers at once.

## 1. Rules for every scenario

| Id | Rule |
|----|------|
| R1 | A push runs 64 workers for about 5 seconds per scenario. The nightly run uses 256 workers for 2 minutes. Scenarios 1 and 5 end when their work is done, so the nightly run repeats them with new accounts until the time is up. |
| R2 | The service's connection pool has one connection per worker. With fewer, the workers wait in Go and only a few transactions meet in the database. |
| R3 | Each worker draws its requests from its own random source, made from one seed and the worker's number. A failing run prints the seed. Replaying a seed sends the same requests but cannot repeat their exact timing, so a replay may need several runs. |
| R4 | Each scenario lists the answers it allows. Any other answer fails the run, `500` always. |
| R5 | PostgreSQL's own deadlock counter (`pg_stat_database.deadlocks`) must not move during a scenario. |
| R6 | A `409 limit-exceeded` must name the account. Without the name, the refusal came from the database `CHECK`, which means the check under the lock was wrong. |
| R7 | The answers must match the journal: every `201` that is not a replay has exactly one entry or close, and every entry or close has such a `201`. `verify` cannot see this, because it only reads the database. |
| R8 | At the end `verify` runs on the scenario's tenant and must be clean. |
| R9 | A `503 retry-exhausted` is not an outcome. The worker sends the request again with the same key, up to 5 times, and a sixth `503` fails the run. The run reports how many there were (Q1). |

## 2. Scenarios

| # | Scenario | What the workers do | What must be true at the end |
|---|----------|---------------------|------------------------------|
| 1 | **Hot limited account** | One wallet whose debits are limited, funded with 1,000. Every worker debits 1 again and again until it is refused once. | Exactly 1,000 `201`. Exactly one `409 limit-exceeded` per worker. The wallet's available balance is 0. |
| 2 | **Uniform** | 1,000 accounts without limits. Two-line entries of random amounts between random pairs. | Only `201`. Each account's balance equals the sum of the accepted entries as the workers recorded them. |
| 3 | **Opposed pairs** | Two accounts, A and B. Half of the workers post A→B, the other half B→A. | Only `201`. No deadlock (R5). Balances as in 2. |
| 4 | **Mixed two-phase** | Ten accounts, three of them limited. Workers create pending entries. Each pending entry is then committed or voided by two to four workers at the same time. Each committed entry is then reversed by two to four workers at the same time (Q3). | Each pending entry has exactly one successful commit or void; every other attempt gets `409 already-resolved`. Creating one may also get `409 limit-exceeded`. Each committed entry has at most one successful reversal; the others get `409 already-reversed`, or `409 limit-exceeded` if the reversal would overdraw a wallet. After a last pass that voids what is still open, every pending total is 0. |
| 5 | **Same key storm** | 100 keys, each sent by several of the workers at once. About a third of the requests have a changed body. For 20 of the keys the entry debits an empty limited wallet, so it is refused. | See below. |
| 6 | **Post versus close** | One worker closes the ledger day by day, about ten times a second. The others post, reserve, commit and reverse with dates from two days before the watermark to three days after it, each on its own entries only. | An entry request sent after a close was answered, and dated in that closed period, never gets `201` (voids are exempt, invariant 7). The other answers are `201` and `409 period-closed`. At least 20 closes, and both answers seen, or the run proves nothing. |

**Scenario 5 in detail.** During the storm the answers `201`, `409 idempotency-key-in-progress`,
`409 idempotency-key-reused` and, for the 20 keys, `409 limit-exceeded` are allowed. Then the empty wallet is funded and
every request is sent once more, one at a time. In this last round, for each key:

1. One of the bodies is the winner. It gets the first decided answer again, marked as a replay. For the 20 keys that is
   the refusal, even though the wallet could now pay (ADR-0003 B).
2. Every other body gets `409 idempotency-key-reused`.
3. The journal has one entry for a key whose winner succeeded, and none for a key whose winner was refused.

## 3. Controls: the deliberate bugs

The first control, the deliberate race, runs scenario 1 against a store that is wrong on purpose. It must overdraw the wallet. If it does not, the
suite cannot see the bug it exists for.

| Id | Rule |
|----|------|
| K1 | The wrong store is compiled only with the build tag `racetest`. A normal build cannot contain it. |
| K2 | It differs from the real store in three ways: it reads the balance rows **without a lock**; it **skips the version check** after the update; and it updates the balance rows **one at a time, in ascending account id**. |
| K3 | It runs in a database of its own, where the two limit `CHECK` constraints are dropped. |
| K4 | It runs 10 rounds with a wallet funded with 100. At least 9 rounds must overdraw it: more than 100 `201` **and** a violation of invariant 4 in `verify`. A round that fails in any other way does not count. |
| K5 | It also runs with the constraints in place. Then exactly 100 debits succeed, and at least one refusal does not name the account (R6). |
| K6 | Second control, for deadlocks (Q2): scenario 3 runs against a store that locks the balance rows one at a time in random order. PostgreSQL's deadlock counter (R5) must rise. This store is also compiled only with `racetest`. |
| K7 | Both controls run on every push, in their own CI step. |

**Why K2 has three parts.** The issue asks only for the missing lock. In a prototype of the current code (64 workers,
4 cores), that alone did not overdraw the wallet:

| Wrong store, constraints dropped | Result |
|----------------------------------|--------|
| No lock | No overdraft. The version check after the update answered most requests with `500`, and the wallet never ran empty |
| No lock, no version check | No overdraft in 2 rounds, and the wallet never ran empty. Deadlocks, because the single `UPDATE` reaches its rows in no fixed order |
| No lock, no version check, rows sorted in the same single `UPDATE` | Overdrawn in 11 of 13 rounds. The database did not always follow the sorted order |
| No lock, no version check, one row at a time in order (**K2**) | Overdrawn in 23 of 23 rounds, by 62 or 63 |

With the constraints in place, the store of K2 let through exactly 1,000 debits in 3 of 3 rounds. The counts of
scenario 1 therefore cannot tell a missing lock from a correct one while the constraints are there. R6 can.

The store of K6 caused 116 deadlocks in a 5-second run of scenario 3, and none in scenario 2. Random pairs out of 1,000
accounts rarely meet, so only scenario 3 can show a wrong lock order.

R2 comes from the same prototype: with 4 connections instead of 64, the overdraft shrank from about 62 to 2 or 3.

## 4. Owner decisions

| # | Question | Decision |
|---|----------|----------|
| Q1 | May a scenario get `503 retry-exhausted`? *(2026-12-23)* | Yes. The worker retries with the same key, and the run reports the count (R9) |
| Q2 | Should there be a second control, for deadlocks? *(2026-12-23)* | Yes (K6) |
| Q3 | Should scenario 4 also race reversals? *(2026-12-24)* | Yes (scenario 4) |

## 5. Not covered

- **Lease takeover.** It needs a request that hangs for 30 seconds. `TestLeaseTakeover` and `TestLostLeaseRollsBack`
  test it with a short lease.
- **A process or connection that dies.** That is W5-02.
- **Speed.** That is W6. This suite reports no throughput.
