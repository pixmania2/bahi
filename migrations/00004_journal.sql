-- W2-04: the journal (entries, lines), the close log, idempotency keys and
-- the event outbox.
--
-- Design §6.2 and §6.3, ADR-0002 (as-of index), ADR-0003 option B
-- (idempotency claim and lease), ADR-0004 (outbox), ADR-0005 (immutability,
-- commit and void as entries, balance enforced by the database), ADR-0010
-- (tenancy), ADR-0011 (close watermark).
--
-- The four trigger functions, in one sentence each:
--   * journal_immutable     refuses UPDATE, DELETE and TRUNCATE on the journal.
--   * entries_check_lines   at COMMIT, refuses an entry whose lines do not
--                           balance per asset, or are wrong for its kind.
--   * entry_lines_sealed    refuses a line for an entry that an earlier
--                           transaction created.
--   * period_closes_forward refuses a close that does not move the watermark
--                           forward.
--
-- All four run with the rights of the role that fired them (no SECURITY
-- DEFINER, ADR-0010), so row-level security applies inside them too. They
-- name tables with the public. prefix, because otherwise a temporary table of
-- the same name would be read instead.
--
-- entries.created_at and period_closes.closed_at have NO default on purpose.
-- They must be read from clock_timestamp() after the ledger lock is held
-- (spec W3-01, step P3). A default of now() would silently record the start
-- of the transaction, before the lock, and `bahi verify` compares the two.

-- +goose Up

CREATE TABLE entries (
    id                uuid        PRIMARY KEY,
    tenant_id         uuid        NOT NULL,
    ledger_id         uuid        NOT NULL,
    kind              text        NOT NULL CHECK (kind IN ('post', 'pending', 'commit', 'void')),
    effective_date    date        NOT NULL, -- business date, Asia/Kolkata calendar
    description       text,
    external_system   text,
    external_id       text,
    reverses_entry_id uuid,
    resolves_entry_id uuid,
    content_hash      bytea       NOT NULL CHECK (octet_length(content_hash) = 32), -- SHA-256
    created_at        timestamptz NOT NULL, -- no default, see the header comment
    created_by        text        NOT NULL,
    -- The transaction that created the entry, read by entry_lines_sealed.
    -- Never set it in an INSERT. It is bookkeeping, not business data: it is
    -- not part of content_hash and means nothing after a restore into another
    -- database cluster.
    created_xid       xid8        NOT NULL DEFAULT pg_current_xact_id(),
    UNIQUE (tenant_id, id), -- target of the composite foreign keys below
    FOREIGN KEY (tenant_id, ledger_id)         REFERENCES ledgers (tenant_id, id),
    FOREIGN KEY (tenant_id, reverses_entry_id) REFERENCES entries (tenant_id, id),
    FOREIGN KEY (tenant_id, resolves_entry_id) REFERENCES entries (tenant_id, id),
    -- A commit or void always names the entry it resolves; nothing else may.
    CONSTRAINT entries_resolves_kind
        CHECK ((kind IN ('commit', 'void')) = (resolves_entry_id IS NOT NULL)),
    -- A reversal is an ordinary posted entry.
    CONSTRAINT entries_reverses_kind
        CHECK (reverses_entry_id IS NULL OR kind = 'post'),
    -- Both halves of the external reference or neither. Without this, a row
    -- with a null system would escape the unique index below, because NULLs
    -- never collide.
    CONSTRAINT entries_external_ref_complete
        CHECK ((external_system IS NULL) = (external_id IS NULL))
);

CREATE UNIQUE INDEX entries_external_ref ON entries (ledger_id, external_system, external_id)
    WHERE external_id IS NOT NULL;
