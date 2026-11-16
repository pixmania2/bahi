# W1-01 · Repo skeleton and CI

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 1 | none | AI draft, owner review | Haiku | 1 |

## Context
Bahi is a double-entry ledger service in Go on PostgreSQL 16. Repository rules are in `CLAUDE.md`; the design
is in `docs/design.md`. Nothing but documentation exists yet. This issue creates the empty, buildable shell
that every later issue adds to. One binary with sub-commands: `serve`, `relay`, `verify`, `admin`
(design §5).

## Scope
- `go.mod` for module `github.com/pixmania2/bahi`, current stable Go, version pinned in `go.mod` and `.tool-versions`.
- `cmd/bahi/main.go`: sub-command dispatch with the standard library only. Each sub-command prints
  "not implemented" and exits 1, except `--help` and `version`.
- Empty packages with a `doc.go` each: `internal/money`, `internal/ledger`, `internal/store`, `internal/api`.
- `Makefile`: `up` (starts Postgres from the platform compose file, path taken from `PLATFORM_DIR`, default
  `../money-stack-platform`), `test` (`go test ./... -race`), `lint`, `migrate` (placeholder), `demo`, `bench`
  (placeholders that say which issue implements them).
- `.golangci.yml` with the default linters plus `errcheck`, `govet`, `staticcheck`, `gosec`, `sqlclosecheck`.
- `.github/workflows/ci.yml`: on push and pull request, run lint, `go vet`, `go test ./... -race`.
- `.env.example` with `BAHI_DATABASE_URL`, `BAHI_HTTP_ADDR`.

## Out of scope
Any business logic, HTTP server, database code or dependency other than the linters.

## Acceptance tests
- `make lint` and `make test` succeed on a clean clone.
- `go run ./cmd/bahi --help` lists the four sub-commands; `go run ./cmd/bahi serve` exits 1 with "not implemented".
- CI is green on the pull request.

## Files likely touched
`go.mod`, `cmd/bahi/main.go`, `internal/*/doc.go`, `Makefile`, `.golangci.yml`, `.github/workflows/ci.yml`,
`.env.example`, `.tool-versions`, `README.md` (add a "Build" section of five lines).

## Definition of done
- Acceptance tests pass; CI green.
- No dependency added beyond those named in `CLAUDE.md`.
- Pull request describes what changed and how it was tested, and explains any Go idiom a newcomer would not know.
