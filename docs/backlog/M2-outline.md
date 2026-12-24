# Backlog outline: milestone M2 "reconciliation and events"

An outline, not issues: one paragraph per planned issue, with its design section. Each becomes a full issue file, like those of M1,
before work starts. M2 adds what M1 leaves out on purpose: bank reconciliation, publishing the outbox, and the third
concurrency strategy ([design §2](../design.md#2-goals-and-non-goals), Milestones).

Issue ids are provisional. "Owner" says what only the owner can write or decide.

| Id | Issue | Depends on | Owner | Design |
|----|-------|------------|-------|--------|
| M2-01 | ADR-0007, matching model: draft | none | Decision | §6.4, §15 |
| M2-02 | Reconciliation tables | M2-01 | Review | §6.4, §11 |
| M2-03 | Statement import | M2-02 | Bank profiles to support | §6.4, §7, §11 (T5, T6) |
| M2-04 | Matcher | M2-01, M2-03 | Spec of the rules | §6.4, §9 (invariant 9) |
| M2-05 | Breaks queue and resolve | M2-04 | Spec of the write-off | §6.4, §7, §12 |
| M2-06 | Pinned contract copy, event schema validation | none | Take the contract out of draft, approve a test dependency | §7.4, §17 (Q3) |
| M2-07 | Relay | M2-06 | Approve a Kafka client | §8.4, §8.3, §11 |
| M2-08 | Projection-consumer test | M2-07 | none | §7.4, §8.4 |
| M2-09 | Outbox lag SLI | M2-07 | Alert threshold | §12, §10 |
| M2-10 | Optimistic strategy | M1 benchmark | Spec, benchmark conclusions | §5, §14 |
| M2-11 | Purge of idempotency keys | none | Review | §7.1, §11 |
| M2-12 | Timeout for a database connection | none | Length of the timeout | §10 |
| M2-13 | Enforce `SYSTEM_ONLY` | none | Spec of the rule | §11, §17 (Q12) |

Reconciliation (01 to 05), events (06 to 09), the strategy (10) and the gaps left by M1 (11 to 13) do not depend on each
other, so they can run in parallel. Recommended first: M2-12, because it is small and the ledger can hang without it, and M2-06,
because the endpoints of M2-03 to M2-05 change the contract.

## Reconciliation

**M2-01 · ADR-0007 draft** ([design §6.4](../design.md#64-reconciliation-v1-m2), [§15](../design.md#15-alternatives-considered)).
The number is reserved. The design speaks of a "rule cascade" but never lists the rules or their order. The draft sets
out the options: which rules, how far a value date may differ from the effective date, and what happens when a statement line fits
two ledger lines. The owner writes the decision.

**M2-02 · Reconciliation tables** ([design §6.4](../design.md#64-reconciliation-v1-m2), [§11](../design.md#11-security-and-threat-model)).
One migration for `bank_profiles`, `bank_statements`, `statement_lines`, `matches` and `breaks`, with forced row-level security and
foreign keys that include the tenant. The unique constraints enforce "one statement line, one match" (invariant 9). These tables
are workflow state, so the application role may update them. The migration also adds the scope `recon:write` to the check on
`api_keys`, and the privilege and attack tests learn the new tables.

**M2-03 · Statement import** ([design §6.4](../design.md#64-reconciliation-v1-m2), [§7](../design.md#7-apis-and-contracts), threats T5 and T6 in [§11](../design.md#11-security-and-threat-model)).
`POST /recon/statements` reads a CSV file through a bank profile that names its columns and date format. This is the only place where
decimal text becomes minor units, by the rules of [the reference, section 1](../reference/from-accounting-product.md), and never
through a float. The same file twice returns the first import. Tests: golden files per profile, all synthetic, and a fuzz test of the parser.
The endpoints are added to the platform contract first.

**M2-04 · Matcher** ([design §6.4](../design.md#64-reconciliation-v1-m2), invariant 9 in [§9](../design.md#9-correctness)).
`POST /recon/statements/{id}/match` runs the rules of ADR-0007 in order. It matches one statement line to one posted ledger line on the
bank account, with exactly the same amount, and records which rule matched. What is left on either side becomes a break. A property
test over random statements checks invariant 9.

**M2-05 · Breaks queue and resolve** ([design §6.4](../design.md#64-reconciliation-v1-m2), [§7](../design.md#7-apis-and-contracts), open break age in [§12](../design.md#12-observability)).
`GET /recon/breaks` lists the open breaks with their age, and `POST /recon/breaks/{id}/resolve` closes one, by a manual match or by a
write-off to the suspense account. A write-off is an ordinary entry through the ledger package, so periods, limits and idempotency
apply to it. `make demo` gains a statement and its breaks.

## Events

**M2-06 · Pinned contract copy and event schema validation** ([design §7.4](../design.md#74-events-adr-0004), Q3 in [§17](../design.md#17-open-questions-for-the-owner)).
A read-only copy of the platform contract in `bahi/api/`, at a tagged version, and a CI check that the copy matches the tag. Drafts are
not copied, so the contract must leave draft first. With the schemas at hand, a second CI check validates every event that Bahi
writes against the CloudEvents schemas. M1 compares events with the contract's fields in Go tests, but does not run the schemas.
This comes before the relay, so that a wrong event is found before anyone can receive it.

**M2-07 · Relay** ([design §8.4](../design.md#84-outbox-relay-and-ordering), [§8.3](../design.md#83-failure-in-the-middle), [ADR-0004](../adr/0004-event-publication.md)).
`bahi relay` publishes unpublished outbox rows to Redpanda in `seq` order, as `bahi_relay`. A session advisory lock keeps a
second instance idle. A row is marked only after the broker has acknowledged it. A row that cannot be published stops the relay; it
is never skipped. Published rows are deleted after 7 days, and `bahi verify` check 12 has to allow for that. Fault tests cover the
two relay rows of §8.3.

**M2-08 · Projection-consumer test** ([design §7.4](../design.md#74-events-adr-0004), [§8.4](../design.md#84-outbox-relay-and-ordering)).
A small consumer in the test suite rebuilds every balance from events alone and compares the result with `account_balances`. It drops
duplicates by event `id` and uses each account's `version` to find a gap or a wrong order. This is the proof of the ordering promise.

**M2-09 · Outbox lag SLI** ([design §12](../design.md#12-observability), broker down in [§10](../design.md#10-failure-modes)).
Two metrics, the number of unpublished rows and the age of the oldest, with a dashboard panel. They are measured from the database,
so that they keep rising when the relay itself is dead.

## Concurrency

**M2-10 · Optimistic strategy** ([design §5](../design.md#5-architecture), [§14](../design.md#14-performance-plan), option B of [ADR-0001](../adr/0001-concurrency-strategy.md)).
A third value of `BAHI_CONCURRENCY_STRATEGY`: read the balance rows without a lock and update each only if its `version` has not
changed, otherwise run again. All suites run under it in CI, as they do for the other two, and the benchmark matrix grows from 36 to 54
runs. The outbox insert must still follow the balance updates, or the event order of §8.4 breaks.

## Gaps left by M1

Found while closing M1. The original M2 list had none of them.

**M2-11 · Purge of idempotency keys** ([design §7.1](../design.md#71-idempotency-adr-0003-option-b), [§11](../design.md#11-security-and-threat-model)).
*Built: `bahi purge`.* Keys are promised for 7 days, but in M1 nothing deletes them, so the table only grows. A `bahi` sub-command, run on a schedule, deletes older
keys in small batches as `bahi_maint`, the role that exists for this. A test shows that a key younger than 7 days is never deleted, and
that `bahi verify` stays clean after a purge.

**M2-12 · Timeout for a database connection** ([design §10](../design.md#10-failure-modes)).
When the pool is empty, a request waits until its client leaves. It should give up after a fixed time and answer `503` with
`Retry-After`, as a lock timeout does today. Nothing was stored, so the client can retry with the same key.

**M2-13 · Enforce `SYSTEM_ONLY`** ([design §11](../design.md#11-security-and-threat-model), Q12 in [§17](../design.md#17-open-questions-for-the-owner)).
Refuse a line on a `SYSTEM_ONLY` account unless the key has the scope `ledger:system`. The spec has to say whether commit, void and
reversal need the scope too. Munshi needs this for its tax and stock accounts. It is the last of the three, because no client uses the flag yet.