-- "Committed or voided at most once, never both" and "reversed at most once"
-- (ADR-0005) are these two indexes. They include tenant_id so that a
-- collision cannot reveal another tenant's entry (ADR-0010). The foreign keys
-- above already tie the referenced entry to the same tenant, so the rule is
-- exactly as strict as it would be on the id alone.
CREATE UNIQUE INDEX entries_resolved_once ON entries (tenant_id, resolves_entry_id)
    WHERE resolves_entry_id IS NOT NULL;
CREATE UNIQUE INDEX entries_reversed_once ON entries (tenant_id, reverses_entry_id)
    WHERE reverses_entry_id IS NOT NULL;

CREATE TABLE entry_lines (
    tenant_id      uuid      NOT NULL,
    entry_id       uuid      NOT NULL,
    line_no        integer   NOT NULL CHECK (line_no >= 1),
    account_id     uuid      NOT NULL,
    asset_code     text      NOT NULL, -- copied from the account
    direction      char(1)   NOT NULL CHECK (direction IN ('D', 'C')),
    amount_minor   bigint    NOT NULL CHECK (amount_minor > 0),
    book           char(1)   NOT NULL CHECK (book IN ('P', 'N')), -- P = posted, N = pending
    effective_date date      NOT NULL, -- copied from the entry
    PRIMARY KEY (entry_id, line_no),
    FOREIGN KEY (tenant_id, entry_id)   REFERENCES entries  (tenant_id, id),
    FOREIGN KEY (tenant_id, account_id) REFERENCES accounts (tenant_id, id)
);

-- Statements and as-of balances read one account's posted lines in this order.
CREATE INDEX entry_lines_statement ON entry_lines (account_id, effective_date, entry_id, line_no)
    WHERE book = 'P';

-- Append-only log of closes. A ledger's watermark is max(closed_through).
CREATE TABLE period_closes (
    tenant_id      uuid        NOT NULL,
    ledger_id      uuid        NOT NULL,
    closed_through date        NOT NULL,
    closed_at      timestamptz NOT NULL, -- no default, see the header comment
    closed_by      text        NOT NULL,
    PRIMARY KEY (ledger_id, closed_through),
    FOREIGN KEY (tenant_id, ledger_id) REFERENCES ledgers (tenant_id, id)
);

-- One row per Idempotency-Key. Claimed as in_progress in its own short
-- transaction, completed in the mutation's transaction (ADR-0003 option B).
CREATE TABLE idempotency_keys (
    tenant_id       uuid        NOT NULL,
    key             text        NOT NULL,
    request_hash    bytea       NOT NULL CHECK (octet_length(request_hash) = 32), -- SHA-256
    status          text        NOT NULL CHECK (status IN ('in_progress', 'completed')),
    lease_token     uuid        NOT NULL,
    lease_until     timestamptz NOT NULL,
    response_status smallint,
    response_body   jsonb,
    entry_id        uuid,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, key),
    FOREIGN KEY (tenant_id, entry_id) REFERENCES entries (tenant_id, id),
    -- A completed key can always be replayed.
    CONSTRAINT idempotency_keys_completed_has_response
        CHECK (status <> 'completed' OR (response_status IS NOT NULL AND response_body IS NOT NULL))
);

-- Events waiting for the relay. No row-level security: the relay serves every
-- tenant, and the application may only insert (ADR-0004, ADR-0010). tenant_id
-- has no foreign key, because the relay treats the row as a complete event
-- and never joins it to a ledger table.
CREATE TABLE outbox (
    seq           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id      uuid        NOT NULL UNIQUE,
    tenant_id     uuid        NOT NULL,
    topic         text        NOT NULL,
    partition_key text        NOT NULL,
    type          text        NOT NULL,
    subject       text        NOT NULL,
    traceparent   text,
    payload       jsonb       NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    published_at  timestamptz -- null until the broker has acknowledged the event
);

CREATE INDEX outbox_unpublished ON outbox (seq) WHERE published_at IS NULL;

