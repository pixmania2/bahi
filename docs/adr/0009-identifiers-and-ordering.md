# ADR-0009: Identifiers and ordering

- **Status:** Accepted (2026-12-18)
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Every entity needs an identifier, and three features need an order: statements (lines in a stable
sequence), the outbox relay (publish order), and consumers (which event came first for an account). The
stack's convention is UUIDv7 for entities. PostgreSQL 16, the pinned version, has no built-in UUIDv7
generator (PostgreSQL 18 added one). It is tempting to let a time-ordered id answer the ordering questions
too; this ADR separates the two.

Facts that shape the options:

- A UUIDv7 carries a millisecond timestamp from the clock of whoever generated it. Two service instances
  with skewed clocks, or two ids in the same millisecond, are not ordered by when their transactions
  committed.
- A database sequence is assigned at insert, not at commit. A lower value can become visible after a
  higher one.
- The only order the database guarantees for free is the order in which transactions that share a row
  lock acquire it.

## Options considered: entity identifiers

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. UUIDv7 generated in the service** | Known before the insert, so lines, outbox payload and hash can be built in memory; inserts land at the right edge of the index; one format across the stack | Needs a generator in Go (a dependency or about thirty lines); creation time is readable from the id; order is approximate | RFC 9562 |
| **B. UUIDv4** | No time leak; generator is built into Postgres | Random inserts across the whole index: more page splits and more WAL on large tables | |
| **C. `bigint` identity** | Smallest; fastest index | Enumerable; not unique across tenants or systems; awkward for clients that must refer to an id before the response arrives; departs from the stack convention | |
| **D. UUIDv7 generated in the database** by a PL/pgSQL function | One source of time (the database clock) | The id is unknown until the insert returns, which forces extra round trips or `RETURNING` plumbing; a hand-written function to maintain until an upgrade to PostgreSQL 18 | |
| **E. Client-supplied entry ids** | Doubles as the idempotency key | Changes the API for every producer (ADR-0003 option D) | |

## Options considered: ordering

| Need | Options | Proposal |
|------|---------|----------|
| Statement order within an account | `created_at`; entry id; a per-account sequence | `(effective_date, entry_id, line_no)`. Deterministic and stable for pagination. It is **not** the order in which the balance changed, and does not claim to be |
| Relay publish order | Entry id; `created_at`; a `bigint` identity on the outbox | `outbox.seq` identity, read as `published_at is null order by seq` with no high-water mark (ADR-0004) |
| Per-account causal order for consumers | Timestamps; ids; a counter on the balance row | `account_balances.version`, incremented under the row lock and carried in events. This is the only value in the system that reflects true per-account order |
| Global total order of entries | A ledger-wide sequence taken under a lock; commit LSN from the WAL | None. It would serialise all postings in a ledger. If a consumer ever needs it, that is the case for change data capture |

## Recommendation (reviewer)

**A** for every entity (tenants, ledgers, accounts, entries, statements, matches, breaks, events), with the
ordering proposals above and one rule written into the code review checklist: **nothing may depend on id
order or on `created_at` for correctness.** Ids sort roughly by time, which is useful for index locality
and for humans reading logs, and nothing else.

Whether the generator is a library or local code is the owner's call under the repository's "ask before
adding a dependency" rule. Either way it needs a test that ids generated in a tight loop are unique and
well-formed (version and variant bits).

## Decision

Decided by Hardik Agrawal on 2026-12-18, in his words, edited for the record:

- **Option A: UUIDv7 generated in the service** for every entity, using the `github.com/google/uuid`
  library (it provides version 7), not hand-written code. Approved as a dependency under the repository's
  "ask before adding a dependency" rule.
- **The ordering proposals above are accepted**, with one rule for code review: nothing may depend on id
  order or on `created_at` for correctness. Per-account order comes from `account_balances.version`;
  statements order by `(effective_date, entry_id, line_no)`; the relay orders by `outbox.seq`. There is no
  global order of entries.

## Consequences

- Positive: ids are known before insert, so lines, outbox payload and hash are built in memory; index inserts
  stay at the right edge; one id format across the stack.
- Negative / accepted risks: ids leak their creation time (acceptable for a synthetic-data portfolio); one
  more dependency to keep updated.
- Follow-ups: a test that ids generated in a tight loop are unique and carry the right version and variant
  bits; a property test that shuffles commit order against id order; contract text that ids are opaque and
  unordered.

## How we'll know we were wrong

Proposed signals:

- A bug whose root cause is code that assumed id or timestamp order.
- A consumer requirement for a total order across accounts.
- Index bloat or WAL volume on `entries` or `entry_lines` that differs sharply from expectations for
  right-edge inserts (which would mean ids are not arriving in roughly increasing order).
