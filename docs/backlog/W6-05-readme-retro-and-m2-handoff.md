# W6-05 · README, retro, M1 tag and M2 handoff

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 6 | W6-01, W6-04 | Owner writes the retro and "what I'd do next"; AI formats the README | Haiku | 3 |

## Context
M1 is "ledger core": posting, two-phase, reversal, period close, idempotency, tenant isolation, an outbox
table that is written but not yet relayed, verify, property/concurrency/fault tests and a two-strategy
benchmark. It deliberately excludes reconciliation, the relay to Redpanda and the optimistic strategy, which
form milestone M2. The README must say exactly that, so nobody reads M1 as the whole product.

## Scope
- `README.md`: one-paragraph description; status table (done in M1 / planned in M2 / stretch); quick start
  (`make up`, `make migrate`, `make demo`); the headline benchmark sentence with a link to the report;
  architecture diagram (from design §5); links to `docs/design.md` and the ADR index; "Limitations"
  (from design §16, shortened); "All data is synthetic" notice; licence.
- `docs/retro.md`: what went well, what to redo, what was learned (owner).
- `docs/design.md`: status line updated; any section that drifted from the code corrected.
- Git tag `v0.1.0` after CI is green.
- `docs/backlog/M2-outline.md`: one paragraph per planned M2 issue: statement import with decimal parsing
  and bank profiles; rule-cascade matcher; breaks queue and resolve; reconciliation tables migration; relay
  with single-active lock; projection-consumer test; outbox lag SLI; optimistic strategy; ADR-0007 draft;
  CloudEvents schema validation against the platform contracts.

## Out of scope
Blog post and social posts (tracked outside this repository); demo recording.

## Acceptance tests
- A fresh clone following only the README reaches a passing `make demo`.
- Every claim in the README links to a test, the report, or a design section.
- `docs/backlog/M2-outline.md` exists and each item names its design section.

## Files likely touched
`README.md`, `docs/retro.md`, `docs/design.md`, `docs/backlog/M2-outline.md`.

## Definition of done
- Tag pushed (by the owner); CI green on the tag.
- No AI-written text in the report's conclusions. `docs/retro.md` was to be the same; on 2026-12-24 the owner asked Claude to draft it.
