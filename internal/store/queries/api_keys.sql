-- APIKeyByHash finds a key by the hash of its plaintext. It runs before the
-- tenant is known (api_keys has no row-level security), so it is the one
-- query that does not go through InTenantTx. See store.APIKeyByHash.
--
-- name: APIKeyByHash :one
SELECT * FROM api_keys WHERE key_hash = @key_hash;
