# Retro: milestone M1 "ledger core"

*Drafted by Claude at the owner's request on 2026-12-24, from the pull requests, specs and test results of this repository.*

M1 was planned as 26 issues over six weeks. The first code was merged on 18 December 2026 (PR 34). By 24 December every issue was closed
except the benchmark run (W6-04) and this one (W6-05). No benchmark number exists yet, so this retro does not compare the two strategies.

## What went well

- **Deciding before building.** Nine ADRs were accepted, and the riskiest issues had an approved spec, before their code was written. Many
  open questions came up in a spec, where a change costs one line.
- **A prototype caught a flaw in the plan.** The issue for the serializable strategy said that only isolation level, locks and retries
  would change. Built that way, it let an entry into a period that had just been closed. The
  [spec](specs/W5-04-serializable-strategy.md) records the gap and the fix, a close counter on the ledger row.
- **An independent model found a real bug.** The [reference model](../tests/property/model.go) was written from the specs before its
  author read the code. The property tests then showed that a key stayed used after a `404`, against the spec (PR 54). After the fix,
  model and service agreed on about 88,000 random requests, apart from one case that was then decided and written into the spec.
- **Tests that prove they can fail.** The concurrency suite also runs against two stores that are broken on purpose, and must catch both. A green
  run therefore means something.
- **Several layers for each rule.** An unbalanced entry is refused by the Go code, by a database trigger, and would be reported by
  `bahi verify`. The fault, privilege and attack tests found no bug.

## What to redo

- **Compare the code with the contract, not only with the issue.** The contract says that every `POST` replays by `Idempotency-Key`. Creating
  assets, ledgers and accounts only required the header and ignored it. This was known from W3-01 on and fixed only at the end (PR 66).
  The events are checked against the contract's schemas since PR 67. That check should have come with the first event.
- **Keep the design document true in every PR.** By the end it still called the ADRs proposed, listed metrics that did not exist, and
  promised a connection timeout that nobody had built. It took a PR of its own to correct (PR 64). A PR that changes behaviour should
  change the design in the same diff.
- **List what is left out while leaving it out.** The key purge, the connection timeout, the `SYSTEM_ONLY` rule and the pinned contract
  were all missing from the M2 plan until the close-out.
- **Smaller pull requests.** Fifteen PRs added more than 1,000 lines each, tests included; the posting path added about 3,000. That is
  a lot to review by reading, which is how this project is reviewed.
- **Find the cause of a flaky test before fixing it.** The hot-account test failed now and then in CI. The first fix gave the suite its own CI step, because
  sharing the CPU made it worse (PR 64). It failed again. The cause was the test client, which ignored `Retry-After` and
  sent refused requests again at once (PR 77).
- **Parallel work needs a plan for shared files.** On the last day up to nine PRs were open together. Merging them dropped a Makefile target and
  brought back two deleted paragraphs, and CI noticed neither. Both were found by reading. Documents that every PR touches should have one owner at a time.
- **Benchmark earlier.** The comparison of the two strategies is the headline of M1, and it is the last thing to be measured. A rough run after W5-04
  would have shown early whether the question is the right one.

## What was learned

- **Waiting for a lock does not refresh what a transaction sees.** Under `SERIALIZABLE` the view is fixed at the first statement, so a posting that waited
  for a close still read the old closing date.
- **A lock order has to hold for updates too.** One `UPDATE` of several rows takes them in no fixed order, so without earlier locks two postings can
  deadlock.
- **Row-level security also applies to migrations.** Adding a foreign key to a table with forced row-level security checks the existing rows through the policy.
  With no tenant set it sees none, and accepts bad data (migration `00006`).
- **A retry limit is a decision about load.** Five attempts were too few for 64 clients on one account, ten were enough, and 256 clients
  needed more. A client that ignores `Retry-After` makes it worse.
- **New tables have no statistics.** Right after 10,009 entries were loaded, `bahi verify` for that tenant took 1 min 42 s, because PostgreSQL
  expected one row. After a change to the queries it took 0.5 s (single timings, PR 74).

## What comes next

1. Run the benchmark, publish the report, and let the numbers decide whether the ADR on concurrency still holds.
2. Decide the matching rules for bank reconciliation (ADR-0007). The design names a "rule cascade" but never defines it.
3. Build the relay, so that the events already waiting in the outbox reach a consumer.

The rest is in the [M2 outline](backlog/M2-outline.md).
