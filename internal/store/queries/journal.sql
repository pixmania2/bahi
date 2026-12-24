-- CloseState returns the ledger's close watermark (null if it was never
-- closed) and the wall clock. It must run as its own statement after
-- LockLedgerShared or LockLedgerExclusive: at READ COMMITTED a statement sees what was committed
-- when the statement started, which for the locking statement itself is
-- before the wait.
--
-- name: CloseState :one
SELECT max(closed_through)::date AS closed_through, clock_timestamp()::timestamptz AS read_at
FROM period_closes
WHERE ledger_id = @ledger_id;

-- InsertPeriodClose moves the watermark. The trigger period_closes_forward
-- refuses a date that is not after the current one.
--
-- name: InsertPeriodClose :exec
INSERT INTO period_closes (tenant_id, ledger_id, closed_through, closed_at, closed_by)
VALUES ((SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @ledger_id, @closed_through, @closed_at,
        @closed_by);

-- ResolveAccounts finds the accounts of one ledger by id or by code.
--
-- name: ResolveAccounts :many
SELECT * FROM accounts
WHERE ledger_id = @ledger_id AND (id = ANY(@ids::uuid[]) OR code = ANY(@codes::text[]));

-- name: EntryIDByExternalRef :one
SELECT id FROM entries
WHERE ledger_id = @ledger_id AND external_system = @external_system::text AND external_id = @external_id::text;

-- InsertEntry inserts nothing (0 rows) if a unique index refuses the entry:
-- its external reference is already used in the ledger, or the entry it
-- resolves or reverses is already resolved or reversed. If another
-- transaction is inserting the conflicting entry, it waits for that
-- transaction first. created_xid is left to its default.
--
-- name: InsertEntry :execrows
INSERT INTO entries (id, tenant_id, ledger_id, kind, effective_date, description, external_system, external_id,
                     reverses_entry_id, resolves_entry_id, content_hash, created_at, created_by)
VALUES (@id, (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @ledger_id, @kind, @effective_date,
        @description, @external_system, @external_id, @reverses_entry_id, @resolves_entry_id, @content_hash,
        @created_at, @created_by)
ON CONFLICT DO NOTHING;

-- InsertEntryLines inserts all lines of one entry. The arrays are parallel.
--
-- name: InsertEntryLines :execrows
INSERT INTO entry_lines (tenant_id, entry_id, line_no, account_id, asset_code, direction, amount_minor, book,
                         effective_date)
SELECT (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @entry_id,
       unnest(@line_nos::integer[]), unnest(@account_ids::uuid[]), unnest(@asset_codes::text[]),
       unnest(@directions::text[]), unnest(@amounts_minor::bigint[]), @book, @effective_date;

-- InsertOutbox must run after LockBalances (spec W3-01, P8), or for a close
-- after LockLedgerExclusive: seq is drawn here, and only the locks make its
-- order match the commit order.
--
-- name: InsertOutbox :exec
INSERT INTO outbox (event_id, tenant_id, topic, partition_key, type, subject, traceparent, payload)
VALUES (@event_id, (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid), @topic, @partition_key, @type,
        @subject, @traceparent, @payload);

-- ResolverOf returns the commit or void that resolves a pending entry, or no
-- row while it is open.
--
-- name: ResolverOf :one
SELECT id FROM entries WHERE resolves_entry_id = @pending_id::uuid;

-- ReversalOf returns the entry that reverses the given one, or no row.
--
-- name: ReversalOf :one
SELECT id FROM entries WHERE reverses_entry_id = @original_id::uuid;

-- name: GetEntry :one
SELECT sqlc.embed(e), r.id AS reversed_by, s.id AS resolved_by, s.kind AS resolved_kind
FROM entries AS e
LEFT JOIN entries AS r ON r.tenant_id = e.tenant_id AND r.reverses_entry_id = e.id
LEFT JOIN entries AS s ON s.tenant_id = e.tenant_id AND s.resolves_entry_id = e.id
WHERE e.id = @id;

-- name: GetEntryLines :many
SELECT l.line_no, l.account_id, a.code AS account_code, a.flags AS account_flags, l.asset_code, l.direction, l.amount_minor
FROM entry_lines AS l
JOIN accounts AS a ON a.id = l.account_id
WHERE l.entry_id = @entry_id
ORDER BY l.line_no;
