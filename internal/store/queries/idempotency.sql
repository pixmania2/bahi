-- ClaimKey claims an idempotency key for one attempt (ADR-0003 option B). It
-- returns a row if the claim succeeded: the key is new, or the same request
-- claimed it before and that lease has run out, or an earlier attempt released
-- it. Otherwise it returns no row and changes nothing.
--
-- A released key is unused again, so any request may claim it (W2-05 spec, E2).
-- A lease that ran out is different: that attempt never reported back, so the
-- key stays reserved for its request.
--
-- Even then ON CONFLICT DO UPDATE has locked the existing row, so the
-- KeyState that follows in the same transaction reads a row that cannot
-- change or be purged in between.
--
-- name: ClaimKey :one
INSERT INTO idempotency_keys AS k (tenant_id, key, request_hash, status, lease_token, lease_until)
VALUES ((SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @key, @request_hash, 'in_progress',
        @lease_token, clock_timestamp() + make_interval(secs => @lease_seconds::float8))
ON CONFLICT (tenant_id, key) DO UPDATE
SET request_hash = excluded.request_hash,
    lease_token  = excluded.lease_token,
    lease_until  = excluded.lease_until
WHERE k.status = 'in_progress'
  AND (k.lease_until = '-infinity'
       OR (k.lease_until <= clock_timestamp() AND k.request_hash = excluded.request_hash))
RETURNING k.lease_token;

-- name: KeyState :one
SELECT request_hash, status, response_status, response_body
FROM idempotency_keys
WHERE key = @key;

-- CompleteKey stores the outcome. No row comes back if another attempt has
-- taken the key over. It returns the body as jsonb stores it, so the first
-- response and every replay have the same bytes.
--
-- name: CompleteKey :one
UPDATE idempotency_keys
SET status = 'completed', response_status = @response_status, response_body = @response_body, entry_id = @entry_id
WHERE key = @key AND lease_token = @lease_token AND status = 'in_progress'
RETURNING response_body;

-- ReleaseKey makes the key unused again: the attempt ended without an outcome
-- to remember. A lease_until of -infinity marks that, because the application
-- role has no DELETE on this table.
--
-- name: ReleaseKey :exec
UPDATE idempotency_keys
SET lease_until = '-infinity'
WHERE key = @key AND lease_token = @lease_token AND status = 'in_progress';
