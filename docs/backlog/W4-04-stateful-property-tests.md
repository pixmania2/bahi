# W4-04 · Stateful property tests with a reference model

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 4 | W4-03 | **Owner spec:** the model's rules and the invariant assertions. Claude writes `model.go` **in a session that has not read the store code**, plus the `rapid` plumbing | Sonnet | 3 |

## Context
Property tests generate random sequences of operations against the real service and check that the
invariants hold after every step (design §13). The oracle is a tiny in-memory model: a map from account to
four totals, the set of open pending entries, the set of reversed entries, the watermark, and the map of
used idempotency keys. If the model and the database disagree, one of them is wrong.

## Scope
- `tests/property`: a `rapid` state machine whose actions are: create account (random type and flags),
  post, create pending, commit, void, reverse, close period, **retry a previous request with the same key**,
  **reuse a key with a different body**. Generators favour a small pool of accounts (5 to 8) so collisions
  and limit violations are common, amounts from {1, small, near-limit}, dates around the watermark.
- After each action: the HTTP status and problem type equal what the model predicts; balances of touched
  accounts equal the model.
- At the end of each sequence: run the verify checks in-process and assert zero violations.
- One fresh tenant per sequence (parallel-safe). Budget flags: `-rapid.checks` small on push, large nightly.
- `.github/workflows/nightly.yml` running the large budget.

## Out of scope
Concurrency (W5-01); faults (W5-02).

## Acceptance tests
- The suite passes at the push budget in under 90 seconds and at the nightly budget.
- **Mutation check, done once by hand and recorded in the pull request:** break one rule in the store (for
  example skip the limit check, or let commit run twice) and show the property test finds it and prints a
  minimal failing sequence. Restore the code.
- A failing seed can be replayed (`-rapid.seed`), documented in the README.

## Files likely touched
`tests/property/model.go`, `tests/property/machine_test.go`, `.github/workflows/nightly.yml`.

## Definition of done
- Push CI total still under five minutes.
- `model.go` was written from the owner's spec in a separate session that had not read the store code (the
  pull request says so); the pull request includes the mutation check output.
