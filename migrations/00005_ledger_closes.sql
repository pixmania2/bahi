-- W5-04: a close counter on the ledger row (docs/specs/W5-04-serializable-strategy.md, Q1).
--
-- A SERIALIZABLE transaction sees the database as it was at its first
-- statement. A posting that waited for a close would therefore read the old
-- watermark and post into the closed period (invariant 7). So every close
-- raises ledgers.closes, and a SERIALIZABLE posting locks its ledger row with
-- FOR SHARE. If a close changed the row in the meantime, PostgreSQL refuses
-- that lock with a serialization failure, and the posting runs again.
--
-- The number itself means nothing. Only the change of the row matters.
-- period_closes stays the only record of closes.

-- +goose Up

ALTER TABLE ledgers ADD COLUMN closes bigint NOT NULL DEFAULT 0;

-- The right to update one column is also what FOR SHARE needs. Every other
-- column of ledgers stays insert-only for the application role.
GRANT UPDATE (closes) ON ledgers TO bahi_app;

-- +goose Down

-- Dropping the column drops its grant with it.
ALTER TABLE ledgers DROP COLUMN closes;
