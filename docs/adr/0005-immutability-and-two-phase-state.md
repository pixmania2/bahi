# ADR-0005: Immutability enforcement and two-phase state

- **Status:** Proposed
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Two rules pull against each other. Ledger records are append-only (invariant 8). A pending entry later
becomes committed or voided, exactly one of the two (invariant 5), which reads like a state change on an
existing record. This ADR decides (1) how immutability is enforced, (2) how the life of a pending entry is
represented without breaking it, and (3) whether the database itself refuses an unbalanced entry.

## Part 1: how immutability is enforced

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **1A. Application discipline only** | Nothing to build | One careless query or a compromised credential rewrites history; nothing to show a reviewer | Rejected |
| **1B. Privileges.** The application role has `SELECT, INSERT` on journal tables and nothing else | Enforced by the database for every code path; testable by connecting as the role | Does not bind the owner role, so a migration could still update rows | PostgreSQL `GRANT` |
| **1C. Privileges plus a trigger that raises on any `UPDATE` or `DELETE` of journal rows** | Also stops a careless migration; the failure message names the rule | A few lines of PL/pgSQL to maintain; a superuser can still disable it | |
| **1D. 1C plus a content hash per entry, rechecked by `verify`** | Detects what prevention missed, including out-of-band edits | Detects, does not prevent; someone with full access can rewrite the hash too | A hash chain would close that gap at the cost of serialising inserts per ledger |

## Part 2: representing commit and void

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **2A. `status` column on `entries`, updated in place** (column-level `UPDATE` grant, trigger guarding transitions) | Familiar; status is one column read | The journal is no longer insert-only; "exactly once" lives in trigger logic; the commit's own effective date needs more mutable columns; the stored row no longer matches its hash unless status is excluded from it | Original sketch |
| **2B. Status changed only through a `SECURITY DEFINER` function** | Narrow, auditable door | Same mutation as 2A behind a function; definer functions bypass RLS and need their own tenant checks | |
| **2C. Append-only `entry_resolutions(entry_id primary key, outcome, effective_date, ...)`** | Insert-only; exactly-once is the primary key; small rows | The posted book becomes "lines of posted entries, plus lines of pending entries that have a commit row", dated by the resolution: every statement and as-of query needs that join | |
| **2D. Commit and void are entries.** `entries.kind` is one of post, pending, commit, void; a commit or void carries `resolves_entry_id` under a unique index; a commit writes its own posted lines (a copy of the pending lines) with its own effective date | Insert-only; exactly-once is a unique index; the posted book is physically separate, so reads touch one kind of line; a commit dated in a later period than its reservation is natural; every state change has an id, a creator, a hash and an event | Lines are stored twice for two-phase flows; "status" of a pending entry is a lookup, not a column; commit must copy lines faithfully (covered by invariant 1 applying to the commit entry as well) | Same shape as engines where posting or voiding a pending transfer is itself a transfer |

## Part 3: balance enforced by the database

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **3A. Domain code only** | No per-entry database work | A bug in one code path stores an unbalanced entry and nothing notices until `verify` | |
| **3B. Deferred constraint trigger on `entries`** that sums the entry's lines per asset at commit and raises if debits and credits differ or there are fewer than two lines | The database refuses an unbalanced entry whatever the application does | One extra aggregate per entry on the hot path | To measure: W1 with and without the trigger |

## Recommendation (reviewer)

**1D, 2D and 3B.** Together they give a journal the application cannot modify, a two-phase model whose
exactly-once property is a constraint rather than code, and a database that rejects the one error a ledger
must never store.

What it costs: derived status needs an index lookup on `resolves_entry_id`; two-phase-heavy tenants (the
simulated bank's reservation flows) write each line twice; the deferred trigger adds work to every commit.
All three are measurable and the ADR should be revisited with numbers after the first benchmark.

Related rules to settle alongside this decision (see also open question Q4 in the design doc):

- An entry of kind `post` or `commit` can be reversed at most once; a reversal cannot itself be reversed.
- Commit is for the full pending amount in MVP.

## Decision

_To be written by the owner._

## Consequences

- Positive: _owner_
- Negative / accepted risks: _owner_
- Follow-ups if 2D is chosen: API shows derived `status` and `resolved_by`; privilege tests connect as the
  application role and attempt `UPDATE`, `DELETE` and `TRUNCATE`; `verify` recomputes hashes.

## How we'll know we were wrong

Proposed signals:

- The derived-status lookup or the deferred trigger shows up as a top item in a write-path profile.
- A requirement appears that 2D cannot express without a mutable column (for example, partial commits
  with a remainder that stays pending).
- Storage of duplicated lines becomes material for a two-phase-heavy tenant.
