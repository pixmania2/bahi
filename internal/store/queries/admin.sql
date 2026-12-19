-- Operator queries for `bahi admin`. They run as bahi_owner over the
-- BAHI_ADMIN_DATABASE_URL connection, never as bahi_app (which may not
-- write tenants or api_keys).

-- name: InsertTenant :one
INSERT INTO tenants (id, name)
VALUES (@id, @name)
RETURNING *;

-- name: InsertAPIKey :one
INSERT INTO api_keys (id, tenant_id, key_hash, scopes, label)
VALUES (@id, @tenant_id, @key_hash, @scopes, @label)
RETURNING id, tenant_id, scopes, label, created_at;

-- RevokeAPIKey marks a key revoked. Revoking an already revoked key keeps
-- the first revocation time, so running the command twice is harmless.
--
-- name: RevokeAPIKey :one
UPDATE api_keys
SET revoked_at = coalesce(revoked_at, now())
WHERE id = @id
RETURNING id, tenant_id, revoked_at;
