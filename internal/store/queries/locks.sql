-- The queries in this file are called only from locks.go (ADR-0001: one
-- helper locks and updates balance rows). TestOnlyLocksTouchesBalances
-- enforces it.

-- LockLedgerShared takes the ledger's advisory lock in shared mode until the
-- transaction ends (ADR-0011). Postings share it; a close takes it
-- exclusively. It returns the number of ledgers found. For 0, the ledger does
-- not exist or is another tenant's, and no lock was taken: a tenant can
-- therefore never hold up a close in someone else's ledger.
--
-- name: LockLedgerShared :execrows
SELECT pg_advisory_xact_lock_shared(@class::integer, @ledger_hash::integer)
FROM ledgers
WHERE id = @ledger_id;

-- LockLedgerExclusive takes the same lock exclusively, for a close: it waits
-- until every posting that holds the lock has ended, and postings that ask for
-- it from then on wait for the close. It returns the number of ledgers found,
-- like LockLedgerShared.
--
-- name: LockLedgerExclusive :execrows
SELECT pg_advisory_xact_lock(@class::integer, @ledger_hash::integer)
FROM ledgers
WHERE id = @ledger_id;

-- LockBalances locks the balance rows in ascending account_id order and
-- returns them. PostgreSQL sorts first and locks each row as it returns it,
-- so every transaction takes the locks in the same order and two of them can
-- never each hold a row that the other wants. After waiting for a lock, READ
-- COMMITTED returns the latest committed version of the row.
--
-- name: LockBalances :many
SELECT * FROM account_balances
WHERE account_id = ANY(@account_ids::uuid[])
ORDER BY account_id
FOR NO KEY UPDATE;

-- UpdateBalances adds a delta to the totals of each account and raises its
-- version by 1. The arrays are parallel. The rows must already be locked by
-- LockBalances, so the order of the updates does not matter.
--
-- name: UpdateBalances :many
UPDATE account_balances AS b
SET debits_posted   = b.debits_posted   + d.debits_posted,
    credits_posted  = b.credits_posted  + d.credits_posted,
    debits_pending  = b.debits_pending  + d.debits_pending,
    credits_pending = b.credits_pending + d.credits_pending,
    version         = b.version + 1
FROM (SELECT unnest(@account_ids::uuid[])       AS account_id,
             unnest(@debits_posted::bigint[])   AS debits_posted,
             unnest(@credits_posted::bigint[])  AS credits_posted,
             unnest(@debits_pending::bigint[])  AS debits_pending,
             unnest(@credits_pending::bigint[]) AS credits_pending) AS d
WHERE b.account_id = d.account_id
RETURNING b.account_id, b.version;

-- CheckNoNewClose locks the ledger row in shared mode. It is only for
-- SERIALIZABLE transactions, and must follow LockLedgerShared. If a close
-- changed the row (RaiseCloses) after this transaction's snapshot was taken,
-- PostgreSQL answers with a serialization failure (40001), because the
-- snapshot shows an old watermark. Otherwise it never waits: a close cannot
-- hold the row while this transaction has the ledger's advisory lock.
--
-- name: CheckNoNewClose :exec
SELECT closes FROM ledgers WHERE id = @ledger_id FOR SHARE;

-- RaiseCloses is the other half: every close runs it, whatever its strategy,
-- after LockLedgerExclusive.
--
-- name: RaiseCloses :exec
UPDATE ledgers SET closes = closes + 1 WHERE id = @ledger_id;

-- ReadBalances is LockBalances without the locks, for SERIALIZABLE.
--
-- name: ReadBalances :many
SELECT * FROM account_balances
WHERE account_id = ANY(@account_ids::uuid[])
ORDER BY account_id;

-- UpdateBalance is UpdateBalances for one account. The statements of a batch
-- run one after the other in the order given, so rows that are not locked yet
-- are locked in that order.
--
-- name: UpdateBalance :batchone
UPDATE account_balances
SET debits_posted   = debits_posted   + @debits_posted,
    credits_posted  = credits_posted  + @credits_posted,
    debits_pending  = debits_pending  + @debits_pending,
    credits_pending = credits_pending + @credits_pending,
    version         = version + 1
WHERE account_id = @account_id
RETURNING version;
