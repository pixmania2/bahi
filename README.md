# bahi


Double-entry ledger service with bank reconciliation, in Go on PostgreSQL 16. Design: [`docs/design.md`](docs/design.md).

## Quick start

You need Go, Docker and `psql`. Clone this repository and [`money-stack-platform`](https://github.com/pixmania2/money-stack-platform)
next to each other, then run in `bahi`:

```bash
make up        # PostgreSQL 16 in Docker, on port 5433
make migrate   # database roles and tables
make demo      # an invented business, from an empty tenant to a verified ledger
```

`make demo` starts its own server on a free port and does everything through the public HTTP API, except creating the tenant and
key and running `bahi verify`. Each run uses a new tenant. It stops with exit code 1 at the first answer that is not the
expected one. Part of its output:

```text
Trading, January to March 2026 (42 entries)
  201  POST /v1/entries                  2026-01-05  SAL-001      Sale to Customer A              35,778.00
  201  POST /v1/entries                  2026-01-05  SAL-001-COST Cost of SAL-001                 21,224.40
  ...

Customer wallet: reserve, commit, void
  201  POST /v1/entries                  2026-03-29  WAL-002      Reserve for a bill               2,000.00
  200  GET  /v1/accounts/{id}/balance    wallet balance 5,000.00, available 3,000.00
  409  POST /v1/entries                  2026-03-29  WAL-003      Spend from the wallet            3,500.00  [limit-exceeded]
  ...

The same request again, with the same Idempotency-Key
  201  POST /v1/entries                  2026-01-05  SAL-001      Sale to Customer A              35,778.00  [Idempotent-Replayed: true]

Close January
  201  POST /v1/ledgers/{id}/close       closed through 2026-01-31
  409  POST /v1/entries                  2026-01-31  JRN-001      Cash deposited, entered late     1,000.00  [period-closed]
  ...

bahi verify (this tenant)
  ok     1  Balanced entries
  ...
  clean: 11 checks on 48 entries
```

## Build

1. Install Go (any recent version; the pinned toolchain in `go.mod` downloads itself) and Docker.
2. `make test` runs all tests with the race detector, including database tests that start a PostgreSQL 16 container (Docker must be running); `go test -short ./...` skips the database tests; `make lint` installs the pinned golangci-lint into `./bin` and runs it.
3. `go run ./cmd/bahi --help` lists the sub-commands (`serve`, `relay`, `verify`, `purge`, `admin`).
4. `make up` starts Postgres from `../money-stack-platform` (override with `PLATFORM_DIR=...`).
5. `make migrate` creates the database roles (`deploy/bootstrap.sql`, needs `psql`) and runs the goose migrations as `bahi_owner`; it is safe to run again.
6. `make generate` regenerates the typed queries in `internal/store/db` from `internal/store/queries/*.sql` with the pinned sqlc; CI fails if the committed code is stale (`make sqlc-check`).
7. Copy `.env.example` to `.env` for local settings; `make help` lists every target.
8. Provision a tenant and an API key (needs `BAHI_ADMIN_DATABASE_URL` and `BAHI_KEY_PEPPER`, e.g. `set -a; . ./.env; set +a`):
   `go run ./cmd/bahi admin create-tenant --name demo` prints the tenant id, then
   `go run ./cmd/bahi admin create-key --tenant <id> --scopes ledger:read,ledger:write --label demo` prints the key once.
   Requests send it as `Authorization: Bearer <key>`. `go run ./cmd/bahi admin revoke-key --key-id <key_id>` revokes it.
9. `go run ./cmd/bahi serve` starts the HTTP API on `BAHI_HTTP_ADDR` (default `:8081`), connecting as `bahi_app`
   with `BAHI_APP_DATABASE_URL`; it also needs `BAHI_KEY_PEPPER`. `curl localhost:8081/healthz` (process up) and
   `curl localhost:8081/readyz` (database reachable). Ctrl-C or SIGTERM shuts it down gracefully. Logs are JSON on stderr.
10. Create a ledger with the Indian trading chart (19 accounts), using a key with `ledger:write`:
   `curl -X POST localhost:8081/v1/ledgers -H "Authorization: Bearer $KEY" -H "Idempotency-Key: $(uuidgen)" -d '{"name":"Books","template":"in-smb-trading"}'`.
   `POST /v1/assets` and `POST /v1/accounts` register assets and add accounts; `GET /v1/ledgers/{id}` and `GET /v1/accounts/{id}` read them back.
11. Read an account: `GET /v1/accounts/{id}/balance` (add `?as_of=YYYY-MM-DD` for the posted balance on a business date) and
   `GET /v1/accounts/{id}/statement?from=YYYY-MM-DD&to=YYYY-MM-DD&limit=100` (pass `next_cursor` back as `cursor` for the next page).
12. Close a period, using a key with `ledger:close`: `POST /v1/ledgers/{id}/close` with `{"closed_through":"YYYY-MM-DD"}`. After that no
   entry can be posted, committed or reversed with a date on or before it. Re-opening is not supported: correct a closed period with a
   new entry in the open one ([ADR-0011](docs/adr/0011-period-close-and-effective-dating.md)).
13. `make verify` checks the ledger invariants of [design §9](docs/design.md) on the whole database and prints the rows that
   break one. It only reads, and it is safe to run while the API is serving. `./bin/bahi verify --tenant <id>` checks one tenant and
   `--json` prints the report as JSON. Exit code: 0 clean, 2 violations found, 1 the checks could not run.
14. `make purge` deletes the idempotency keys of every tenant that were last claimed more than 7 days ago. Nothing runs it by itself: on
   a server, schedule `bahi purge` once a day, for example with cron, and set `BAHI_MAINT_DATABASE_URL`. It is safe to run while the
   API is serving, and safe to stop and run again.

## Metrics, traces and dashboard

`bahi serve` sends metrics and traces with OpenTelemetry if `OTEL_EXPORTER_OTLP_ENDPOINT` is set, and nothing otherwise.

```bash
make dashboard                                              # Grafana and the collector, in Docker
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318    # OTLP over HTTP, not the gRPC port 4317
go run ./cmd/bahi serve                                     # with the settings of step 9 above
```

Then open <http://localhost:3000/d/bahi-m1>. New numbers arrive every 10 seconds. To see it under load, run the concurrency
tests in the same shell: `go test ./tests/concurrency -count=1 -concurrency.duration=30s`.

![The dashboard during the concurrency tests, first with the lock strategy, then with serializable](docs/images/bahi-m1-dashboard.png)

- **Metrics:** names and labels are all in `internal/telemetry/telemetry.go`. No label may hold a tenant, an account or another value
  without a fixed set; `TestLabels` keeps the list.
- **Traces:** in Grafana, *Explore*, *Tempo*. A posting is one request span, below it a `tx` span per attempt, and below that
  `lock.ledger` and `lock.balances`. `trace_id` in a log line and `instance` in an error response name the same trace.
- `bahi_lock_wait_seconds` includes the round trip to the database, so it is never zero. Under `serializable` it has no
  `balances` series, because that strategy takes no lock before it reads them.

## Tests

Run one package alone with `go test ./internal/testdb/ -race -count=1` (any package path works; `-count=1` skips the cache, `-run TestName` picks one test). A package with database tests starts its own PostgreSQL container in `TestMain` through `internal/testdb` and removes it when done.

### Property tests

`tests/property` sends random sequences of requests to the real API and database and to a small reference model
(`model.go`), and fails when an answer, a balance or `bahi verify` disagrees. The model is written from the approved
specs, never from the code: if the two disagree, the spec decides which one is wrong.

- **More sequences:** `go test ./tests/property -count=1 -timeout 60m -rapid.checks=1000`. The default is 100, which every push runs;
  `.github/workflows/nightly.yml` runs 5000. `-v` also prints how often each answer was reached.
- **Replay a failure:** the output starts with `To reproduce, specify ... -rapid.seed=N`. Run
  `go test ./tests/property -count=1 -rapid.seed=N` on the same commit. On the machine where it failed, plain
  `go test ./tests/property` replays the saved sequence in `testdata/rapid` first; delete that directory when done.
- **Read a failure:** the lines with `->` are the requests of the shortest sequence found, in order. Below them are both answers.
  rapid searches 30 seconds for it. If it is still long, look for the same failure in short sequences:
  `-rapid.steps=6 -rapid.checks=3000 -rapid.shrinktime=2m`.

### Concurrency tests

`tests/concurrency` runs the six scenarios of [spec W5-01](docs/specs/W5-01-concurrency-scenarios.md): many workers send
real HTTP requests at once, then each scenario compares the answers, the journal and `bahi verify`. It fails on any
answer the spec does not allow (a `500` always), on a deadlock counted by PostgreSQL, and on any verify violation.

- **Budgets:** every push runs 64 workers for about 5 seconds per scenario. `.github/workflows/nightly.yml` runs
  `go test ./tests/concurrency -race -count=1 -concurrency.workers=256 -concurrency.duration=2m`.
- **Replay a failure:** a failing scenario prints its seed. `-concurrency.seed=N` sends the same requests again, but the
  timing differs, so a race may need several runs (`-count=10 -failfast`).
- **The controls:** `go test -tags racetest -race -count=1 ./tests/concurrency -run Control` swaps in a store that is
  wrong on purpose (`internal/store/strategy_racy.go`) and checks that the suite sees it: an overdraft, and a deadlock.
  Without the `racetest` tag that code is not compiled.

### Fault tests

`tests/fault` breaks a request at the two moments that decide what a retry finds (design §8.3), for posting, committing and
reversing an entry. Then it sends the same request again with the same `Idempotency-Key` and runs `bahi verify`.

- **Death before `COMMIT`:** the test terminates the transaction's PostgreSQL process. Nothing may remain, and the retry does the work.
- **Lost response after `COMMIT`:** the test closes the client's connection. The retry must get the stored response back.
- Every push runs each case once. `.github/workflows/nightly.yml` runs `go test ./tests/fault -race -count=20`.
- The tests act through `store.Hooks` (`internal/store/hooks.go`), which the service never sets.
