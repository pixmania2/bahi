# ADR-0002: Balance storage

- **Status:** Proposed
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Bahi must return posted, pending and available balances with read-your-writes, enforce limit flags on every
posting, answer "balance as of a business date", and produce statements with a running balance. The journal
(entry lines) is the truth; the question is whether and where a derived balance is stored. This serves
invariants 3 and 4 and decides where the hot-account bottleneck sits.

A limit check needs the current balance *inside* the posting transaction. Any option that cannot provide a
consistent current balance cheaply forces the check to scan lines.

## Options considered

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. Running totals on the `accounts` row** | One table; O(1) reads | The account row is wide and mostly static, so every posting rewrites a wide row; the application role needs `UPDATE` on `accounts`; a `FOR UPDATE` lock on that row also blocks foreign-key checks from other transactions | Original sketch |
| **B. Compute from lines on every read** | No derived state, so nothing can drift; no hot row to update | Limit check becomes an aggregate over the account's history inside the write transaction, and still needs a lock to be correct; read cost grows without bound | Works for small ledgers only |
| **C. Narrow `account_balances` row, one per account, updated in the posting transaction** | O(1) reads and checks; small fixed-width row gives cheap, mostly heap-only updates; the only updatable ledger table, so privileges stay tight; natural place for `CHECK` constraints and a `version` | Derived state can drift if any path forgets to update it, so it needs a drift check; the hot row is still hot | To measure: W2; dead-tuple growth on the hot row |
| **D. `balance_after` stored on each line** | Statement running balance is free; history of the balance is explicit | Needs the same lock as C to compute; back-dated entries make "after" ambiguous (after in posting order, not in date order); several lines per account per entry complicate it | Common in bank statement tables, where back-dating is not allowed |
| **E. Asynchronous projection** (totals maintained by a consumer of the outbox) | Write path does not touch a balance row at all | No read-your-writes; limit flags cannot be enforced; contradicts goal G5 and invariant 4 | Rejected by requirements |

Sub-decisions under C:

| Topic | Options | Proposal |
|-------|---------|----------|
| What the row stores | Signed balance vs four unsigned cumulative totals | Four totals (`debits_posted`, `credits_posted`, `debits_pending`, `credits_pending`). Posted totals only grow, which makes overflow, monotonicity and drift easy to reason about |
| Limit enforcement in the database | None vs `CHECK` on the row | `CHECK`, with the two limit flags copied onto the row at account creation (flags are immutable) |
| Balance as of a date | Snapshots per period vs sum of posted lines up to the date vs current totals minus posted lines after the date | Lines only, via the partial index on `(account_id, effective_date, ...)`. Pick "up to" or "minus after" by which side of the date is smaller, or start with "up to" and measure. No snapshot table in MVP |
| Row bloat on hot accounts | Default vs lower `fillfactor` and tuned autovacuum on this table | Lower `fillfactor` so updates stay on the page; check dead tuples in the benchmark |
| Hot-account relief | Sharded sub-accounts; batching entries per commit; lock-free delta rows for accounts without limit flags | None in MVP. Measure the collapse first, then write the follow-up ADR with numbers |

## Recommendation (reviewer)

**C**, with the four sub-proposals above. Drop `balance_snapshots` from MVP: it is an optimisation for a
query whose cost has not been measured, and it adds a second derived structure to keep correct.

The one thing C must be paired with is the drift check (invariant 3 in `bahi verify`), run after every
concurrency test and benchmark. Without it, C is a cache nobody validates.

## Decision

_To be written by the owner._

## Consequences

- Positive: _owner_
- Negative / accepted risks: _owner_
- Follow-ups if C is chosen: drift query in `verify`; an `account_balances` row is created in the same
  statement as its account; no code path other than the store's posting functions may update the table.

## How we'll know we were wrong

Proposed signals:

- `verify` ever reports drift between totals and lines.
- As-of balance or statement queries exceed an agreed latency on an account with a million posted lines
  (then add snapshots at period close).
- The hot row's dead tuples grow faster than autovacuum clears them during W2, visible as rising update
  latency within a run.
