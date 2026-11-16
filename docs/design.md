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
