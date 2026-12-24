# Bahi: Design Document

> Status: **M1 "ledger core" is built**, except its benchmark (§14) · **M2 is design only** · Last updated: 2026-12-24
> Parts marked *(M2)* do not exist in the code yet; `docs/backlog/M2-outline.md` lists them.
> The ADRs are Accepted and are the source of truth: where this document and an accepted ADR disagree, the ADR wins
> and this document is fixed.

## 1. Summary

Bahi is a multi-tenant double-entry ledger service with bank reconciliation, written in Go on PostgreSQL 16.
It records movements of value (money and securities) as immutable, balanced journal entries and answers one
question reliably: *what is the balance of this account, and which entries produced it?*

Headline guarantee: **no sequence of concurrent, retried or interrupted requests can create an unbalanced
entry, a balance that disagrees with the journal, or a second entry for the same idempotency key.**
Headline number: entries per second on a single hot account with zero invariant violations, measured for
two Postgres concurrency strategies in M1 and a third in M2.

Bahi is the system of record for the Money Stack. The same binary also runs as the core of three simulated
counterparties (a bank, an RTGS settlement book, a securities depository), each as a separate tenant. Bahi
does not know or care which of those roles a tenant plays.

## 2. Goals and non-goals

### Goals (MVP)

| # | Goal |
|---|------|
| G1 | Multi-tenant ledgers with a chart of accounts created from a template |
| G2 | Balanced multi-line entries, balanced **per asset**, in one or two phases (pending, then commit or void) |
| G3 | Append-only journal: corrections are reversal entries; nothing in the journal is updated or deleted |
| G4 | Idempotent mutations: a retried request never produces a second entry |
| G5 | Posted and pending balances per account, read-your-writes; balance as of a business date; account statement |
| G6 | Period close: no entry may be dated into a closed period |
| G7 | Every committed entry produces an event through a transactional outbox |
| G8 | Tenant isolation enforced by PostgreSQL row-level security and proven by tests |
| G9 | Reconciliation v1: import CSV bank statements, match by rule cascade, queue the rest as breaks |
| G10 | A reproducible benchmark of three concurrency strategies with an invariant check after every run |

**Milestones (owner decision, 2026-11-16, open question Q1).** The MVP is delivered in two parts.
**M1 "ledger core"**: G1 to G6, G8, the outbox *table* of G7 (rows written, not yet relayed), and G10 with two
strategies (lock-first and serializable). **M2**: G9 reconciliation, the relay to Redpanda that completes G7,
and the third (optimistic) strategy. The issue backlog for M1 is in `docs/backlog/`.

### Non-goals

| Non-goal | Why / where it lives instead |
|----------|------------------------------|
| Invoicing, GST, tax rounding | Producers (Munshi) send explicit lines, including round-off. Bahi only enforces balance |
| Deciding *which* accounts a business event hits | Posting rules belong to the producer. Bahi validates, it does not derive |
| FX conversion and revaluation | Stretch. Cross-asset entries are supported, but each asset must balance on its own |
| Partial commit of a pending entry | MVP commits the full pending amount or voids it |
| Expiry of pending entries by timeout | Needs a clock and a sweeper; the caller voids. Revisit when Tez needs margin blocks |
| Re-opening a closed period | The close watermark only moves forward |
| Account hierarchies and roll-ups | Sub-ledger accounts are a code convention (`2100:sup-x`); reports group by prefix later |
| High availability, replication, sharding, partitioning | Single Postgres primary. Documented limitation with a sketch in §16 |
| TigerBeetle engine | Stretch, with its own ADR (0006). MVP does not shape its interfaces around it (see §15) |
| Fuzzy / many-to-many reconciliation, MT940, camt.053 | Reconciliation v2 |
| Rate limiting, quotas, billing | Not needed for a single-operator deployment |
| Financial reports (trial balance, P&L, balance sheet) | Stretch; the data model keeps them a query away |

## 3. Background and domain

**Double entry.** Value is never created or destroyed inside a ledger, only moved. An entry is a set of
lines; each line debits or credits one account by a positive amount. For the entry to be valid, total debits
must equal total credits. Bahi applies that rule **per asset**: a delivery-versus-payment entry has a cash
leg in `INR` and a securities leg in an ISIN-like code, and each leg balances by itself.

**Normal balance.** Asset and expense accounts grow with debits; liability, equity and income accounts grow
with credits. Bahi stores raw debit and credit totals and derives the signed balance from the account type.
It never stores a signed balance, so there is no sign convention to get wrong in the write path.

**Entry versus transfer.** Bahi's primitive is the *entry* (two or more lines). A "transfer" in payments
vocabulary is simply a two-line entry in one asset. The API exposes entries only (Q7).

**Two phases.** A pending entry reserves value without moving it: the lines sit in a pending book and reduce
the *available* balance. A later commit moves the same amounts into the posted book; a void releases them.
This models card authorisation and capture, a UPI collect, or a margin block for an order.

**Reversal.** A posted entry is never edited. To correct it, post a new entry with every line's direction
flipped, linked to the original, with its own business date. The original stays in the period it was
posted in.

**Period close.** Once a business date range is closed, no entry may carry an effective date inside it.
Late corrections are dated in the open period and refer to the original.

**Reconciliation.** The ledger's view of a bank account is compared with the bank's statement. A statement
line that finds its ledger line is *matched*; anything left on either side is a *break*. Unidentified money
goes to a suspense account until someone works out what it is.

### Glossary

| Term | Meaning in Bahi |
|------|-----------------|
| Tenant | Isolation boundary. One business, bank or depository. Everything is scoped to a tenant by RLS |
| Ledger | A book of accounts inside a tenant. Entries never cross ledgers |
| Asset | What an account holds: a currency (`INR`, scale 2) or a security (ISIN-like code, scale 0) |
| Scale | Number of decimal places between the minor unit and the display unit |
| Account | A node in the chart with a type, one asset, and limit flags |
| Entry | Atomic, immutable set of two or more lines that balances per asset |
| Line | One debit or credit of a positive integer amount to one account |
| Posted book / pending book | The set of lines that have moved value / that only reserve it |
| Resolution | The commit or void entry that ends a pending entry's life. At most one per pending entry |
| Reversal | A posted entry that negates an earlier posted entry |
| Effective date | Business date of an entry (`date`, Asia/Kolkata calendar). Drives statements and period close |
| Close watermark | Latest closed business date of a ledger; entries must be dated after it |
| Idempotency key | Client-chosen token that makes a mutation safe to retry |
| External reference | Producer's own identifier for the business event (`system`, `id`); unique per ledger |
| Outbox | Table written in the same transaction as the entry; a relay publishes its rows as events |
| Break | A statement line or ledger line that reconciliation could not match |

## 4. Requirements

### Functional

| ID | Requirement |
|----|-------------|
| F1 | Create a ledger from a chart template; create accounts (batch) with type, asset and flags |
| F2 | Register assets per tenant with an immutable scale |
| F3 | Post an entry in one phase; create a pending entry; commit or void it |
| F4 | Reverse a posted entry with a caller-supplied effective date |
| F5 | Read balances: posted, pending, available; as of an effective date |
| F6 | Read an account statement between two dates with a running balance, cursor-paginated |
| F7 | Close a period by moving the ledger's close watermark forward |
| F8 | Emit an event for every committed entry and every period close |
| F9 | Import a CSV statement, run the matcher, list and resolve breaks |
| F10 | Verify: a command that checks every invariant in §9 against the database and exits non-zero on a violation |

### Non-functional

