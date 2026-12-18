# W2-01 · API-key authentication and tenant provisioning

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 2 | W1-05 | AI draft, owner review | Sonnet | 1.5 |

## Context
Design §11 proposes (open question Q5) that MVP authenticates with static API keys behind a small interface,
so the ledger does not depend on an identity provider yet. Q5 was decided on 2026-12-18 as proposed in design §17.
The tenant of a request comes only from the authenticated principal.

## Scope
- Migration: `api_keys (id uuid pk, tenant_id uuid references tenants, key_hash bytea unique, scopes text[],
  label text, created_at, revoked_at)`. No RLS (looked up before the tenant is known). `bahi_app`: `SELECT` only.
- `internal/api/auth`: `type Principal struct { TenantID, Subject string; Scopes []string }`;
  `type Authenticator interface { Authenticate(ctx, r *http.Request) (Principal, error) }`;
  implementation `KeyAuthenticator` reading `Authorization: Bearer <key>`, hashing with SHA-256 over
  `pepper || key` (`BAHI_KEY_PEPPER` from the environment), comparing in constant time.
- Keys are 32 random bytes, base64url, prefixed `bahi_`; shown once at creation, never stored or logged.
- `bahi admin create-tenant --name <n>` and `bahi admin create-key --tenant <id> --scopes a,b --label <l>`,
  connecting with an owner-level URL from `BAHI_ADMIN_DATABASE_URL`.
- Scopes: `ledger:read`, `ledger:write`, `ledger:close`, `ledger:system`.
- Middleware that puts the `Principal` in the request context, plus `RequireScope(scope)`.

## Out of scope
OIDC/JWT, key rotation, rate limiting, any admin HTTP API.

## Acceptance tests
- No header, malformed header, unknown key, revoked key → `401` with problem type `unauthenticated`.
- Valid key without the required scope → `403` `forbidden`.
- Valid key → handler sees the right tenant id.
- The plaintext key does not appear in logs (capture log output in the test and search it).
- `create-key` twice yields different keys; `key_hash` differs.

## Files likely touched
`migrations/0000N_api_keys.sql`, `internal/api/auth/*.go`, `cmd/bahi/admin.go`, `.env.example`.

## Definition of done
- Tests pass; CI green; `.env.example` documents the two new variables.
- Pull request explains why a fast hash is acceptable here (high-entropy random keys) and would not be for passwords.