-- Trigger 1: the journal is append-only (ADR-0005, 1D).
--
-- It fires once per STATEMENT, not per row, for two reasons: TRUNCATE has no
-- rows to fire on, and row-level security hides every row from an owner
-- session with no tenant set, so a per-row trigger would let a careless
-- UPDATE in a migration pass in silence with "0 rows".

-- +goose StatementBegin
CREATE FUNCTION journal_immutable() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% on % is not allowed: the journal is append-only, post a reversal instead',
        TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER entries_immutable
    BEFORE UPDATE OR DELETE OR TRUNCATE ON entries
    FOR EACH STATEMENT EXECUTE FUNCTION journal_immutable();
CREATE TRIGGER entry_lines_immutable
    BEFORE UPDATE OR DELETE OR TRUNCATE ON entry_lines
    FOR EACH STATEMENT EXECUTE FUNCTION journal_immutable();

-- Trigger 2: the database refuses an unbalanced entry (ADR-0005, 3B).
--
-- DEFERRABLE INITIALLY DEFERRED means it is queued when the entry is inserted
-- and runs at COMMIT, when the lines, inserted after the entry, are all there.
-- It is on entries, not entry_lines, so it runs once per entry, and so it
-- still runs for an entry that has no lines at all.

-- +goose StatementBegin
CREATE FUNCTION entries_check_lines() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    line_count bigint;
    wrong_book bigint;
    bad_asset  text;
BEGIN
    SELECT count(*),
           count(*) FILTER (WHERE book <> CASE NEW.kind WHEN 'pending' THEN 'N' ELSE 'P' END)
      INTO line_count, wrong_book
      FROM public.entry_lines
     WHERE entry_id = NEW.id;

    IF NEW.kind = 'void' THEN
        IF line_count > 0 THEN
            RAISE EXCEPTION 'entry % is a void and must have no lines, found %', NEW.id, line_count
                USING ERRCODE = 'check_violation', CONSTRAINT = 'entries_void_no_lines';
        END IF;
        RETURN NULL;
    END IF;

    IF line_count < 2 THEN
        RAISE EXCEPTION 'entry % needs at least 2 lines, found %', NEW.id, line_count
            USING ERRCODE = 'check_violation', CONSTRAINT = 'entries_min_lines';
    END IF;

    IF wrong_book > 0 THEN
        RAISE EXCEPTION 'entry % of kind % has % line(s) in the wrong book', NEW.id, NEW.kind, wrong_book
            USING ERRCODE = 'check_violation', CONSTRAINT = 'entries_line_book';
    END IF;

    -- sum(bigint) is numeric in PostgreSQL, so this cannot overflow.
    SELECT asset_code
      INTO bad_asset
      FROM public.entry_lines
     WHERE entry_id = NEW.id
     GROUP BY asset_code
    HAVING sum(amount_minor) FILTER (WHERE direction = 'D')
           IS DISTINCT FROM
           sum(amount_minor) FILTER (WHERE direction = 'C')
     ORDER BY asset_code
     LIMIT 1;
    IF FOUND THEN
        RAISE EXCEPTION 'entry % does not balance in asset %', NEW.id, bad_asset
            USING ERRCODE = 'check_violation', CONSTRAINT = 'entries_balanced';
    END IF;

    RETURN NULL; -- the return value of an AFTER trigger is ignored
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER entries_check_lines
    AFTER INSERT ON entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION entries_check_lines();

-- Trigger 3: a committed entry is sealed (owner decision, 2026-12-22).
--
-- Trigger 2 fires when an entry is inserted, so it never sees a line that a
-- later transaction adds. This one accepts lines only in the transaction that
-- created their entry. pg_current_xact_id() is the top-level transaction's
-- id, so savepoints (spec W3-01, step P2) make no difference.
--
-- It fires once per INSERT statement and reads all of that statement's rows
-- from new_lines. An entry of another tenant is hidden here by row-level
-- security; the foreign key refuses that line.

