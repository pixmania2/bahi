# W6-04 · Benchmark run and report

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 6 | W6-03 | Claude runs it on the owner's documented laptop (Remote Control) and builds tables and charts. **Owner writes the analysis and conclusions** | Haiku | 4 |

## Context
`CLAUDE.md` forbids AI-written benchmark conclusions, and the design doc's §14 targets are untested
hypotheses. This issue produces the first measured baseline and replaces those hypotheses. The report uses
the project's benchmark-report structure: question, environment, workloads, results, analysis, threats to
validity, conclusion, raw data.

## Scope
- Run the full M1 matrix (2 strategies × W1, W2 × 1, 16, 64 clients × 3 runs = 36 runs) on a quiet machine:
  closed loop first to find each cell's saturation rate, then open loop at about 70% of it for latency.
- `docs/benchmarks/<date>-m1/report.md` with every section filled; the results table generated from
  `summary.csv` by a script (no hand-typed numbers).
- Two charts: throughput against clients per strategy and workload; latency percentiles for W2.
- Analysis written by the owner, at least: why W2 behaves as it does (compare with the reasoning in design
  §14 and say whether it held); what the retry rate under `serializable` cost; the price of the balance
  trigger and `CHECK` constraints; RLS overhead if measured.
- Update design §14: replace "provisional targets" with the measured baseline and link the report.
- Fill the Evidence cells of ADR-0001, ADR-0002 and ADR-0005 **only if they are still Proposed**; if already
  Accepted, record the numbers in the report and open a follow-up ADR if they contradict a decision.

## Out of scope
Comparisons with other databases or published third-party numbers; tuning Postgres to chase a number.

## Acceptance tests
- Every run in the table has a clean `verify`, or is marked failed with the reason.
- `make bench-report` regenerates the table and charts from the committed raw data byte for byte.
- A second person (or a methodology review session) can find in the report: load model, warm-up, run count
  and spread, machine and configuration, where the load generator ran.

## Files likely touched
`docs/benchmarks/<date>-m1/**`, `bench/report/*`, `docs/design.md` §14, possibly `docs/adr/*`.

## Definition of done
- Report committed with raw data and scripts.
- "Threats to validity" names WSL2/Docker disk behaviour and shared CPU explicitly.
- One sentence in the README states the headline number with its conditions (machine, workload, strategy).
