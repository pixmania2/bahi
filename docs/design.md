# Bahi: Design Document

> Status: **Draft** · Last updated: 2026-11-16
> Every decision in this document that has an ADR is **Proposed**, not final. The ADR is the source of
> truth once accepted; where this document and an accepted ADR disagree, the ADR wins and this document is fixed.

## 1. Summary

Bahi is a multi-tenant double-entry ledger service with bank reconciliation, written in Go on PostgreSQL 16.
It records movements of value (money and securities) as immutable, balanced journal entries and answers one
question reliably: *what is the balance of this account, and which entries produced it?*

Headline guarantee: **no sequence of concurrent, retried or interrupted requests can create an unbalanced
entry, a balance that disagrees with the journal, or a second entry for the same idempotency key.**
Headline number: entries per second on a single hot account with zero invariant violations, measured for
three Postgres concurrency strategies.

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
vocabulary is simply a two-line entry in one asset. The API exposes entries only (open question Q7).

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
    C[Producer / client] -->|HTTP JSON + Idempotency-Key| API[api: routing, authn, problem+json, OTel]
    API --> L[ledger: validation, balancing, flags, hashing]
    L --> ST[store: one transaction per mutation, sqlc queries]
    ST --> PG[(PostgreSQL 16<br/>RLS by tenant)]
    ST -->|same transaction| OB[(outbox)]
    OB --> R[relay: single active instance] -->|at-least-once| RP[[Redpanda<br/>ledger.entries.v1]]
    F[Statement file] --> IMP[recon: importer + bank profile] --> M[recon: matcher] --> BR[(breaks)]
    M -->|read ledger lines| ST
    V[verify command] -->|invariant queries| PG
```

| Component | Package | Responsibility | Must not |
|-----------|---------|----------------|----------|
| API | `internal/api` | HTTP, authentication, request decoding, error mapping, tracing | Contain ledger rules |
| Money | `internal/money` | `Amount{Minor int64, Asset}`, checked arithmetic, parsing at import boundaries | Use floats; wrap on overflow |
| Ledger | `internal/ledger` | Pure domain: entry construction, per-asset balance check, flag rules, content hash | Touch the database |
| Store | `internal/store` | Transactions, locking strategy, sqlc queries, tenant context | Decide business rules |
| Relay | `internal/relay` | Read unpublished outbox rows, publish, mark published | Transform payloads |
| Recon | `internal/recon` | Statement import, matching, breaks | Write entries except through the ledger package |
| Verify | `cmd/bahi verify` | Run the invariant queries of §9 | Mutate anything |

One binary, three run modes: `bahi serve`, `bahi relay`, `bahi verify`. The relay is a separate mode so
that it can run under a different database role (§11) and so that the API can scale without multiplying
relays.

**Concurrency strategy seam.** The store exposes one internal seam for the benchmark: how the balance rows
of the accounts in an entry are protected (lock first, version check, or serializable retry; ADR-0001). Every
other step of the write path is shared. This is deliberately *not* a storage-engine interface (see §15).

**Ports.** Bahi has two outward ports: `EventPublisher` (Redpanda adapter; in-memory fake for unit tests) and
`StatementSource` (file upload in MVP). Neither knows about any simulator.

## 6. Data model

Sketch only. Column types and constraints here are the design; the migration files are the implementation.
All tables carry `tenant_id` and an RLS policy unless stated (ADR-0010).

### 6.1 Tenancy, assets, accounts

```sql
tenants        (id uuid pk, name text unique, created_at timestamptz)

ledgers        (id uuid pk, tenant_id, name text, created_at,
                unique (tenant_id, name), unique (tenant_id, id))

assets         (tenant_id, code text, kind text check (kind in ('currency','security')),
                scale smallint check (scale between 0 and 8), created_at,
                primary key (tenant_id, code))                          -- no UPDATE grant: scale is immutable

accounts       (id uuid pk, tenant_id, ledger_id, code text, name text, asset_code text,
                type text check (type in ('asset','liability','equity','income','expense')),
                flags int not null default 0, created_at,
                unique (ledger_id, code), unique (tenant_id, id),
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
  `account_balances` is the only ledger table the application may update, it is narrow, and it is the row
  that gets locked on every posting (ADR-0002).
- **Flags are immutable** after creation: `DEBITS_MUST_NOT_EXCEED_CREDITS`, `CREDITS_MUST_NOT_EXCEED_DEBITS`,
  `SYSTEM_ONLY`. The two limit flags are copied to `account_balances` so that a `CHECK` constraint can
  enforce them. The check counts pending amounts on the limited side, so a reservation cannot be overdrawn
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
                unique (tenant_id, id))
-- unique (ledger_id, external_system, external_id) where external_id is not null
-- unique (resolves_entry_id) where resolves_entry_id is not null   => a pending entry is resolved at most once
-- unique (reverses_entry_id) where reverses_entry_id is not null   => an entry is reversed at most once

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

### 6.4 Reconciliation (v1)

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
them. Two deliberate differences from the earlier schema sketch in the project playbook: matches are rows
with unique constraints instead of id arrays (an array cannot enforce "a statement line is in at most one
match"), and break age is computed at query time (a generated column cannot depend on the current date).