-- +goose StatementBegin
CREATE FUNCTION entry_lines_sealed() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    sealed uuid;
BEGIN
    SELECT e.id INTO sealed
      FROM new_lines l
      JOIN public.entries e ON e.id = l.entry_id
     WHERE e.created_xid <> pg_current_xact_id()
     LIMIT 1;
    IF FOUND THEN
        RAISE EXCEPTION 'entry % is already committed and cannot get new lines', sealed
            USING ERRCODE = 'restrict_violation', CONSTRAINT = 'entry_lines_sealed';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER entry_lines_sealed
    AFTER INSERT ON entry_lines
    REFERENCING NEW TABLE AS new_lines
    FOR EACH STATEMENT EXECUTE FUNCTION entry_lines_sealed();

-- Trigger 4: a close only moves forward (ADR-0011). It does not order a close
-- against postings or against another close; the ledger's advisory lock does
-- that (W3-01, W4-02).

-- +goose StatementBegin
CREATE FUNCTION period_closes_forward() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    watermark date;
BEGIN
    SELECT max(closed_through) INTO watermark
      FROM public.period_closes
     WHERE ledger_id = NEW.ledger_id;
    -- With no earlier close the watermark is null, the comparison is null,
    -- and IF treats null as false: the first close always passes.
    IF NEW.closed_through <= watermark THEN
        RAISE EXCEPTION 'closed_through % is not after the current watermark %', NEW.closed_through, watermark
            USING ERRCODE = 'check_violation', CONSTRAINT = 'period_closes_forward';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER period_closes_forward
    BEFORE INSERT ON period_closes
    FOR EACH ROW EXECUTE FUNCTION period_closes_forward();

-- Row-level security, same policy as migration 00002, on all but outbox.
ALTER TABLE entries          ENABLE ROW LEVEL SECURITY;
ALTER TABLE entries          FORCE  ROW LEVEL SECURITY;
ALTER TABLE entry_lines      ENABLE ROW LEVEL SECURITY;
ALTER TABLE entry_lines      FORCE  ROW LEVEL SECURITY;
ALTER TABLE period_closes    ENABLE ROW LEVEL SECURITY;
ALTER TABLE period_closes    FORCE  ROW LEVEL SECURITY;
ALTER TABLE idempotency_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE idempotency_keys FORCE  ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON entries FOR ALL
    USING      (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid))
    WITH CHECK (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid));
CREATE POLICY tenant_isolation ON entry_lines FOR ALL
    USING      (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid))
    WITH CHECK (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid));
CREATE POLICY tenant_isolation ON period_closes FOR ALL
    USING      (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid))
    WITH CHECK (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid));
CREATE POLICY tenant_isolation ON idempotency_keys FOR ALL
    USING      (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid))
    WITH CHECK (tenant_id = (SELECT nullif(current_setting('app.tenant_id', true), '')::uuid));

-- Grants (design §11).
GRANT SELECT, INSERT         ON entries, entry_lines, period_closes TO bahi_app;
GRANT SELECT, INSERT, UPDATE ON idempotency_keys                    TO bahi_app;
GRANT INSERT                 ON outbox                              TO bahi_app;
GRANT SELECT, UPDATE (published_at), DELETE ON outbox               TO bahi_relay;
GRANT SELECT, DELETE         ON idempotency_keys                    TO bahi_maint;
GRANT SELECT ON entries, entry_lines, period_closes, idempotency_keys, outbox TO bahi_verify;

-- +goose Down

-- Dropping a table drops its triggers, policies, indexes and grants. The
-- trigger functions are separate objects and go last.
DROP TABLE outbox;
DROP TABLE idempotency_keys;
DROP TABLE period_closes;
DROP TABLE entry_lines;
DROP TABLE entries;
DROP FUNCTION period_closes_forward();
DROP FUNCTION entry_lines_sealed();
DROP FUNCTION entries_check_lines();
DROP FUNCTION journal_immutable();
