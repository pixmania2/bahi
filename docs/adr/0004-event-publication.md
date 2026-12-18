# ADR-0004: Event publication

- **Status:** Accepted (2026-12-18)
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Other services learn about ledger activity from events on Redpanda. An event must exist if and only if
the entry committed (proposed invariant 12). Writing to the database and to the broker as two separate
actions can fail between them in either order: an entry with no event, or an event for an entry that
rolled back. Consumers also need a usable ordering guarantee.

Constraints: no consumer of these events exists until later projects; local stack is one Postgres and one
Redpanda node; every extra moving part is operated by one person.

## Options considered

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. Outbox table with a polling relay** | Event row commits with the entry; relay is a small loop in the same codebase; easy to test with Testcontainers; at-least-once is simple to reason about | Polling adds latency (the poll interval) and idle load; one active relay to keep ordering; published rows must be cleaned up | To measure: outbox lag at benchmark rates |
| **B. Outbox with `LISTEN/NOTIFY` wake-up** | Same guarantees as A with near-zero idle latency | Notifications are lost while the relay is disconnected, so polling is still needed as the fallback; a dedicated connection | A later optimisation of A, not an alternative |
| **C. Change data capture** (Debezium or a logical-replication client reading the outbox or the journal) | Events come from the WAL in commit order, which solves ordering properly; no polling; no publish code in the service | Kafka Connect and Debezium to run and upgrade; a replication slot that retains WAL and can fill the disk if the consumer stops; harder to test locally; payload shaping moves into connector configuration | The standard answer at scale; cost is operational |
| **D. Publish after commit from the request path** (dual write) | No extra table | Loses events on a crash between commit and publish; no ordering; this is the bug the ADR exists to avoid | Rejected |
| **E. Publish first, write the ledger from a consumer** (log as source of truth) | The log orders everything | The API can no longer answer synchronously with a committed entry; limit checks move to a consumer; a different product | Rejected by goal G5 and invariant 4 |

Sub-decisions under A:

| Topic | Options | Proposal |
|-------|---------|----------|
| What a row holds | Reference to the entry (relay builds the event) vs the complete event | Complete event (id, type, subject, time, traceparent, data). The relay is a pipe and never reads ledger tables |
| How the relay finds work | High-water mark on `seq` vs `published_at is null` | `published_at is null order by seq`. A sequence value is assigned at insert, not at commit, so a high-water mark can skip a row that commits late |
| Concurrency | Several workers with `SKIP LOCKED` vs one active relay | One active relay, held by a session advisory lock. Several workers would publish out of order |
| Ordering promise | Global; per ledger; per account | Per account: events touching the same account are published in commit order (argument in the design doc §8.4). Not global |
| Partition key | Account id vs ledger id | Ledger id. An entry touches several accounts, so an entry event has no single account to key on |
| When a row is marked published | Before send; after broker acknowledgement | After acknowledgement with an idempotent producer and `acks=all` |
| Cleanup | Never; delete after N days; partition and drop | Delete published rows older than 7 days from the relay |
| Access | Application reads its own rows vs insert-only | Application role: `INSERT` only. Relay role: read, mark, delete. The table has no RLS because the relay serves every tenant |
| Poison row | Skip; dead-letter; stop | Stop and alert. Skipping breaks the ordering promise |

## Recommendation (reviewer)

**A**, with the sub-proposals above, behind an `EventPublisher` port so tests can use an in-memory
publisher. Do not build B until lag is measured and matters.

Two cautions. First, the per-account ordering promise depends on a rule in the write path (the outbox
insert happens after the balance rows are locked) that nothing in the schema enforces; it needs a test
that fails when the rule is broken. Second, since nothing consumes these events for months, the relay is
at risk of being built once and never exercised. A minimal consumer in the test suite that rebuilds
balances from events and compares them with `account_balances` would keep it honest.

## Decision

Decided by Hardik Agrawal on 2026-12-18, in his words, edited for the record:

- **Option A: a transactional outbox with a polling relay.** The event row is written in the same
  transaction as the entry, so an entry and its event commit together or not at all. A small relay process
  publishes outbox rows to Redpanda. Change data capture (option C) is not worth its infrastructure at this
  scale; `LISTEN/NOTIFY` (option B) is added only if measured lag matters.
- **The sub-proposals above are accepted:** the row holds the complete event, so the relay never reads ledger
  tables; the relay finds work with `published_at is null order by seq`; one active relay, held by a session
  advisory lock; a row is marked published only after the broker acknowledges it (idempotent producer,
  `acks=all`); published rows are deleted after 7 days; the application role may only insert into the outbox.
- **Ordering is per account, not global.** Events that touch the same account are published in the order
  their transactions committed; unrelated accounts may interleave. The partition key is the ledger id, and
  every event carries each touched account's balance `version`, so a consumer can detect a gap.
- **Delivery is at least once.** Consumers drop duplicates by event `id`. A row that cannot be published
  **stops the relay and raises an alert**; it is never skipped, because skipping would break the ordering
  promise.

## Consequences

- Positive: no lost or phantom events; the relay is small, lives in the same codebase and is testable with
  Testcontainers; consumers can verify ordering themselves through versions.
- Negative / accepted risks: publish latency of up to one poll interval; one relay is a throughput ceiling;
  every consumer must be idempotent; a poison row halts publication for all tenants until someone acts; the
  per-account ordering promise depends on a write-path rule (the outbox insert comes after the balance rows
  are locked) that the schema does not enforce.
- Follow-ups: a test that fails if the outbox insert moves before the balance locks (W3-01, W5-01); a lag
  metric and SLI; a minimal consumer in the test suite that rebuilds balances from events and compares them
  with `account_balances`; the cleanup job. The relay itself is milestone M2; M1 writes outbox rows only.

## How we'll know we were wrong

Proposed signals:

- Outbox lag grows without bound at a write rate the ledger itself sustains (one relay is the bottleneck).
- A consumer needs an ordering stronger than per account.
- The outbox table's churn (insert, update, delete per event) shows up as a meaningful share of write cost
  in the benchmark. That is the point at which C earns its operational cost.
