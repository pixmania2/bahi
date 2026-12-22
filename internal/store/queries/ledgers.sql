-- name: InsertLedger :one
INSERT INTO ledgers (id, tenant_id, name)
VALUES (@id, (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @name)
RETURNING *;

-- name: GetLedger :one
SELECT * FROM ledgers WHERE id = @id;

-- GetLedgerWithClose reads a ledger and its close watermark, null if it was
-- never closed.
--
-- name: GetLedgerWithClose :one
SELECT sqlc.embed(ledgers),
       (SELECT max(closed_through) FROM period_closes WHERE ledger_id = ledgers.id)::date AS closed_through
FROM ledgers
WHERE id = @id;

-- name: InsertAsset :one
INSERT INTO assets (tenant_id, code, kind, scale)
VALUES ((SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @code, @kind, @scale)
RETURNING *;

-- name: GetAsset :one
SELECT * FROM assets WHERE code = @code;

-- InsertAccount inserts an account and its balance row in one statement, so
-- an account never exists without a balance row. The balance row's limit
-- copies are computed here from the account's flags (bit 1 and bit 2), not
-- passed in, so the two cannot disagree when created through this query.
--
-- name: InsertAccount :one
WITH account AS (
    INSERT INTO accounts (id, tenant_id, ledger_id, code, name, asset_code, type, flags)
    VALUES (@id, (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid),
            @ledger_id, @code, @name, @asset_code, @type, @flags)
    RETURNING *
), balance AS (
    INSERT INTO account_balances (account_id, tenant_id, limit_debits, limit_credits)
    SELECT account.id, account.tenant_id, (account.flags & 1) <> 0, (account.flags & 2) <> 0
    FROM account
)
SELECT * FROM account;

-- name: GetAccount :one
SELECT * FROM accounts WHERE id = @id;

-- name: GetBalance :one
SELECT * FROM account_balances WHERE account_id = @account_id;

-- InsertAssetIfAbsent registers an asset unless the tenant already has one
-- with that code. If another transaction is registering the same code, it
-- waits for that transaction and then does nothing.
--
-- name: InsertAssetIfAbsent :exec
INSERT INTO assets (tenant_id, code, kind, scale)
VALUES ((SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @code, @kind, @scale)
ON CONFLICT (tenant_id, code) DO NOTHING;

-- RegisteredAssetCodes returns which of the given codes the tenant has
-- registered.
--
-- name: RegisteredAssetCodes :many
SELECT code FROM assets WHERE code = ANY(@codes::text[]);

-- InsertAccounts inserts many accounts of one ledger, each with its balance
-- row, in one statement. The arrays are parallel: element i of each
-- describes account i (several unnest calls in one SELECT list advance
-- together).
--
-- A code the ledger already uses is skipped, not an error, and is missing
-- from the returned rows; the caller compares and rolls back. That way one
-- statement both inserts and names every duplicate, with no gap between a
-- check and the insert for another transaction to slip into.
--
-- Rows are inserted in code order so that two requests with overlapping
-- codes wait for each other in the same order and cannot deadlock.
--
-- name: InsertAccounts :many
WITH input AS (
    SELECT unnest(@ids::uuid[])         AS id,
           unnest(@codes::text[])       AS code,
           unnest(@names::text[])       AS name,
           unnest(@asset_codes::text[]) AS asset_code,
           unnest(@types::text[])       AS type,
           unnest(@flags::integer[])    AS flags
), account AS (
    INSERT INTO accounts (id, tenant_id, ledger_id, code, name, asset_code, type, flags)
    SELECT input.id, (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid),
           @ledger_id, input.code, input.name, input.asset_code, input.type, input.flags
    FROM input
    ORDER BY input.code
    ON CONFLICT (ledger_id, code) DO NOTHING
    RETURNING *
), balance AS (
    INSERT INTO account_balances (account_id, tenant_id, limit_debits, limit_credits)
    SELECT account.id, account.tenant_id, (account.flags & 1) <> 0, (account.flags & 2) <> 0
    FROM account
)
SELECT * FROM account;

-- GetAccountWithClosed reads an account and its closed state, which lives
-- on the balance row (design §6.1: static and mutable state are split).
--
-- name: GetAccountWithClosed :one
SELECT sqlc.embed(accounts), account_balances.closed
FROM accounts
JOIN account_balances ON account_balances.account_id = accounts.id
WHERE accounts.id = @id;
