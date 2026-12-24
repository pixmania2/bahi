# Bahi M1 benchmark: lock-first against SERIALIZABLE

> **Draft.** The Analysis and the Conclusion are written by the owner. Remove this line when both are done.

The parts between `generated` and `end` comments come from the raw data. `make bench-report` writes them again; edits
there are lost. Text outside them is kept.

## Question

How do two ways of keeping balances correct under concurrent postings compare on one machine: locking the balance rows
in account order, and `SERIALIZABLE` transactions with retry ([ADR-0001](../../adr/0001-concurrency-strategy.md))? What
happens to each when most postings touch one hot account?

## Environment

The load generator, the service and PostgreSQL ran on the same machine.

<!-- generated: environment -->
<!-- end: environment -->

## Workloads

| ID | Entries |
|----|---------|
| W1 | Two lines between two random accounts out of 10,000 |
| W2 | 90% credit one hot account from a random account; 10% as W1 |

Method ([design §14](../../design.md)):

- **Closed loop:** a fixed number of clients, each sending the next request when the last one is answered. This finds the
  saturation rate and nothing else; its latencies hide queueing.
- **Open loop:** requests arrive at a constant rate, about 70% of the saturation rate of the same cell, whether or not
  earlier ones are answered. Latency is taken from these runs.
- **Errors** are `503 retry-exhausted` answers. Latency covers every answer, these included. Any other unexpected answer
  fails the run.
- Three runs for each cell. The warm-up before each run is discarded.
- `bahi verify` checks the whole ledger after every run. A run that fails it is listed as failed and is not in a median.

## Results

<!-- generated: results -->
<!-- end: results -->

## Analysis

_The owner writes this section. It must cover at least:_

- _Why W2 behaves as it does, compared with the reasoning in design §14, and whether that reasoning held._
- _What the retry rate under `serializable` cost._
- _The price of the balance trigger and the `CHECK` constraints._
- _The overhead of row-level security, if it was measured._

## Threats to validity

- **Disk under WSL2 and Docker.** PostgreSQL writes to a virtual disk. The cost of an `fsync`, which every commit waits
  for, is whatever that disk gives. It is not the cost on a server.
- **Shared CPU.** The load generator, the service and the database compete for the same cores. At 64 clients the load
  generator can take time that the database would otherwise use.
- **One machine.** The results compare two strategies on this machine. They are not capacity claims.
- **Synthetic load.** The 90% skew of W2 is a choice, not an observation.
- **Different loads for latency.** Each open-loop cell runs at a share of its own saturation rate, so a faster strategy
  is measured under a higher load.
- **Page-level conflicts.** New entry ids are close together, and PostgreSQL tracks what a `SERIALIZABLE` transaction read
  by index page. Postings that share no account can still conflict
  ([W5-04 spec, section 5](../../specs/W5-04-serializable-strategy.md)).

## Conclusion

_The owner writes this section._

## Raw data

[`summary.csv`](summary.csv) has one line per run, [`environment.json`](environment.json) the settings, and [`runs/`](runs/)
the output of each run. `make bench-report` generates the tables and charts from the first two.

### All runs

<!-- generated: runs -->
<!-- end: runs -->
