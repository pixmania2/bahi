-- W2-01: API keys (design §11 and Q5: static hashed keys, created by an
-- operator command).
--
-- No row-level security on this table. The application looks a key up
-- BEFORE it knows the tenant, because the key is what tells it the tenant
-- (ADR-0010; the RLS catalog test lists api_keys as exempt). The protection
-- is instead:
--   * bahi_app may only SELECT, so a stolen application credential cannot
--     mint, change or revoke keys. Keys are written by `bahi admin`, which
--     connects as the owner.
--   * Only a hash is stored: SHA-256(pepper || key), where the pepper comes
--     from the environment (BAHI_KEY_PEPPER) and never reaches the database.
--     Reading this table gives neither the keys nor a way to test guesses
--     against them offline without the pepper.

-- +goose Up

CREATE TABLE api_keys (
    id         uuid        PRIMARY KEY,
    tenant_id  uuid        NOT NULL REFERENCES tenants (id),
    key_hash   bytea       NOT NULL UNIQUE CHECK (octet_length(key_hash) = 32), -- SHA-256
    scopes     text[]      NOT NULL CHECK (
                               cardinality(scopes) > 0
                               AND scopes <@ ARRAY['ledger:read', 'ledger:write', 'ledger:close', 'ledger:system']::text[]
                           ),
    label      text        NOT NULL CHECK (label <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz -- null while the key is valid
);

GRANT SELECT ON api_keys TO bahi_app, bahi_verify;

-- +goose Down

DROP TABLE api_keys;
