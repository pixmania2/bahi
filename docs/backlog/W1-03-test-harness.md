# W1-03 · Database test harness (Testcontainers, migrations, roles)

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 1 | W1-01 | AI draft, owner review | Sonnet | 1.5 |

## Context
Integration tests run against real PostgreSQL 16 in Testcontainers, never a mock (`CLAUDE.md`). Bahi uses
several database roles (design §11): `bahi_owner` runs migrations and owns objects; `bahi_app` is what the
service connects as; `bahi_relay`, `bahi_maint` and `bahi_verify` are narrow roles. Tests must connect as the
real roles, because privileges and row-level security are part of what is tested. Isolation between tests
comes from creating a fresh tenant per test, not a fresh database.

## Scope
- `deploy/bootstrap.sql`: idempotent creation of the five roles (login, no superuser; `bahi_verify` and
  `bahi_maint` with `BYPASSRLS`; passwords from psql variables). Run by a superuser before migrations.
- `migrations/` directory managed by `goose`, with one placeholder migration.
- `make migrate`: runs bootstrap, then goose as `bahi_owner`, against `BAHI_DATABASE_URL`.
- `internal/testdb`: `Start(m *testing.M)` starts one `postgres:16` container per test package, runs
  bootstrap and all migrations, and exposes `Pool(role)` returning a `pgxpool.Pool` connected as that role.
- `testdb.NewTenant(t)`: inserts a tenant as `bahi_owner` and returns its id (implemented fully in W1-04;
  here it may be a stub that the smoke test does not use).

## Out of scope
Schema beyond the placeholder; any store code.

## Acceptance tests
- A smoke test connects as `bahi_app` and runs `select current_user` → `bahi_app`.
- A test asserts `bahi_app` is neither superuser nor `BYPASSRLS` (`pg_roles`).
- Running the package's tests twice in a row works (no leftover containers; use Testcontainers reaping).
- `make migrate` against the platform compose Postgres succeeds twice (idempotent).

## Files likely touched
`deploy/bootstrap.sql`, `migrations/00001_placeholder.sql`, `internal/testdb/*.go`, `Makefile`, `go.mod`
(adds `pgx/v5`, `goose`, `testcontainers-go`: all pre-approved in `CLAUDE.md`).

## Definition of done
- Acceptance tests pass locally and in CI (GitHub runners have Docker).
- CI time for this package under 60 seconds.
- Pull request states how to run one test package alone.
