# W5-01 · Concurrency suite and the deliberate race

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 5 | W4-03 | **Owner spec:** the scenarios. Claude writes the harness and tests | Sonnet | 3 |

## Context
The claim in design §1 is that no interleaving breaks an invariant. This suite hammers the service with
goroutines and then runs the verify checks (design §13). It also contains a control: a deliberately racy
strategy that reads a balance, checks the limit and writes without locking. If the suite cannot catch that,
the suite proves nothing.

## Scope
- `tests/concurrency` harness: N workers, a shared deadline, per-worker deterministic random source from a
  logged seed, collection of status codes; ends by running verify in-process and failing on any violation,
  any `500`, or any deadlock error (SQLSTATE 40P01) seen in service logs or metrics.
- Scenarios:
  1. **Hot limited account:** one wallet funded with 1,000; 64 workers each try to debit 1 until refused.
     Expect exactly 1,000 successes, the rest `409 limit-exceeded`, final available 0.
  2. **Uniform:** 1,000 accounts, 64 workers posting random two-line entries between random pairs.
  3. **Opposed pairs:** workers post A→B and B→A at the same time (the classic deadlock shape).
  4. **Mixed two-phase:** pending/commit/void on a small account pool with racing resolutions.
  5. **Same key storm:** 32 workers, 100 keys, every key sent by several workers, some with altered bodies.
  6. **Post versus close:** as in W4-02's stress test.
- A build-tagged store strategy `racy` (`//go:build racetest`) that skips `lockBalances` and does
  read-check-write. A test, run only with that tag and with the two limit `CHECK` constraints dropped in its
  own database, asserts that scenario 1 **fails** (more than 1,000 successes or a verify violation).
- Short durations on push (about 5 seconds per scenario); long (2 minutes each, 256 workers) nightly.

## Out of scope
Fault injection (W5-02); performance numbers (W6).

## Acceptance tests
- Scenarios 1 to 6 pass on push and nightly budgets, 10 consecutive local runs, with `-race`.
- The `racy` control fails scenario 1 in at least 9 of 10 runs; the pull request includes one failing output.
- With the `CHECK` constraints left in place, the `racy` strategy produces constraint errors instead of
  overdrafts: record this observation in the pull request (it is the argument for keeping the constraints).

## Files likely touched
`tests/concurrency/*.go`, `internal/store/strategy_racy.go` (build-tagged), `.github/workflows/nightly.yml`.

## Definition of done
- The racy strategy cannot be compiled into the normal binary (verify with `go build` and `go vet` without the tag).
- The seed of any failing run is printed and can be replayed.
