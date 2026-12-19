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
