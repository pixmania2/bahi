# W6-01 · `make demo`: end-to-end scenario in CI

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 6 | W4-02, W4-03 | AI draft, owner review | Haiku | 2 |

## Context
The repository must run from a clean clone with one command, and CI must exercise the same path on every
push. All data is synthetic: an invented business "Acme Traders Pvt Ltd" with invented parties. No real
names, tax ids or amounts from anywhere.

## Scope
- `make demo` (assumes `make up` and `make migrate`): a Go program `cmd/bahi-demo` or a shell script using
  `curl` that, through the public HTTP API only:
  1. creates a tenant and an API key (admin command);
  2. creates a ledger from `in-smb-trading`, plus two debtors, two creditors and a customer wallet with
     `DEBITS_MUST_NOT_EXCEED_CREDITS`;
  3. posts opening balances, then about 40 entries across January to March following the posting rules in
     `docs/reference/from-accounting-product.md` §3 (purchase, sale with cost side, receipt, payment, a
     return), from a fixed seed;
  4. reserves, commits and voids on the wallet; attempts an overdraft and prints the `409`;
  5. retries one request with the same key and prints the replay header;
  6. reverses one entry; closes January; shows a posting into January being refused;
  7. prints balances, one statement, and runs `bahi verify`.
- Output is readable in a terminal recording: one line per step with the HTTP status.
- CI job `demo`: compose Postgres service, migrate, run demo, fail on non-zero exit.

## Out of scope
Reconciliation and events consumers (M2); a UI; the GIF itself (owner records it).

## Acceptance tests
- `make up && make migrate && make demo` succeeds on a clean clone and ends with verify exit 0.
- Running `make demo` twice works (fresh tenant each run).
- The demo uses no database access other than the admin command and `verify`.

## Files likely touched
`cmd/bahi-demo/main.go` or `scripts/demo.sh`, `Makefile`, `.github/workflows/ci.yml`, `README.md`.

## Definition of done
- CI `demo` job green and under two minutes.
- README "Quick start" shows the three commands and a trimmed sample of the output.
