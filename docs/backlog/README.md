# Backlog: milestone M1 "ledger core" (weeks 1 to 6)

One file per issue, written to be pasted into GitHub as is. Each is self-contained: a session that sees
only this repository has what it needs in the issue plus `CLAUDE.md`, `docs/design.md` and `docs/adr/`.

M1 covers posting, two-phase entries, reversal, period close, idempotency, tenant isolation, the outbox
table, `bahi verify`, property/concurrency/fault tests and a two-strategy benchmark. Reconciliation, the
relay to Redpanda and the optimistic strategy are milestone M2 (outline produced by W6-05).

## Issues

| Id | Title | Week | Depends on | Author | Model | Owner h |
|----|-------|------|------------|--------|-------|--------:|
| [W1-01](W1-01-repo-skeleton-and-ci.md) | Repo skeleton and CI | 1 | none | AI | Haiku | 1 |
| [W1-02](W1-02-money-package.md) | Money package | 1 | W1-01 | AI | Sonnet | 2 |
| [W1-03](W1-03-test-harness.md) | Database test harness | 1 | W1-01 | AI | Sonnet | 1.5 |
| [W1-04](W1-04-tenancy-and-accounts-schema.md) | Schema: tenancy, accounts, balances, RLS | 1 | W1-03 | AI | Sonnet | 3 |
| [W1-05](W1-05-tenant-transactions-and-attack-suite.md) | Tenant transactions and attack suite | 1 | W1-04 | AI | Sonnet | 3 |
| [W2-01](W2-01-api-keys-and-tenant-provisioning.md) | API keys and tenant provisioning | 2 | W1-05 | AI | Sonnet | 1.5 |
| [W2-02](W2-02-http-skeleton-and-problem-json.md) | HTTP skeleton and problem+json | 2 | W1-01 | AI | Sonnet | 1.5 |
| [W2-03](W2-03-ledgers-assets-accounts-and-chart-template.md) | Ledgers, assets, accounts, chart template | 2 | W1-05, W2-01, W2-02 | AI | Sonnet | 2 |
| [W2-04](W2-04-journal-schema.md) | Schema: journal, close log, keys, outbox | 2 | W1-04 | AI | Sonnet | 3 |
| [W2-05](W2-05-ledger-domain-package.md) | Ledger domain package | 2 | W1-02 | **Owner** | Sonnet (scaffolding) | 6 |
| [W3-01](W3-01-posting-path.md) | Posting path | 3 | W2-03, W2-04, W2-05 | **Owner** + AI | Sonnet | 7 |
| [W3-02](W3-02-balance-and-statement.md) | Balance and statement endpoints | 3 | W3-01 | AI | Sonnet | 2 |
| [W3-03](W3-03-pending-commit-void.md) | Pending, commit, void | 3 | W3-01 | **Owner** + AI | Sonnet | 5 |
| [W4-01](W4-01-reversal.md) | Reversal | 4 | W3-01 | AI | Sonnet | 2 |
| [W4-02](W4-02-period-close.md) | Period close | 4 | W3-01 | AI | Sonnet | 3 |
| [W4-03](W4-03-verify-command.md) | `bahi verify` | 4 | W3-03, W4-01, W4-02 | Owner + AI | Sonnet | 3 |
| [W4-04](W4-04-stateful-property-tests.md) | Stateful property tests | 4 | W4-03 | **Owner** + AI | Sonnet (plumbing) | 6 |
| [W5-01](W5-01-concurrency-suite.md) | Concurrency suite and deliberate race | 5 | W4-03 | Owner + AI | Sonnet | 4 |
| [W5-02](W5-02-fault-tests.md) | Fault tests | 5 | W3-01, W4-03 | AI | Sonnet | 3 |
| [W5-03](W5-03-privilege-and-log-hygiene-tests.md) | Privilege, attack and log tests | 5 | W3-03 | AI | Haiku | 1.5 |
| [W5-04](W5-04-serializable-strategy.md) | SERIALIZABLE strategy | 5 | W5-01 | Owner + AI | Sonnet | 4 |
| [W6-01](W6-01-demo-scenario.md) | `make demo` in CI | 6 | W4-02, W4-03 | AI | Haiku | 2 |
| [W6-02](W6-02-observability-minimum.md) | Observability minimum | 6 | W5-04 | AI | Sonnet | 2 |
| [W6-03](W6-03-benchmark-harness.md) | Benchmark harness | 6 | W5-04, W6-02 | AI, owner owns method | Sonnet | 3 |
| [W6-04](W6-04-benchmark-run-and-report.md) | Benchmark run and report | 6 | W6-03 | **Owner** | Haiku (tables) | 6 |
| [W6-05](W6-05-readme-retro-and-m2-handoff.md) | README, retro, tag, M2 handoff | 6 | W6-01, W6-04 | Owner + AI | Haiku | 3 |

