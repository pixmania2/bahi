# W5-03 · Privilege tests, journal attack cases, log hygiene

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 5 | W3-03 | AI draft, owner review | Haiku | 1.5 |

## Context
Design §11 claims: the application role cannot rewrite history (threat T2), tenants cannot touch each
other's journal (T1), clients cannot supply the tenant (T4), and logs carry no narration or external ids
(T7). Each claim needs a test that fails if it stops being true.

## Scope
- As `bahi_app`: `UPDATE`, `DELETE`, `TRUNCATE` on `entries`, `entry_lines`, `period_closes`, `assets`,
  `accounts` → permission denied; `SELECT`, `UPDATE`, `DELETE` on `outbox` → denied.
- As `bahi_relay`: `SELECT` on `entries` → denied; `UPDATE outbox SET payload = ...` → denied;
  `UPDATE outbox SET published_at = now()` → ok.
- As `bahi_maint`: only `idempotency_keys`. As `bahi_verify`: any write → denied.
- Journal attack cases added to the tenancy suite of W1-05: tenant A posts a line to tenant B's account id
  → `422 unknown-account`; A reads B's entry → `404`; A commits, voids, reverses B's entries → `404`;
  A reuses B's idempotency key value → treated as a fresh key; A reuses B's `external_ref` → succeeds.
- API: a body containing `tenant_id` or `tenant` anywhere → `400 validation-failed` (unknown field).
- Log test: run a posting with a distinctive description, external id and account code; capture all log
  output for the request; assert none of the three strings appears, and that tenant id, route, status and
  trace id do.

## Out of scope
Penetration testing; rate limits.

## Acceptance tests
All cases above, green, in push CI.

## Files likely touched
`internal/store/privileges_test.go`, `internal/store/tenancy_test.go`, `internal/api/logging_test.go`.

## Definition of done
- Each test names the threat (T1, T2, T4, T7) it covers in its doc comment.
- Catalog test from W1-05 (every tenant table has forced RLS) still passes with the journal tables.