| Area | Requirement |
|------|-------------|
| Correctness | The invariants in §9 hold under concurrency, retries, process death and connection loss |
| Durability | A `2xx` response means the entry is committed with `synchronous_commit = on` |
| Consistency | Balance reads after a successful write reflect it (single primary, no caches) |
| Isolation | A tenant cannot read or reference another tenant's rows, even with a crafted identifier |
| Performance | Provisional targets in §14, to be replaced by measured baselines |
| Availability | Single instance; no target in MVP. Safe restart at any point is required |
| Security | Least-privilege database roles; no secrets or account identifiers in logs |
| Operability | One-command local run; structured logs; traces; three SLIs (§12) |
| Cost | Runs on a laptop inside the shared compose stack |

## 5. Architecture

```mermaid
flowchart TB
    C[Producer / client] -->|HTTP JSON + Idempotency-Key| API[api: routing, authn, problem+json, telemetry]
    API --> L[ledger: validation, balancing, flags, hashing]
    L --> ST[store: one transaction per mutation, sqlc queries]
    ST --> PG[(PostgreSQL 16<br/>RLS by tenant)]
    ST -->|same transaction| OB[(outbox)]
    OB --> R[M2 · relay: single active instance] -->|at-least-once| RP[[Redpanda<br/>ledger.entries.v1]]
    F[Statement file] --> IMP[M2 · recon: importer + bank profile] --> M[M2 · recon: matcher] --> BR[(breaks)]
    M -->|read ledger lines| ST
    V[verify command] -->|invariant queries| PG
```

| Component | Package | Responsibility | Must not |
|-----------|---------|----------------|----------|
| API | `internal/api` | HTTP, authentication, request decoding, error mapping, tracing | Contain ledger rules |
| Money | `internal/money` | `Amount{Minor int64, Asset}`, checked arithmetic, parsing at import boundaries | Use floats; wrap on overflow |
| Ledger | `internal/ledger` | Pure domain: entry construction, per-asset balance check, flag rules, content hash | Touch the database |
| Store | `internal/store` | Transactions, locking strategy, sqlc queries, tenant context | Decide business rules |
| Relay *(M2)* | `internal/relay` | Read unpublished outbox rows, publish, mark published | Transform payloads |
| Recon *(M2)* | `internal/recon` | Statement import, matching, breaks | Write entries except through the ledger package |
| Verify | `internal/verify`, run by `bahi verify` | Run the invariant queries of §9 | Mutate anything |
| Telemetry | `internal/telemetry` | Every metric and span, in one place (§12) | Take a tenant, an account or an amount as a label |

One binary with five sub-commands: `bahi serve`, `bahi verify`, `bahi purge` (deletes old idempotency keys, §7.1),
`bahi admin` (creates tenants and API keys) and
`bahi relay` *(M2; until then it prints "not implemented" and exits 1)*. The relay is a separate mode so
that it can run under a different database role (§11) and so that the API can scale without multiplying
relays.

**Concurrency strategy seam.** The store exposes one internal seam for the benchmark: how the balance rows
of the accounts in an entry are protected (lock first, version check, or serializable retry; ADR-0001). Every
other step of the write path is shared. This is deliberately *not* a storage-engine interface (see §15).

**Ports** *(M2)*. Bahi will have two outward ports: `EventPublisher` (Redpanda adapter; in-memory fake for unit tests) and
`StatementSource` (file upload in MVP). Neither knows about any simulator.

## 6. Data model

Sketch only. Column types and constraints here are the design; the migration files are the implementation.
All tables carry `tenant_id` and an RLS policy unless stated (ADR-0010).

### 6.1 Tenancy, assets, accounts

```sql
tenants        (id uuid pk, name text unique, created_at timestamptz)   -- no RLS: only `bahi admin` writes it

api_keys       (id uuid pk, tenant_id, key_hash bytea unique,           -- SHA-256(pepper || key); never the key
                scopes text[], label text, created_at, revoked_at)      -- no RLS: read before the tenant is known

ledgers        (id uuid pk, tenant_id, name text, created_at,
                closes bigint not null default 0,                       -- raised by every close (W5-04)
                unique (tenant_id, name), unique (tenant_id, id))

assets         (tenant_id, code text, kind text check (kind in ('currency','security')),
                scale smallint check (scale between 0 and 8), created_at,
                primary key (tenant_id, code))                          -- no UPDATE grant: scale is immutable

accounts       (id uuid pk, tenant_id, ledger_id, code text, name text, asset_code text,
                type text check (type in ('asset','liability','equity','income','expense')),
                flags int not null default 0 check (flags between 0 and 7), created_at,
                limit_debits  boolean generated always as ((flags & 1) <> 0) stored,
                limit_credits boolean generated always as ((flags & 2) <> 0) stored,
                unique (ledger_id, code), unique (tenant_id, id),
                unique (tenant_id, id, limit_debits, limit_credits),    -- target of the key from account_balances
                foreign key (tenant_id, ledger_id)  references ledgers (tenant_id, id),
                foreign key (tenant_id, asset_code) references assets  (tenant_id, code))

account_balances (account_id uuid pk, tenant_id,
                debits_posted  bigint not null default 0 check (debits_posted  >= 0),
                credits_posted bigint not null default 0 check (credits_posted >= 0),
                debits_pending bigint not null default 0 check (debits_pending >= 0),
                credits_pending bigint not null default 0 check (credits_pending >= 0),
                limit_debits  boolean not null,   -- copy of flag DEBITS_MUST_NOT_EXCEED_CREDITS
                limit_credits boolean not null,   -- copy of flag CREDITS_MUST_NOT_EXCEED_DEBITS
                closed boolean not null default false,
                version bigint not null default 0,
                foreign key (tenant_id, account_id, limit_debits, limit_credits)
                  references accounts (tenant_id, id, limit_debits, limit_credits),
                check (not limit_debits  or debits_posted  + debits_pending  <= credits_posted),
                check (not limit_credits or credits_posted + credits_pending <= debits_posted))
```

Points that matter:

- **Assets are tenant-scoped** (ADR-0008). A depository tenant registers instruments at run time; a business
  tenant only ever has `INR`. For `kind = 'currency'` the service checks the code and scale against an
  ISO 4217 table compiled into the binary, so `INR` cannot be registered with scale 3.
- **An account holds exactly one asset.** A line's asset is the account's asset; it is copied onto the line
  so the per-asset balance check never needs a join.
- **Static and mutable account state are split.** `accounts` is insert-only for the application role.
  `account_balances` is narrow, and it is the row that gets locked on every posting (ADR-0002). Besides it,
  the application may update only `ledgers.closes`, which lets a SERIALIZABLE posting notice a close
  (`docs/specs/W5-04-serializable-strategy.md`).
- **Flags are immutable** after creation: `DEBITS_MUST_NOT_EXCEED_CREDITS`, `CREDITS_MUST_NOT_EXCEED_DEBITS`,
  `SYSTEM_ONLY`. The two limit flags are copied to `account_balances` so that a `CHECK` constraint can
  enforce them, and a foreign key that includes them keeps the copies equal to the flags
  (migration 00006). The check counts pending amounts on the limited side, so a reservation cannot be overdrawn
  either. Closing an account is state (`closed`), not a flag.
- **Composite foreign keys include `tenant_id`.** Foreign-key checks run with the table owner's rights and
  ignore RLS. Without `tenant_id` in the key, tenant A could reference tenant B's account by guessing its id
  and the constraint would pass.

**Chart templates.** A template is a named list of accounts (code, name, type, asset, flags) stored as a
data file inside the repository and applied in the transaction that creates the ledger. MVP ships one,
`in-smb-trading`, taken from `docs/reference/from-accounting-product.md` §2, with every account in `INR`.
A template is applied once; there is no template versioning and no migration of existing ledgers.
Sub-ledger accounts (`1400:<party>`, `2100:<party>`) are ordinary accounts created on demand by the producer;
the colon is a naming convention, not a hierarchy.

### 6.2 Journal