"Owner h" is the owner's time: writing where the row says Owner, reviewing and explain-back elsewhere.
It excludes the time a background session spends drafting.

| Week | Owner hours |
|------|------------:|
| 1 | 10.5 |
| 2 | 14 |
| 3 | 14 |
| 4 | 14 |
| 5 | 12.5 |
| 6 | 16 |
| **Total** | **81** |

## Honest reading of the plan

- 81 hours is the top of a six-week part-time budget with **no slack**, and the estimates assume Go is
  no longer slowing the owner down by week 3. Expect seven to eight weeks.
- The owner-written issues (W2-05, W3-01, W3-03, W4-04, W6-04) are 30 of the 81 hours and sit on the
  critical path. Nothing downstream can be queued to a background session until W3-01 is merged.
- Weeks 1 and 2 are where background sessions help most; weeks 3 and 4 are mostly the owner's own work.

**Cut order if a week slips** (first cut first): W6-02 dashboard (keep the metrics) → statement endpoint in
W3-02 (keep balance) → W5-02 for `commit` and `reverse` (keep `post`) → chart template extras in W2-03 →
W6-01 reduced to a smoke script. **Never cut:** W1-05, W4-03, W4-04, W5-01, or the verify gate in W6-03.
A ledger without those is a CRUD service with a benchmark.

## If a decision changes

The issues implement the *recommendations* of ADRs that are still Proposed, and the proposals for open
questions in `docs/design.md` §17. If the owner decides differently, these issues need editing first:

| Decision | Issues affected |
|----------|-----------------|
| ADR-0001 concurrency | W3-01, W3-03, W5-01, W5-04, W6-03 |
| ADR-0002 balance storage | W1-04, W3-01, W3-02, W4-03 |
| ADR-0003 idempotency | W3-01, W4-03, W4-04, W5-02 |
| ADR-0004 event publication | W2-04, W3-01 (outbox row only in M1) |
| ADR-0005 two-phase model | W2-04, W2-05, W3-03, W4-01, W4-03 |
| ADR-0008 money and assets | W1-02, W1-04, W2-02 |
| ADR-0009 identifiers | W3-01 |
| ADR-0010 tenancy | W1-04, W1-05, W5-03 |
| ADR-0011 period close | W3-01, W4-02, W4-03 |
| Q2 invariant wording | W4-03, W4-04 |
| Q4 reversals and limits | W4-01 |
| Q5 authentication | W2-01 (decided 2026-12-18 as proposed) |
| Q6 account addressing by code | W3-01 |
| Q8 problem type URIs, Q10 key format | W2-02 |
| Q12 `SYSTEM_ONLY` | W1-04, W2-03 |
| Q14 caps, Q15 wire amounts | W1-02, W2-02, W2-03, W2-05 |

## Creating the GitHub issues

```bash
# from the repository root, once per file; labels must exist first
gh issue create --title "W1-01 · Repo skeleton and CI" \
  --body-file docs/backlog/W1-01-repo-skeleton-and-ci.md \
  --label P1 --label mvp --milestone "M1 Ledger core"
```

Relative links to `docs/design.md` and the ADRs resolve on GitHub once this repository is pushed.
