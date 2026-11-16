# W6-02 · Observability minimum: metrics, spans, one dashboard

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 6 | W5-04 | AI draft, owner review | Sonnet | 2 |

## Context
Design §12 defines the SLIs. For M1 two matter: post latency (p99 of `POST /v1/entries`, successful
requests) and write error rate (5xx share, with `503 retry-exhausted` separate). The benchmark also needs
lock wait and retry counts. Telemetry goes over OTLP to the collector in the platform compose stack
(`grafana/otel-lgtm`, ports 4317/4318, Grafana on 3000). **First candidate to cut if the milestone is late:**
keep the metrics, drop the dashboard.

## Scope
- OpenTelemetry SDK setup (traces and metrics over OTLP, endpoint from `OTEL_EXPORTER_OTLP_ENDPOINT`,
  disabled when unset).
- Spans: request (from W2-02), `tx` (attributes: strategy, attempt), `lock.balances` (attribute: wait in ms,
  number of accounts), `lock.ledger`.
- Metrics: `bahi_http_request_duration_seconds` histogram by route pattern, method, status;
  `bahi_tx_retries_total` by strategy and reason (`serialization`, `deadlock`); `bahi_tx_retry_exhausted_total`;
  `bahi_lock_wait_seconds` histogram by lock kind; `bahi_idempotent_replays_total`;
  `bahi_db_pool_in_use`, `bahi_db_pool_acquire_wait_seconds`; `bahi_outbox_unpublished` gauge
  (count of rows with `published_at is null`, sampled every 15 s through a query as `bahi_relay`).
- `deploy/grafana/bahi-m1.json`: one dashboard with post p50/p99, request rate by status, retries by reason,
  lock wait p99, pool usage.
- No metric label may carry a tenant id, account id or any unbounded value.

## Out of scope
Alerts, SLO targets, log shipping, outbox lag SLI (needs the relay, M2).

## Acceptance tests
- Unit test with an in-memory metric reader: one successful post increments the duration histogram once;
  a forced retry increments `bahi_tx_retries_total{reason="serialization"}`.
- Test that label sets contain only the allowed keys.
- With telemetry unset, the service starts and serves requests (no collector needed for tests).
- Manual check recorded in the pull request: screenshot of the dashboard during the concurrency suite.

## Files likely touched
`internal/telemetry/*.go`, `internal/store/*.go` (span and counter calls), `deploy/grafana/bahi-m1.json`, `.env.example`.

## Definition of done
- Tests pass; no new dependency beyond the OpenTelemetry Go SDK and OTLP exporters (owner approval recorded).
- Overhead noted: run concurrency scenario 2 with telemetry on and off and report the throughput difference.
