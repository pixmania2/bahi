# Architecture Decision Records

One file per decision: `NNNN-short-title.md`, using the ADR template from the handbook (`00-framework/templates/ADR-template.md`). Accepted ADRs are never edited; supersede them with a new one.

## Index

A **Proposed** ADR lists options, trade-offs and a reviewer recommendation. Its Decision and Consequences
sections are written by the owner, who then changes the status to Accepted.

| ADR | Title | Status |
|-----|-------|--------|
| [0001](0001-concurrency-strategy.md) | Concurrency strategy and isolation level for posting | Accepted 2026-12-18 |
| [0002](0002-balance-storage.md) | Balance storage | Accepted 2026-12-18 |
| [0003](0003-idempotency.md) | Idempotency semantics | Accepted 2026-12-18 |
| [0004](0004-event-publication.md) | Event publication | Accepted 2026-12-18 |
| [0005](0005-immutability-and-two-phase-state.md) | Immutability enforcement and two-phase state | Accepted 2026-12-18 |
| 0006 | Engine abstraction for TigerBeetle | Reserved (stretch; not drafted) |
| 0007 | Reconciliation matching model | Reserved (not drafted) |
| [0008](0008-money-and-asset-representation.md) | Money and asset representation | Accepted 2026-12-18 |
| [0009](0009-identifiers-and-ordering.md) | Identifiers and ordering | Accepted 2026-12-18 |
| [0010](0010-tenancy-and-row-level-security.md) | Tenancy and row-level security | Accepted 2026-12-18 |
| [0011](0011-period-close-and-effective-dating.md) | Period close and effective dating | Accepted 2026-12-18 |