```sql
entries        (id uuid pk, tenant_id, ledger_id,
                kind text check (kind in ('post','pending','commit','void')),
                effective_date date not null, description text,
                external_system text, external_id text,
                reverses_entry_id uuid, resolves_entry_id uuid,
                content_hash bytea not null, created_at timestamptz, created_by text,
                created_xid xid8 not null default pg_current_xact_id(),  -- lines are accepted only in this transaction
                unique (tenant_id, id))
-- unique (ledger_id, external_system, external_id) where external_id is not null
-- unique (tenant_id, resolves_entry_id) where resolves_entry_id is not null   => a pending entry is resolved at most once
-- unique (tenant_id, reverses_entry_id) where reverses_entry_id is not null   => an entry is reversed at most once

entry_lines    (tenant_id, entry_id, line_no int, account_id uuid, asset_code text,
                direction char(1) check (direction in ('D','C')),
                amount_minor bigint check (amount_minor > 0),
                book char(1) check (book in ('P','N')),      -- P = posted book, N = pending book
                effective_date date not null,                -- copied from the entry
                primary key (entry_id, line_no),
                foreign key (tenant_id, entry_id)   references entries  (tenant_id, id),
                foreign key (tenant_id, account_id) references accounts (tenant_id, id))
-- index (account_id, effective_date, entry_id, line_no) where book = 'P'   => statements, as-of balance

period_closes  (tenant_id, ledger_id, closed_through date, closed_at timestamptz, closed_by text,
                primary key (ledger_id, closed_through))    -- append-only; latest row is the watermark
```

How the four entry kinds use the two books (ADR-0005):

