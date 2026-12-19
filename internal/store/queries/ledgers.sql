-- name: InsertLedger :one
INSERT INTO ledgers (id, tenant_id, name)
VALUES (@id, (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @name)
RETURNING *;

-- name: GetLedger :one
SELECT * FROM ledgers WHERE id = @id;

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
