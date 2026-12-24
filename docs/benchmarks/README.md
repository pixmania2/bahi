# Benchmarks

`make bench` compares the two concurrency strategies of [ADR-0001](../adr/0001-concurrency-strategy.md), `lock` and `serializable`,
and runs `bahi verify` after every run. The method follows [design §14](../design.md). The results describe one machine. They
compare strategies on it and are not a capacity claim.

## Reproduce one cell

You need Go, Docker and `psql`, and [`money-stack-platform`](https://github.com/pixmania2/money-stack-platform) next to this repository.

```bash
make up && make migrate
make bench CELL=lock-w1-1 DURATION=20s WARMUP=5s RUNS=1 BENCH_NAME=trial
```

The first call builds k6 into `./bin`, which takes a few minutes. The result is in `docs/benchmarks/<today>-trial/`. Git ignores
directories whose name ends in `trial`.

## Run the matrix

Plug the laptop in, close other programs, and stop Grafana (`docker compose -f ../money-stack-platform/docker-compose.yml stop otel-lgtm`).
Then:

```bash
make bench              # closed loop, 42 runs, about 1 h 15 min
make bench MODE=open    # open loop at 70% of the rates found, 36 runs, about 1 h 5 min
```

Ctrl-C stops it, and the same command goes on where it stopped. After midnight, add `BENCH_DATE=` with the date of the directory.

| Setting | Default | Meaning |
|---------|---------|---------|
| `CELL` | all | `<strategy>-<workload>-<clients>`, such as `serializable-w2-64`; `lock-w1-64-nochecks` and `serializable-w1-64-nochecks` too |
| `MODE` | `closed` | `closed`: every client sends its next request when it has an answer; finds the highest rate. `open`: requests start at a fixed rate; measures latency |
| `RUNS` | `3` | Runs per cell |
| `WARMUP`, `DURATION` | `30s`, `1m` | Load that is thrown away, then the measured window |
| `RATE` | 70% of the closed median | Entries per second in open mode |
| `BENCH_NAME`, `BENCH_DATE` | `m1`, today | The directory: `docs/benchmarks/<date>-<name>` |

## What one run does

1. Copy a seeded template database: one tenant, 10,000 `INR` accounts without flags plus one hot account, each with an opening
   entry, and fresh table statistics. Then a checkpoint. The normal database of `make migrate` is not touched.
2. Start `bahi serve` with the strategy and 64 database connections.
3. Start k6. **W1** posts two-line entries between random accounts. **W2** credits the hot account in 90% of the entries, and is
   W1 in the other 10%. Every request has its own idempotency key, and none is sent again.
4. Stop the service and run `bahi verify`.

The `nochecks` cells drop the balance trigger and the limit `CHECK`s from the copy, to price them. Bahi never runs without them.

The harness runs run 1 of every cell, then run 2, then run 3, so a laptop that slows down widens the spread of every cell
and does not favour one of them.

## Files

| File | Content |
|------|---------|
| `environment.json` | Machine, versions, PostgreSQL settings, commit and settings of the harness. One directory never mixes two commits or settings |
| `runs/*.json` | One file per run: all numbers, lock wait histograms, the verify report and k6's own metrics. Never replaced, failed runs included |
| `summary.csv` | One line per run, made again from `runs/` after each run |

Columns of `summary.csv`. All numbers are of the measured window, and an empty field means "not measured":

| Column | Meaning |
|--------|---------|
| `target_rate`, `achieved_rate` | Entries per second: asked for (open mode), and posted |
| `entries` | Entries posted (`201`) |
| `p50_ms` to `max_ms` | Latency of every answer, `503` included |
| `error_rate`, `exhausted` | `503 retry-exhausted`: share of the answers, and count |
| `retries` | Transactions that ran again inside the service, by reason. Accurate to about one second at the edges of the window |
| `verify` | Exit code of `bahi verify`: 0 clean, 2 violations, 1 it could not check |
| `status`, `reason` | `failed` if `verify` is not 0, if any request got another answer than `201` or `503`, or if the clock was wrong |
| `dropped` | Open mode: requests that were due while all 256 k6 users were waiting. If it is not 0, the latency is too low. At most what k6 itself counted; the raw count, warm-up included, is `dropped_iterations` in the run file |
| `lock_wait_mean_ms` | Mean time to lock the balance rows. Empty for `serializable`, which waits in its `UPDATE` instead, so the two cannot be compared |
| `cpu_postgres`, `cpu_bahi`, `cpu_k6` | Average CPU cores in use |

## If the clock is wrong

Every latency and rate depends on the system clock. Before each run and during it, the harness compares the clock with the raw
hardware clock, which nothing adjusts. If they differ by more than 0.3%, it does not start the run, or marks it as failed.

Under WSL this happens. On 2026-12-25 the clock ran 3% fast while Ubuntu's time service set it to internet time and Windows,
whose own clock was half a second off, appeared to pull it back. To check, run `adjtimex --print`, if it is installed: `tick`
should be close to 10000. Pausing `systemd-timesyncd` in Ubuntu, or correcting the Windows clock, should remove the conflict.
**Neither has been tried yet.**

## Read the numbers with care

- k6, the service and PostgreSQL share one machine and compete for its CPU. Compare `cpu_*` with `logical_cpus`.
- Under `serializable`, W1 varied by a factor of about three between runs in earlier tests, even though accounts rarely collide
  ([spec W5-04, section 5](../specs/W5-04-serializable-strategy.md)). Look at the spread, not only at the median.
- At a few hundred entries per second, `p999_ms` rests on a few dozen requests or fewer.
- `clients` in an open row names the closed cell that its rate comes from. It does not limit the requests under way.
