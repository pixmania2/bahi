-- W1-04 follow-up: the database checks account flags and their copies.
--
-- 1. accounts.flags may hold only the three known bits (1, 2 and 4), so it is
--    a number from 0 to 7. A new flag needs a migration that widens the check.
--
-- 2. account_balances.limit_debits and limit_credits always equal bits 1 and 2
--    of accounts.flags. The limit CHECKs read the copies, so a wrong copy
--    would switch a limit off without any error.
--
-- How 2 works: a CHECK cannot read another table, but a foreign key can
-- compare columns of two tables. So accounts gets the two limits as generated
-- columns (PostgreSQL computes them from flags and nobody can write them), and
-- the foreign key from account_balances to accounts now includes them. A
-- balance row whose copies differ has no matching account and is refused, and
-- so is a change of accounts.flags that would leave the copies behind.
--
-- Postings do not pay for this: PostgreSQL checks a foreign key on UPDATE only
-- when one of its columns changes, and a posting changes only totals and
-- version. Creating an account maintains one more index.

-- +goose Up

-- Adding stored generated columns rewrites accounts and locks it meanwhile.
ALTER TABLE accounts
    ADD CONSTRAINT accounts_flags_known CHECK (flags BETWEEN 0 AND 7),
    ADD COLUMN limit_debits  boolean NOT NULL GENERATED ALWAYS AS ((flags & 1) <> 0) STORED,
    ADD COLUMN limit_credits boolean NOT NULL GENERATED ALWAYS AS ((flags & 2) <> 0) STORED;

-- The target of the foreign key below. accounts_tenant_id_id_key already makes
-- the first two columns unique; a foreign key needs an index on all of its own.
ALTER TABLE accounts
    ADD CONSTRAINT accounts_limits_key UNIQUE (tenant_id, id, limit_debits, limit_credits);

-- ADD FOREIGN KEY checks existing rows with a query that obeys row-level
-- security. The migration sets no tenant, so with FORCE that query sees no
-- rows and would accept wrong copies. Without FORCE the table owner sees every
-- row. Goose runs this file in one transaction and ALTER TABLE holds an
-- exclusive lock, so no other session ever sees the tables without FORCE.
ALTER TABLE accounts         NO FORCE ROW LEVEL SECURITY;
ALTER TABLE account_balances NO FORCE ROW LEVEL SECURITY;

-- The new key replaces the old one: it includes the same two columns, and no
-- column of it can be null.
ALTER TABLE account_balances
    DROP CONSTRAINT account_balances_tenant_id_account_id_fkey,
    ADD CONSTRAINT account_balances_limits_match_flags
        FOREIGN KEY (tenant_id, account_id, limit_debits, limit_credits)
        REFERENCES accounts (tenant_id, id, limit_debits, limit_credits);

ALTER TABLE accounts         FORCE ROW LEVEL SECURITY;
ALTER TABLE account_balances FORCE ROW LEVEL SECURITY;

-- +goose Down

ALTER TABLE account_balances
    DROP CONSTRAINT account_balances_limits_match_flags,
    ADD CONSTRAINT account_balances_tenant_id_account_id_fkey
        FOREIGN KEY (tenant_id, account_id) REFERENCES accounts (tenant_id, id);
ALTER TABLE accounts
    DROP CONSTRAINT accounts_limits_key,
    DROP COLUMN limit_credits,
    DROP COLUMN limit_debits,
    DROP CONSTRAINT accounts_flags_known;