| Kind | Lines written | Effect on `account_balances` | Links |
|------|---------------|------------------------------|-------|
| `post` | Posted book | `*_posted += amount` | `reverses_entry_id` set when it is a reversal |
| `pending` | Pending book | `*_pending += amount` | none |
| `commit` | Posted book (copy of the pending lines, with the commit's own effective date) | `*_pending -= amount`, `*_posted += amount` | `resolves_entry_id` |
| `void` | None | `*_pending -= amount` | `resolves_entry_id` |

Consequences: the application role needs **no `UPDATE` or `DELETE` on `entries` or `entry_lines`**; "status"
is derived (a pending entry is open until a row with `resolves_entry_id` pointing at it exists); "exactly
once, never both" for commit and void is a unique index, not application logic; and the posted book is
self-contained, so statements and as-of balances read one kind of line.

`content_hash` is SHA-256 over a canonical serialisation of the entry and its lines, computed in the ledger
package before insert. `bahi verify` recomputes it. There is **no hash chain** across entries: a chain needs
a lock on the ledger tip for every insert and would serialise all postings in a ledger (§16).

### 6.3 Idempotency and outbox

```sql
idempotency_keys (tenant_id, key text, request_hash bytea not null,
                status text check (status in ('in_progress','completed')),
                lease_token uuid not null, lease_until timestamptz not null,
                response_status smallint, response_body jsonb, entry_id uuid, created_at timestamptz,
                primary key (tenant_id, key))

outbox         (seq bigint generated always as identity primary key,
                event_id uuid not null unique, tenant_id uuid not null,
                topic text, partition_key text, type text, subject text,
                traceparent text, payload jsonb not null,
                created_at timestamptz, published_at timestamptz)
-- index (seq) where published_at is null
-- No RLS. Application role: INSERT only. Relay role: SELECT, UPDATE (published_at), DELETE.
```

### 6.4 Reconciliation (v1, *M2*)

None of these tables exists yet.

```sql
bank_profiles    (id, tenant_id, name, column_map jsonb, date_format text, ...)
bank_statements  (id, tenant_id, ledger_id, bank_account_id, profile_id, file_sha256 bytea,
                  period_start date, period_end date, imported_at,
                  unique (bank_account_id, file_sha256))               -- re-import of the same file is a no-op
statement_lines  (id, tenant_id, statement_id, line_no, value_date date, direction char(1),
                  amount_minor bigint, narration text, bank_ref text, raw jsonb,
                  unique (statement_id, line_no))
matches          (id, tenant_id, statement_line_id uuid unique, entry_id uuid, line_no int,
                  rule text, matched_at, matched_by,
                  unique (entry_id, line_no))                          -- one ledger line, one statement line
breaks           (id, tenant_id, statement_line_id uuid null, entry_id uuid null, line_no int null,
                  reason text, status text check (status in ('open','resolved')), opened_at, resolved_at,
                  resolution text)
```

Reconciliation matches a statement line to **one posted ledger line on the bank account**, not to a whole
entry: an entry that pays a supplier has a creditor line and a bank line, and only the bank line appears on
the statement. Reconciliation tables are workflow state, not ledger records, so the application may update
them. Two deliberate modelling choices: matches are rows
with unique constraints instead of id arrays (an array cannot enforce "a statement line is in at most one
match"), and break age is computed at query time (a generated column cannot depend on the current date).

## 7. APIs and contracts

The OpenAPI document and the event schemas are the contract; this section fixes the semantics they must
express. Paths are under `/v1`.

| Method | Path | Purpose | Idempotency-Key |
|--------|------|---------|-----------------|
| POST | `/ledgers` | Create a ledger, optionally from a template | required |
| GET | `/ledgers/{id}` | Ledger with its close watermark | n/a |
| POST | `/assets` | Register an asset for the tenant | required |
| POST | `/accounts` | Create accounts (batch, all or nothing) | required |
| GET | `/accounts/{id}` | Account with its flags and whether it is closed | n/a |
| POST | `/entries` | Post an entry (`mode: post`) or create a pending one (`mode: pending`) | required |
| POST | `/entries/{id}/commit` | Commit a pending entry (body: `effective_date`) | required |
| POST | `/entries/{id}/void` | Void a pending entry | required |
| POST | `/entries/{id}/reverse` | Reverse a posted entry (body: `effective_date`, `description`) | required |
| GET | `/entries/{id}` | Entry with lines, derived status, links | n/a |
| GET | `/accounts/{id}/balance?as_of=` | Posted, pending, available | n/a |
| GET | `/accounts/{id}/statement?from=&to=&cursor=` | Posted lines with running balance | n/a |
| POST | `/ledgers/{id}/close` | Move the close watermark to `closed_through` | required |
| POST | `/recon/statements` | *(M2)* Upload a statement file | required |
| POST | `/recon/statements/{id}/match` | *(M2)* Run the matcher | required |
| GET | `/recon/breaks?status=open` | *(M2)* Breaks queue | n/a |
| POST | `/recon/breaks/{id}/resolve` | *(M2)* Manual match or write-off to suspense | required |

Conventions:

- **Money on the wire**: `{"amount_minor": "1180000", "asset": "INR"}` inside balances; lines carry
  `amount_minor` only, because the asset is the account's. Amounts are **base-10 integer strings** covering
  the full `int64` range: digits only, no leading zeros, no fraction or exponent, a leading `-` only on
  signed fields such as balances. A JSON number in an amount field is rejected (ADR-0008, Q15 decided
  2026-12-18).
- **Account addressing in lines**: by `account_id`, or by `account_code` within the entry's ledger
  (Q6). Producers think in codes; ids are stable across renames.
- **Tenant** comes from the authenticated principal, never from the body, path or a header set by the client.
- **Pagination**: opaque cursor, keyset on `(effective_date, entry_id, line_no)`. The statement cursor also
  carries the opening and running balances so that a page does not recompute from the start, and the account
  and dates it belongs to, so that using it for another statement is a `400` instead of a wrong balance.
- **Versioning**: `/v1` in the path. Additive changes only within a version (rules to be listed with the
  contract).

### 7.1 Idempotency (ADR-0003, option B)

Every mutating request carries `Idempotency-Key`, scoped to the tenant; without the header it is refused.

> **Gap in M1:** the replay described here covers entries (post, commit, void, reverse) and period closes, as invariant 6
> says. Creating an asset, a ledger or accounts does not store the key yet: a retry after a success answers
> `409 duplicate-code` instead of the first response. Nothing is created twice, because the names and codes are unique.

**Successes and business outcomes are
remembered**: a retry with the same key gets the same answer as the first attempt, including a `409` or
`422`. A client that wants to try again after a failure sends a new key.

The key goes through two transactions:

1. **Claim** (short, own transaction): insert the key row as `in_progress` with the request hash, a fresh
   `lease_token` and `lease_until = now() + 30 s`. If the key exists, lock it and decide: different hash →
   `409 idempotency-key-reused`; `completed` → replay; `in_progress` with a live lease →
   `409 idempotency-key-in-progress`; `in_progress` with an expired lease → take it over with a new token.
2. **Mutation**: the work, then `UPDATE idempotency_keys SET status = 'completed', response ... WHERE key = $k
   AND lease_token = $mine` **in the same transaction**. Zero rows means another attempt took the key over:
   roll everything back. On a business error the transaction rolls back to a savepoint taken after the tenant
   is set, stores the problem response on the key row the same way, and commits.

| Situation | Result |
|-----------|--------|
| First request succeeds, or fails with a business `409`/`422` | Outcome and key row commit together. Response stored |
| Retry, same key, same request, first attempt finished | Stored response with `Idempotent-Replayed: true`. No new entry |
| Same key, different request | `409 idempotency-key-reused` |
| Same key while the first attempt is still running | `409 idempotency-key-in-progress` at once; retry later with the same key |
| First attempt failed with `400`, `401` or `5xx`, or the process died | Nothing stored; the claim is released (or its lease expires) and a retry is evaluated afresh |
| A slow first attempt finishes after its lease was taken over | Its final `UPDATE` matches zero rows and it rolls back, so only one attempt can ever commit |
| Different key, same `external_ref` | `409 duplicate-external-ref`, pointing at the existing entry |

"Same request" means equal SHA-256 over method, route and the canonical re-serialisation of the *validated*
request, not the raw bytes. The stored response is the body as it was at creation; it does not track later
state. Keys are kept for 7 days, counted from the last claim, and then purged by `bahi purge`, which a scheduler
runs as `bahi_maint` (§11). The unique external reference is the second
line of defence after purge.

### 7.2 Time

- `effective_date` is a calendar `date` in the Asia/Kolkata business calendar. It is **required on every
  entry and supplied by the caller**. Bahi does not default it and does not derive it from a timestamp.
  (`Asia/Kolkata` is the canonical IANA name; `Asia/Calcutta` is an alias for the same zone.)
- `created_at` and every other timestamp is `timestamptz` in UTC, taken from the database clock.
- The two are unrelated by design. When the caller runs on a simulated clock, an entry created now may be
  dated weeks away in either direction. The only date rule Bahi enforces is: `effective_date` must be later
  than the ledger's close watermark (open question Q9 on a future-date guard).
- Bahi converts an instant to a business date in two places only: to refuse a close later than today
  (`close-in-future`), and for the default "today" shown by tooling and the demo. That conversion
  uses a named location loaded with embedded tzdata, never a fixed `+05:30` offset.

### 7.3 Errors

RFC 9457 `application/problem+json`. `type` is a stable identifier per problem, `urn:bahi:problem:<slug>`
(Q8), `title` is fixed per type, `detail` is human-readable and may change, extension members carry the
machine-readable specifics. Rule for status codes: **422** when the request can never succeed as written;
**409** when it conflicts with current state and might succeed later or with a different key.

| Type (slug) | Status | When | Extension members |
|-------------|--------|------|-------------------|
| `validation-failed` | 400 | Malformed JSON, missing field, wrong type, non-integer amount | `errors[]` (pointer, reason) |
| `idempotency-key-missing` | 400 | Mutation without the header | |
| `unauthenticated` | 401 | No or invalid credentials | |
| `forbidden` | 403 | Principal lacks the scope of the operation, or `ledger:system` for a `SYSTEM_ONLY` account (`docs/specs/M2-13-system-only.md`) | `account_id`, `line_no` (`SYSTEM_ONLY` only) |
| `not-found` | 404 | Unknown id, **or an id that belongs to another tenant** | |
| `unbalanced-entry` | 422 | Debits and credits differ for an asset | `asset`, `debits_minor`, `credits_minor` |
| `invalid-entry` | 422 | Fewer than two lines, too many lines, amounts that take a sum or an account total past `int64` | |
| `unknown-account` | 422 | Line refers to an account that does not exist in the ledger, or that is in another ledger | `line_no` |
| `not-pending` | 422 | Commit or void of an entry that is not of kind `pending` | |
| `not-reversible` | 422 | Reverse of a pending, void or reversal entry | |
| `idempotency-key-reused` | 409 | Same key, different request | |
| `idempotency-key-in-progress` | 409 | Same key while the first attempt is still running | |
| `duplicate-external-ref` | 409 | External reference already used in this ledger | `entry_id` |
| `limit-exceeded` | 409 | A limit flag would be violated | `account_id`, `line_no` |
| `account-closed` | 409 | Line touches a closed account | `account_id` |
| `period-closed` | 409 | `effective_date` is on or before the watermark | `closed_through` |
| `already-resolved` | 409 | Pending entry was already committed or voided | `resolved_by` |
| `already-reversed` | 409 | Entry already has a reversal | `reversed_by` |
| `duplicate-code` | 409 | Account code already used in this ledger, or asset code or ledger name already used by this tenant | |
| `close-not-forward` | 422 | `closed_through` is on or before the current watermark | `closed_through` |
| `close-in-future` | 409 | `closed_through` is later than today in Asia/Kolkata | `today` |
| `retry-exhausted` | 503 | A lock wait timed out, or the serializable strategy gave up after its last attempt; safe to retry with the same key | `Retry-After` header |
| `internal` | 500 | Anything else. No internals in the body; trace id in `instance` | |

### 7.4 Events (ADR-0004)

CloudEvents 1.0 JSON, one topic `ledger.entries.v1`, partition key = `ledger_id`.

| Type | Emitted when | Data (summary) |
|------|--------------|----------------|
| `ledger.entry.posted.v1` | A `post` or `commit` entry commits | entry header, lines (account id and code, asset, direction, amount), `reverses_entry_id`, `resolves_entry_id`, per-account balance `version` after the entry |
| `ledger.entry.pending.v1` | A `pending` entry commits | same shape, pending lines |
| `ledger.entry.voided.v1` | A `void` entry commits | entry header, `resolves_entry_id`, per-account `version` |
| `ledger.period.closed.v1` | The watermark moves | `ledger_id`, `closed_through`, `previous_closed_through`, `closed_at` |

Delivery is at-least-once; consumers dedupe on the event `id`. **Ordering guarantee:** events that touch the
same account are published in the order their transactions committed. Events for unrelated accounts may
interleave in any order. The per-account `version` lets a consumer detect a gap or a reordering without
calling back. Why this holds, and when it stops holding, is in §8.4.

## 8. Key flows

### 8.1 Post an entry (default strategy)

```mermaid
sequenceDiagram
    participant C as Client
    participant A as API
    participant S as Store (READ COMMITTED)
    participant D as PostgreSQL
    C->>A: POST /v1/entries + Idempotency-Key
    A->>A: authenticate, decode, validate, hash the request
    A->>S: PostEntry(tenant, input, key, request hash)
    S->>D: claim transaction: key in_progress with a lease, COMMIT
    S->>D: BEGIN, set app.tenant_id (transaction-local), SAVEPOINT
    S->>D: shared lock on the ledger, check external reference, read close watermark
    S->>D: resolve accounts, SELECT account_balances FOR NO KEY UPDATE, ordered by account id
    S->>S: build Entry (balance per asset, hash), check closed and limits against locked rows
    S->>D: INSERT entry + lines, UPDATE balances (version + 1)
    S->>D: INSERT outbox row
    S->>D: UPDATE idempotency key with response, if the lease is still ours
    S->>D: COMMIT (deferred balance trigger fires here)
    S-->>A: stored response
    A-->>C: 201 + entry
```

Order matters in three places. The claim comes first so that a duplicate is answered before doing any work.
Balance rows are locked in ascending account id so that two entries sharing accounts cannot deadlock. The
outbox insert comes after the balance rows are locked (§8.4). On a business error the work is rolled back to
the savepoint and the problem is stored on the key instead. The full list of steps is
`docs/specs/W3-01-posting-steps.md`.

### 8.2 Duplicate and concurrent duplicate

```mermaid
sequenceDiagram
    participant C1 as Client (attempt 1)
    participant C2 as Client (retry, same key)
    participant D as PostgreSQL
    C1->>D: claim key K, COMMIT
    C2->>D: claim key K
    Note over C2,D: in progress, lease still running
    D-->>C2: 409 idempotency-key-in-progress, at once
    alt attempt 1 commits
        C1->>D: entry and response, COMMIT
        C2->>D: claim key K
        D-->>C2: replay if the hash matches, else 409 idempotency-key-reused
    else attempt 1 fails or its process dies
        Note over D: the claim is released, or its lease runs out
        C2->>D: claim key K
        Note over C2: takes the key over and proceeds as the first request
    end
```

### 8.3 Failure in the middle

| Crash or fault point | State afterwards | What the client does | Outcome |
|----------------------|------------------|----------------------|---------|
| Before `COMMIT` reaches the server (process killed, connection cut) | Transaction rolled back; no entry, no outbox row; the key is only claimed until its lease runs out | Retries with the same key | Executes once |
| After `COMMIT` succeeded, before the response reached the client | Entry, key and outbox row all committed | Retries with the same key | Replay of the stored response |
| `COMMIT` outcome unknown to the service (timeout on the commit itself) | Either of the two above | Service returns 5xx; client retries with the same key | One of the two above; never two entries |
| Relay dies after publishing, before marking `published_at` | Row still unpublished | Relay republishes on restart | Duplicate event with the same `id`; consumers dedupe |
| Relay marks published but the broker lost the message | Cannot happen if the relay marks only after the broker acknowledges with `acks=all` | | |

### 8.4 Outbox relay and ordering

The relay is M2. The rule for the write path below, outbox insert after the balance locks, already holds and is tested.

The relay holds a session advisory lock so that only one instance is active. In a loop it reads a batch of
rows `where published_at is null order by seq`, publishes them in that order with an idempotent producer,
waits for acknowledgement, then sets `published_at`. It keeps no high-water mark: a sequence value is
assigned at insert, not at commit, so "everything above the last `seq` I saw" can skip a row whose
transaction commits late.

Per-account order follows from the write path, not from the relay: a transaction inserts its outbox row
only while it holds the row locks of every balance it touches. If two transactions share an account, the
one that locked it first also drew its `seq` first and committed first. So when the relay sees the later
row, the earlier one is already visible. This argument needs (a) the outbox insert to follow the balance
writes in every strategy, and (b) a single active relay publishing in `seq` order. Parallel relay workers
would break it; that is the documented scaling limit of this design.

### 8.5 Two-phase, reversal, period close

- **Commit / void.** Take the shared ledger lock, answer `already-resolved` if an entry resolves it already,
  and for a commit check its own date against the watermark. Lock the pending entry's accounts in the same
  order as a posting, check again that no entry resolves it, then insert the `commit` or `void` entry and move the totals. Two racing resolutions
  serialise on the balance locks; the loser finds the resolution and gets `already-resolved`. The unique index
  on `resolves_entry_id` is the backstop if the check is ever wrong. Limits are not re-checked on commit:
  the amount was already counted when it was reserved.
- **Reverse.** Take the shared ledger lock, answer `already-reversed` if the entry has a reversal, and check
  the reversal's own date against the watermark. Lock the entry's accounts in the same order as a posting,
  check again that no entry reverses it, then post an entry with each line's direction flipped and
  `reverses_entry_id` set. The unique index on `reverses_entry_id` is the backstop. The reversal obeys limit
  flags like any other entry (open question Q4).
- **Close.** Take the ledger lock exclusively, then read the watermark and the clock. Check `closed_through` is
  later than the current watermark and not later than today in Asia/Kolkata, insert a `period_closes` row and an
  outbox event. Postings take the same lock in shared mode, so a close waits for in-flight postings and every later posting sees the new watermark (ADR-0011). Open pending
  entries do not block a close: they are reservations, not book entries, and their commit must be dated in
  an open period.

## 9. Correctness

The wording of all 14 invariants was approved by the owner on 2026-12-23 (open question Q2). Invariants 1 to 9
are the project's founding list; 10 to 14 were added by this design. Changes go through a new PR that the
owner approves.

Each invariant is enforced in up to three layers: the domain code refuses to build the bad state, the
database refuses to store it, and a test or the `verify` command would detect it if both failed.

| # | Invariant | Domain code | Database | Detected by | Note |
|---|-----------|-------------|----------|-------------|------|
| 1 | **Balanced entries.** In every post, pending and commit entry, debits equal credits for each asset, and are greater than zero. Every line uses an account of the entry's own ledger. A void has no lines. | `Entry` cannot be constructed unbalanced | Deferred constraint trigger on `entries` sums the entry's lines per asset at commit | Property test; `verify` | Entries that balance only across ledgers are possible in the schema: no foreign key ties a line's account to the entry's ledger, only the code and `verify` do |
| 2 | **Balanced ledger.** In each ledger, for each asset, posted debits over all accounts equal posted credits. The same holds for pending totals. | Follows from 1 and 3 | None directly | `verify`; after every benchmark run | Follows from 1 and 3. Stated per asset: summing paise and share units together is meaningless |
| 3 | **No drift.** An account's posted totals equal the sum of its lines in post and commit entries. Its pending totals equal the sum of its lines in pending entries that are not yet committed or voided. | Totals move only in the transaction that writes the lines | Same transaction; relative `UPDATE` | `verify` drift query; property test model | |
| 4 | **Limits.** On an account whose debits are limited, posted plus pending debits never exceed posted credits. The mirror rule holds for limited credits. This applies to current totals, not to balances as of a past date. | Checked against locked rows before writing | `CHECK` constraints on `account_balances` | Concurrency test on one hot limited account | The `CHECK` makes this hold even under a strategy with a wrong lock |
| 5 | **One resolution.** A pending entry is committed or voided at most once, never both. A commit has exactly the pending entry's lines, and a void has its date. | Checked under lock | Unique index on `resolves_entry_id` | Racing commit/void test; `verify` | "Exactly once" is not enforceable without expiry; open pending entries are legal |
| 6 | **Idempotency.** For entry and close requests, within a tenant and while the key is kept (7 days), a key creates at most one entry or close. The same key with the same request returns the first decided answer, whether success or a 409/422 business refusal. The same key with a different request is refused. | Request hash comparison | Primary key `(tenant_id, key)`, written in the mutation's transaction | Concurrent same-key test; fault test of §8.3; `verify` | ADR-0003 option B: refusals are remembered too. `verify` sees only part of this; the tests are the proof |
| 7 | **Closed periods.** No post, pending, commit or reversal has an effective date on or before the close watermark in force when it committed. A void is exempt, because it keeps its pending entry's date and changes no posted figure. | Checked under the ledger lock | Shared/exclusive ledger lock orders posting against close | Racing post/close test; `verify` compares each entry's `created_at` with the close log | Both timestamps are read from the wall clock after the ledger lock is held. The `verify` comparison is necessary, not sufficient; the racing test is the proof. Voids: decision T6 in the W3-01 spec |
| 8 | **Immutable journal.** A committed entry and its lines are never changed or deleted. | No update path exists in the code | No `UPDATE`/`DELETE` grant; `content_hash` | `verify` recomputes every hash; privilege test | |
| 9 | **Reconciliation (M2).** A statement line is in at most one match, and matched amounts agree exactly. | Matcher | Unique constraints on `matches` | Property test over random statements | Zero tolerance in v1 |
| 10 | **Tenant isolation.** A request for one tenant can never read, change or reference another tenant's data. | Tenant from principal only | RLS with `FORCE`, composite foreign keys | Cross-tenant attack suite | |
| 11 | **Totals.** No account total is ever negative, and posted totals never decrease. | Checked arithmetic, no wraparound | `CHECK (>= 0)`; bigint overflow raises an error | Property test; `verify` | Lets a consumer treat `version` and totals as monotonic. `verify` checks only the first half |
| 12 | **Events.** Every entry and every close commits together with exactly one outbox event, and no event exists without its entry or close. A published event may be deleted after 7 days. | Same transaction | Same transaction | `verify` anti-join | The cleanup arrives with the relay in M2 (ADR-0004). Until then `verify` expects every event to be there |
| 13 | **Fixed scale.** An asset's scale never changes after it is created. | No update path | No `UPDATE` grant on `assets` | Privilege test | |
| 14 | **One reversal.** A post or commit entry is reversed at most once, by an entry with the same lines and every direction flipped. A reversal cannot itself be reversed. | Checked under lock; `Reverse` builds the lines | Unique index on `reverses_entry_id` | Racing reversal test; `verify` | ADR-0005 and rules X1 to X3 of the W2-05 spec |

`bahi verify` runs one check for each of the invariants 1 to 8, 11, 12 and 14 and prints the violating rows.
It sees only the current data, so 9, 10 and 13 rest on the other layers. It runs in CI after the concurrency
and fault tests and after every benchmark run; a benchmark result without a clean `verify` is not a result.

## 10. Failure modes

| Failure | Detection | Impact | Mitigation |
|---------|-----------|--------|------------|
| Process killed mid-transaction | Connection reset; Postgres rolls back | None on data | Client retries with the same key (§8.3) |
| Response lost after commit | Client timeout | Client does not know the outcome | Retry replays the stored response |
| Deadlock between two postings | Postgres error 40P01 | One transaction aborted | Ordered locking prevents it. It is counted under every strategy. Lock first does not retry it, because it means the ordering has a hole: the request gets a `500` and nothing is stored. Serializable retries it like any conflict |
| Serialization failure (serializable strategy) | 40001, from a statement or from `COMMIT` | Retry cost | At most 10 attempts with a random wait, then `503 retry-exhausted` (spec W5-04) |
| Lock wait on a hot account | `lock_timeout`; p99 latency | Latency, then timeouts | `lock_timeout` set per transaction; surface as 503, never hang |
| Pool exhaustion | Metrics: connections in use, time to get one | Requests queue for a connection | Bounded pool. There is no acquire timeout in M1, so a request waits until a connection is free or its client leaves |
| Tenant context not set on a connection | Policy evaluates to no rows or an error | Request fails closed | Tenant set with a transaction-local setting inside the one helper that opens transactions; a test asserts a bare connection sees nothing |
| Unbalanced entry reaches the database (domain bug) | Deferred trigger raises at commit | Request fails, nothing stored | Fix the bug; the trigger is the reason it is not an incident |
| Balance drift | `verify` invariant 3 | Wrong balances | Should be impossible; if seen, stop writes to the ledger and rebuild totals from lines (the journal is the truth) |
| Broker down *(M2)* | Outbox lag SLI | Events delayed; ledger unaffected | Relay retries with backoff; outbox grows; alert on age of oldest unpublished row |
| Duplicate event *(M2)* | Consumer sees a known `id` | None if consumers dedupe | Contract states at-least-once |
| Poison outbox row (publish always fails) *(M2)* | Same row at the head for N attempts | Blocks every later event | Stop and alert. Skipping would break ordering; a dead-letter path is future work |
| Idempotency keys purged, client retries very late | Key not found | Possible duplicate | Unique `external_ref` rejects it for producers that send one |
| Same statement uploaded twice *(M2)* | Unique `(bank_account_id, file_sha256)` | None | Second upload returns the first import |
| Period closed while a posting is in flight | Ledger lock | Close waits | By design (§8.5) |
| Clock skew between app instances | n/a | Entry ids not strictly time-ordered across instances | Nothing depends on id order for correctness (ADR-0009) |
| Disk full / Postgres down | Health check | Full outage | Out of scope for MVP beyond failing cleanly |

## 11. Security and threat model

**Assets to protect:** integrity of the journal and balances; isolation between tenants; the audit trail.
Data is synthetic, so confidentiality matters as a *property to demonstrate*, not because the data is real.

**Actors:** a tenant's API client; a different tenant's API client; the relay; the operator running
migrations; an attacker with a stolen API credential; a bug in Bahi itself.

### Database roles

| Role | Used by | Privileges | RLS |
|------|---------|------------|-----|
| `bahi_owner` | Migrations only | Owns all objects | Tables use `FORCE ROW LEVEL SECURITY`, so even the owner is filtered |
| `bahi_app` | `bahi serve` | `SELECT, INSERT` on ledger tables; `UPDATE` only on `account_balances` and the column `ledgers.closes`; `INSERT` on `outbox`; `SELECT, INSERT, UPDATE` on `idempotency_keys`; `SELECT` on `tenants` and `api_keys`. *(M2)* the recon tables | Subject to RLS |
| `bahi_relay` | `bahi relay` *(M2)* | `SELECT, UPDATE (published_at), DELETE` on `outbox`; nothing else | `outbox` has no RLS |
| `bahi_maint` | `bahi purge` | `SELECT, DELETE` on `idempotency_keys`; nothing else | `BYPASSRLS`, which is safe only because the grant is one table |
| `bahi_verify` | `bahi verify` | `SELECT` everywhere | `BYPASSRLS`; read-only |

The policy on every tenant table is `tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid`.
With the setting absent or empty the comparison is null and no row is visible. The setting is applied with
`set_config(..., true)` (transaction-local) so a pooled connection cannot carry one request's tenant into
the next.

### Top threats

| # | Threat (STRIDE) | Mitigation | Verified by |
|---|-----------------|------------|-------------|
| T1 | Tenant A reads or posts to tenant B's accounts by guessing ids (information disclosure, tampering) | RLS on every table; composite foreign keys; `404` for foreign ids; every unique constraint includes the tenant or ledger so a conflict cannot reveal another tenant's data | Cross-tenant attack suite against real Postgres |
| T2 | A stolen or buggy application credential rewrites history (tampering, repudiation) | No `UPDATE`/`DELETE` on journal tables for `bahi_app`; content hash; `created_by` on every entry | Privilege tests run as `bahi_app` |
| T3 | Replay or duplicate submission moves money twice (tampering) | Idempotency keys; unique external reference | §8.2, §8.3 tests |
| T4 | Client supplies the tenant (spoofing, elevation) | Tenant only from the authenticated principal | API test: tenant fields in the body are rejected as unknown fields |
| T5 | SQL injection through account codes, narration, statement files | sqlc with bound parameters only; no dynamic SQL; *(M2)* the statement parser treats every cell as data | `gosec` in `make lint`; *(M2)* fuzz the CSV importer |
| T6 | Resource exhaustion with huge entries or statement files (denial of service) | Caps: lines per entry, batch size, body size, *(M2)* file size; `statement_timeout` and `lock_timeout` | Limit tests |
| T7 | Leaking identifiers or narration into logs and traces | Structured logging with an allow-list of fields; narration and external ids never logged | Log test on the request path |

**Authentication** (Q5) is a small `Authenticator` interface that yields `{tenant_id, subject, scopes}`. M1 implements
it with hashed static API keys, which `bahi admin` creates and revokes; OIDC JWT validation can follow behind the same
interface. Scopes: `ledger:read`, `ledger:write` and `ledger:close`. `ledger:system` is needed as well
as `ledger:write` to move a `SYSTEM_ONLY` account (`docs/specs/M2-13-system-only.md`). `recon:write` arrives with M2.

**Secrets:** database URLs and API key pepper from the environment; `.env` is ignored by git;
`.env.example` documents the names.

## 12. Observability

| SLI | Definition | Why this one |
|-----|------------|--------------|
| Post latency | p99 of `POST /v1/entries` server time, successful requests | The headline path |
| Write error rate | 5xx share of mutating requests (503 `retry-exhausted` counted separately) | Separates "broken" from "contended" |
| Outbox lag *(M2)* | Age of the oldest row with `published_at is null` | The only signal that consumers are falling behind |
| Open break age *(M2)* | Age of the oldest open break | Old breaks are the business risk reconciliation exists to expose |

No SLO targets in MVP. The SLIs that M1 can measure are on one dashboard (`make dashboard`). The names of all metrics and
spans are in `internal/telemetry/telemetry.go`.

- **Traces:** one span per request, child spans for the transaction and for lock acquisition (lock wait time
  as an attribute). `traceparent` is stored on the outbox row and is to be sent as an event header *(M2)*, so that a trace
  continues into consumers.
- **Metrics:** request duration histogram by route and status; transaction retries by strategy and reason
  (deadlock, serialization), retries exhausted and deadlocks; lock wait histogram; pool in-use and acquire wait;
  idempotent replays. *(M2)* outbox unpublished count and lag. `bahi verify` reports violations through its output and
  exit code, not as a metric.
- **Logs:** `log/slog` JSON. One line per request with method, route, status, duration, request id, trace id and
  tenant id. Never amounts with account identifiers together, never narration, never external ids.

## 13. Testing strategy

| Layer | What it proves | How | Runs |
|-------|----------------|-----|------|
| Unit | Money parsing and checked arithmetic; entry construction; flag rules; hash canonicalisation; *(M2)* matching rules | Table-driven `go test`; vectors listed in `docs/reference/from-accounting-product.md` §5 | Every push |
| Property (pure) | Any generated entry either fails construction or balances per asset; an entry followed by its reversal leaves every account's net balance unchanged | `rapid` over the domain package, no database | Every push |
| Property (stateful) | Invariants 1 to 8, 11, 12 and 14 after any sequence of create account, post, pending, commit, void, reverse, close, retry-with-same-key | `rapid` state machine against real Postgres with an in-memory reference model; after each step compare balances with the model, at the end run `verify` | Every push, small budget; nightly, large budget |
| Integration | Each endpoint's success and every problem type in §7.3; pagination; as-of balances | Testcontainers Postgres, real HTTP handler | Every push |
| Tenancy | Invariant 10: read, write, foreign key and unique-conflict attacks from tenant A against tenant B; bare connection sees nothing; privileges of each role | Testcontainers, connecting as the real roles | Every push |
| Concurrency | Invariants under 64 to 256 goroutines: one hot limited account; many uniform accounts; racing commit/void; racing post/close; same key from N clients | Go test with `-race`, then `verify` | Every push (short), nightly (long) |
| Fault | §8.3 rows 1 to 3; the relay rows follow with the relay in M2 | Two test hooks in the store: terminate the transaction's backend before `COMMIT` (`pg_terminate_backend`), and close the client's connection after it | Every push; nightly, 20 times |
| Golden *(M2)* | CSV importer per bank profile | Fixture files, synthetic | Every push |
| End to end | `make demo`: create tenant and ledger, post three months of synthetic activity, reserve, reverse, close a month, run `verify`. *(M2)* import a statement and show breaks | Script | Every push |

Decisions inside the strategy:

- **One Postgres container per test package, one fresh tenant per test.** RLS gives the isolation, which
  means the tenancy mechanism is exercised by every test, and tests can run in parallel.
- **The reference model is the oracle.** It is a few dozen lines: a map of account to four totals plus the
  rules of §6.2. If the model and the database disagree, one of them is wrong, and finding out which is the
  point.
- **The deliberate race.** A build-tagged strategy that reads the balance, checks the limit and writes
  without locking exists only in tests. The hot-account concurrency test must fail against it (with the
  `CHECK` constraints dropped for that run) and pass against the real strategies. This proves the test can
  see the bug it is meant to catch.
- **Fault tests are two tests, not a framework.** Kill-before-commit and lose-response-after-commit cover
  the claim in §1. More is future work.
- **Budget:** push CI under five minutes. Anything longer goes to the nightly workflow.

Coverage target: 85% on `internal/money` and `internal/ledger`. No target on glue.

## 14. Performance plan

### Workloads

| ID | Description | In MVP benchmark |
|----|-------------|------------------|
| W1 | Uniform: 10,000 accounts, random two-line entries | Yes |
| W2 | Hot account: 90% of entries credit one account | Yes |
| W3 | Multi-leg: four-line entries (purchase with two tax lines) | If time allows |
| W4 | Batch: 100 entries per request | **No.** Needs a batch endpoint that is not in the API (§16) |

Matrix: {lock-first, serializable} × {W1, W2} × {1, 16, 64 clients}, three runs each, in M1: 36 runs.
Adding the optimistic strategy in M2 makes it 54; at about two minutes each either fits in an evening. The full planned matrix (four engines,
four workloads, four concurrency levels, three runs each) is 192 runs and is not an MVP deliverable.

### Method

| Concern | Choice |
|---------|--------|
| Load model | Open loop (constant arrival rate) for latency at fixed load, so slow responses do not hide queueing (coordinated omission). Closed loop only to find the saturation point |
| Tool | k6 only. A custom Go generator is added only if k6 itself becomes the bottleneck |
| Warm-up | 30 s discarded before each measured run |
| Runs | Three per cell; report median and min-max |
| Reported | Throughput, p50/p99/p99.9, retry and abort rate by reason, lock wait, CPU of service and Postgres |
| Environment | Machine, OS, WSL2 and Docker versions, Postgres settings (`synchronous_commit`, `shared_buffers`, `max_connections`), pool size, where the load generator ran |
| Correctness gate | `bahi verify` after every run; a failing run is reported as failing, not dropped |
| Raw data | Committed under `docs/benchmarks/<date>-<name>/` with the scripts |

### Provisional targets (hypotheses to test, not results)

No number in this section has been measured. They are sanity floors chosen so that a miss is informative.
The owner replaces them with baselines after the first run and writes the conclusions.

| Workload | Provisional target | Reasoning |
|----------|--------------------|-----------|
| W1, 64 clients, lock-first | ≥ 1,000 entries/s with p99 ≤ 50 ms | Each entry is one short transaction with one durable commit; uniform accounts rarely collide, so group commit should help |
| W2, any strategy | No throughput target. Expect roughly the single-writer rate regardless of client count | The hot row's lock is held until commit returns, so entries on that account are strictly serial and cannot share a WAL flush. Upper bound ≈ 1 / (time the lock is held), dominated by the commit flush |
| W2, optimistic and serializable | Retry rate reported; expected to be high | Every concurrent writer on the hot row conflicts |
| All | Zero invariant violations | The only target that is not provisional |

### Threats to validity (known in advance)

- Docker Desktop on WSL2 does not behave like a server disk; `fsync` cost is whatever the virtual disk gives.
  Results compare strategies **on this machine**; they are not capacity claims.
- Load generator, service and database share one laptop and compete for CPU.
- Synthetic workload; W2's 90% skew is a choice, not an observation.
- The deferred balance trigger and `CHECK` constraints cost something on every entry. Measure with and
  without once, publish both, keep them on.

## 15. Alternatives considered

Details, options and evidence live in the ADRs (`docs/adr/`). All are **Accepted** (2026-12-18) except the two reserved numbers.

| ADR | Decision area | Decision | Main alternative rejected |
|-----|---------------|--------------------|-------------------------------------------|
| 0001 | Concurrency and isolation | READ COMMITTED with balance rows locked in account-id order; serializable behind a switch for the benchmark, optimistic in M2 | SERIALIZABLE everywhere |
| 0002 | Balance storage | Materialised totals in a narrow `account_balances` row, updated in the posting transaction | Compute from lines on read |
| 0003 | Idempotency | Two-step key with an in-progress state and a lease; successes and business refusals (`409`, `422`) are remembered | Key row written in the mutation's transaction, remembering only successes |
| 0004 | Event publication | Outbox table with a single polling relay | Change data capture |
| 0005 | Immutability and two-phase state | Insert-only journal; commit and void are entries; status is derived | `status` column updated in place |
| 0006 | *(reserved)* TigerBeetle engine | Not drafted; stretch | |
| 0007 | *(reserved)* Reconciliation matching model | Not drafted; §6.4 and the rule cascade are enough to start | |
| 0008 | Money and assets | `int64` minor units, tenant-scoped asset registry, immutable scale | Arbitrary-precision decimals |
| 0009 | Identifiers and ordering | UUIDv7 generated in the service; a bigint sequence only on the outbox | Database-generated ids; client-supplied ids |
| 0010 | Tenancy | Shared schema, RLS on `tenant_id`, transaction-local setting, composite foreign keys | Schema or database per tenant |
| 0011 | Period close and effective dating | Forward-only watermark with an append-only close log; advisory lock orders close against posting | Period rows with open/closed status |

**No storage-engine interface in MVP.** The original sketch put an `Engine` interface between the service
and Postgres so that TigerBeetle could slot in later. This design does not, for two reasons. An interface
designed before its second implementation exists encodes guesses. And the second implementation cannot
hold what this design stores: external references, descriptions, effective dates, the close log and the
outbox would stay in Postgres, which turns "swap the engine" into "keep two stores consistent". That
problem deserves its own ADR (0006) when the stretch work starts, with this design as the baseline it is
compared against.

## 16. Limitations and future work

| Limitation | Consequence | What a team with six more months would do |
|------------|-------------|-------------------------------------------|
| Single Postgres primary | No failover; one machine's write capacity | Synchronous standby, then partition `entry_lines` by ledger or month |
| A hot account is strictly serial | Throughput on one account is bounded by commit latency (§14) | For accounts with no limit flag (fee and settlement sinks), append balance deltas without locking and fold them periodically; batch many entries per commit; or split the account into shards |
| One active relay, one topic keyed by ledger | Event throughput is one publisher's; one large ledger is one partition | Key by account with per-account events; multiple relays partitioned by tenant |
| A poison event blocks the outbox | Events stall until an operator acts | Dead-letter path that preserves per-account order |
| No batch posting endpoint | W4 not measured; bulk producers pay one round trip per entry | `POST /v1/entries:batch` with per-item results |
| No pending expiry, no partial commit | Callers must void; a capture for less than the reservation needs void plus post | Timeouts with a sweeper; partial commit that releases the remainder |
| No hash chain | A privileged database user could rewrite a row *and* its hash | Per-ledger chain or periodic Merkle root published outside the database |
| As-of balance reads lines | Cost grows with the number of lines after the date | Snapshot totals at each period close and read forward from the snapshot |
| Creating assets, ledgers and accounts does not replay by key (§7.1) | A retry after a success answers `409 duplicate-code` | Store the key for these requests too |
| Nothing in Bahi schedules `bahi purge` | Until an operator schedules it, the key table grows and keys are remembered longer than 7 days | Run it from cron or a platform scheduler |
| Outbox rows are written but not published | No consumer sees an event until the relay exists *(M2)* | The relay of §8.4 |
| The chart template marks no account `SYSTEM_ONLY` | In a ledger made from it, any key with `ledger:write` can post to the tax and stock accounts, and flags cannot change later | Set the flag in the template |
| All tenants share one database (ADR-0010) | No performance isolation; a database superuser sees every tenant | Separate databases for tenants that need it |
| Effective date is not checked against any clock | A producer bug can date entries years away | Optional guard against a configured business clock |
| Reconciliation is one-to-one, exact amount, CSV only | Split and combined payments become breaks | Many-to-many matching, scored narration matching, MT940 and camt.053 |
| Authentication is static keys | Rotation is by hand (create a key, revoke the old one); no user identity | OIDC with scopes |
| Tenants are created by an operator command | No self-service | Admin API |

## 17. Open questions for the owner

| # | Question | Proposal | Blocks |
|---|----------|----------|--------|
| Q1 | Goals G1 to G10 are more than a five-week part-time MVP in a language being learned alongside. Split? | **Decided 2026-11-16: split** (see §2, Milestones) | Backlog |
| Q2 | Accept the tighter wording of invariants 2, 5, 6 and the proposed invariants 10 to 13 (§9)? | **Decided 2026-12-23:** the owner approved the wording of invariants 1 to 14 as it now stands in §9 | Tests, write-up |
| Q3 | Where does the contract live: `bahi/api/` or the platform repo's `contracts/`? Two editable copies will drift | **Decided 2026-12-18:** source in the platform repo, vendored read-only into `bahi/api/` at a pinned version and checked in CI. Done in M2-06: `api/PIN` names the version. It is a commit while the contract is a draft, and a tag once `1.0.0` is released | Contracts |
| Q4 | Must a reversal obey limit flags? If yes, reversing a deposit that was already spent fails | **Built as proposed (W4-01).** Yes in MVP (fail with `limit-exceeded`); revisit when the simulated bank needs forced reversals | Reversal issue |
| Q5 | MVP authentication and tenant provisioning | **Decided 2026-12-18:** static hashed API keys behind an `Authenticator` interface; tenants and keys created by an operator command; OIDC later. Unblocks W2-01 | Week 1 |
| Q6 | May entry lines address accounts by code as well as id? | **Decided 2026-12-18:** yes, exactly one of `account_id` or `account_code` per line | Contracts |
| Q7 | Entries only, or also a `/transfers` convenience resource for two-line entries? | **Decided 2026-12-18:** entries only. One write path to test | Contracts |
| Q8 | Problem `type` URI scheme. Changing it later is a breaking change | **Decided 2026-12-18:** `urn:bahi:problem:<slug>` (no domain yet, D14 open) | Contracts |
| Q9 | Guard against far-future or far-past effective dates? | **Built as proposed.** None in MVP (callers may run on a simulated clock); document it | Posting issue |
| Q10 | Idempotency key format and retention; status for key reuse | **Decided 2026-12-18:** opaque string up to 255 characters (UUID recommended); 7 days; `409` | Contracts |
| Q11 | Account codes: the platform's example request uses codes (`5100-purchases`, `2310-input-cgst`) that disagree with the chart in `docs/reference/` | **Built as proposed (W2-03).** The reference chart wins; fix the example when the contract is written | Template issue |
| Q12 | `SYSTEM_ONLY` in MVP? It needs scopes to mean anything | **Built as proposed.** Flag bit reserved in M1 (W2-03), enforced by the scope `ledger:system` in M2-13 | Week 1 |
| Q13 | Event partition key. An entry touches several accounts, so "key by account" cannot apply to entry events | **Decided 2026-12-18:** key by ledger, with the per-account ordering guarantee of §8.4 | Contracts |
| Q14 | Cap on lines per entry and accounts per batch | **Built as proposed (W2-03, W2-05).** 500 lines; 1,000 accounts | Contracts |
| Q15 | Amounts on the wire: JSON number, JSON string, or number with a documented bound (ADR-0008) | **Decided 2026-12-18: base-10 integer strings** over the full `int64` range (owner chose against the earlier proposal of a number bounded at 2^53 − 1) | Contracts |
