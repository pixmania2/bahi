# bahi


Double-entry ledger service with bank reconciliation, in Go on PostgreSQL 16. Design: [`docs/design.md`](docs/design.md).

## Build

1. Install Go (any recent version; the pinned toolchain in `go.mod` downloads itself) and Docker.
2. `make test` runs the unit tests with the race detector; `make lint` installs the pinned golangci-lint into `./bin` and runs it.
3. `go run ./cmd/bahi --help` lists the sub-commands (`serve`, `relay`, `verify`, `admin`).
4. `make up` starts Postgres from `../money-stack-platform` (override with `PLATFORM_DIR=...`).
5. Copy `.env.example` to `.env` for local settings; `make help` lists every target.
