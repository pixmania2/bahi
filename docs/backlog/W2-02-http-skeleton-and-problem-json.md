# W2-02 · HTTP skeleton, strict decoding and problem+json

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 2 | W1-01 | AI draft, owner review | Sonnet | 1.5 |

## Context
Errors follow RFC 9457 `application/problem+json` with a stable `type` per problem (design §7.3). Rule for
status codes: **422** when the request can never succeed as written, **409** when it conflicts with current
state. The `type` URI scheme is open question Q8; until the owner decides, use `urn:bahi:problem:<slug>` from
one constant so it can be changed in a single place.

## Scope
- `bahi serve`: `net/http` server with `chi`, graceful shutdown on SIGINT/SIGTERM, address from `BAHI_HTTP_ADDR`.
- `internal/api/problem`: one Go value per row of the catalogue in design §7.3 (slug, status, title) and
  `Write(w, r, problem, detail, extensions)`. `instance` carries the trace id.
- `internal/api/decode`: JSON decoding with `DisallowUnknownFields`, a 1 MiB body cap, rejection of trailing
  data, and amounts decoded as base-10 integer strings (design Q15) so that JSON numbers, fractions, exponents, leading
  zeros and values outside `int64` are rejected with `validation-failed` and a JSON pointer to the field.
- Middleware: request id, panic recovery (→ `internal`), structured request log with `log/slog` (tenant id,
  route pattern, status, duration, trace id; nothing from the body), OpenTelemetry HTTP instrumentation with
  W3C `traceparent` extraction.
- `RequireIdempotencyKey` middleware for mutating routes: header present, 1 to 255 visible ASCII
  characters, else `400 idempotency-key-missing` (format is open question Q10; keep the check in one function).
- `GET /healthz` (process up) and `GET /readyz` (database reachable).

## Out of scope
Business endpoints; metrics (W6-02).

## Acceptance tests
- Unknown field in a body → `400 validation-failed` naming the field.
- `{"amount_minor": 1.5}`, `1e3`, `100`, `9007199254740992` (JSON numbers), `"0100"` and `"9223372036854775808"` →
  rejected; `"100"`, `"9007199254740992"` and `"9223372036854775807"` → accepted by the decoder. (Updated for Q15,
  decided 2026-12-18: amounts are base-10 integer strings over the full `int64` range, so the original line, written
  for JSON numbers with a 2^53 − 1 bound, no longer applies.)
- Body over 1 MiB → `400`. Two JSON documents in one body → `400`.
- A handler that panics → `500` problem with no stack trace in the body; the log line has the trace id.
- Every problem response has `Content-Type: application/problem+json` and the five standard members.
- Mutating test route without the header → `400 idempotency-key-missing`.

## Files likely touched
`cmd/bahi/serve.go`, `internal/api/server.go`, `internal/api/problem/*.go`, `internal/api/decode/*.go`,
`internal/api/middleware/*.go`.

## Definition of done
- Tests pass; `chi` and the OpenTelemetry HTTP packages are the only new dependencies (OpenTelemetry needs
  the owner's approval first: ask in the pull request before adding it).
- Pull request lists the problem slugs implemented and confirms they match design §7.3 one for one.
