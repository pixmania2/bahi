# W6-03 · Benchmark harness

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 6 | W5-04, W6-02 | AI drafts scripts; **owner owns the method** | Sonnet | 3 |

## Context
The headline result compares two concurrency strategies on a uniform and a hot-account workload, with an
invariant check after every run (design §14). Method rules that must not be weakened:
- **Open loop** (constant arrival rate) for latency at fixed load, so slow responses do not hide queueing.
  Closed loop only to find the saturation point.
- 30 s warm-up discarded; three runs per cell; report median and min–max.
- `bahi verify` after every run; a failing run is reported as failing, not dropped.
- Everything that affects the numbers is recorded with the results.
- Results describe **this machine** (laptop, WSL2, Docker). They are a comparison, not a capacity claim.

## Scope
- `bench/seed`: creates a tenant, a ledger, 10,000 `INR` accounts (no flags) and one hot account; funds
  them; writes account ids to a JSON file for the load scripts.
- `bench/k6/w1_uniform.js`: two-line entries between random account pairs, unique idempotency key each.
- `bench/k6/w2_hot.js`: 90% of entries credit the hot account from a random account; 10% as W1.
- Each script supports `MODE=open` (`constant-arrival-rate`, `RATE`, pre-allocated VUs) and `MODE=closed`
  (`constant-vus`, `VUS`), `DURATION`, `WARMUP`; thresholds only for error rate (latency is reported, not gated).
- `bench/run.sh`: for strategy in {lock, serializable} × workload in {W1, W2} × clients in {1, 16, 64} ×
  run in {1, 2, 3}: reset the database to the seeded state (restore a template database), start `bahi serve`
  with that strategy, run warm-up then measurement, save the k6 summary JSON, scrape the service metrics
  (retries by reason, lock wait histogram), run `bahi verify` and save its exit code, record CPU via `docker stats`.
- `bench/env.sh`: writes machine model, CPU, RAM, OS, WSL and Docker versions, Postgres version and
  non-default settings, Go version, git SHA, pool size to `environment.json`.
- Output layout: `docs/benchmarks/<date>-m1/{environment.json, runs/*.json, summary.csv}`.
- `make bench` runs the matrix; `make bench CELL=lock-w2-64` runs one cell.
- One extra pair of runs: W1 at 64 clients with the balance trigger and limit `CHECK`s dropped, to price them.

## Out of scope
The optimistic strategy, W3/W4 workloads, TigerBeetle, running the benchmark for publication (W6-04),
charts beyond a CSV.

## Acceptance tests
- `make bench CELL=lock-w1-1 DURATION=20s WARMUP=5s` produces a run file, a verify result and a `summary.csv` row.
- The summary row contains: strategy, workload, clients, run, mode, target rate, achieved rate, p50, p99,
  p99.9, max, error rate, retries by reason, verify result.
- A deliberately broken run (stop Postgres mid-run) is recorded as failed, not omitted.

## Files likely touched
`bench/**`, `Makefile`, `docs/benchmarks/README.md` (how to reproduce).

## Definition of done
- A reviewer can reproduce one cell from the README alone.
- No number from this issue is published anywhere; it only proves the harness works.
