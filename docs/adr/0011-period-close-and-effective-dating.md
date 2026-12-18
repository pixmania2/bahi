# ADR-0011: Period close and effective dating

- **Status:** Accepted (2026-12-18)
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Every entry has an `effective_date`: a business date in the Asia/Kolkata calendar, separate from the UTC
timestamp at which the row was created. Closing a period must guarantee that no entry is ever dated inside
it afterwards (invariant 7), including an entry whose transaction was already running when the close
happened. Callers may run on a simulated business clock, so the relation between the effective date and
the wall clock cannot be assumed.

Three things to decide: how a closed period is represented, how a close is ordered against in-flight
postings, and where the effective date comes from.

## Options considered: representing closed periods

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. Forward-only watermark.** An append-only `period_closes(ledger_id, closed_through, ...)`; the latest row is the watermark; an entry needs `effective_date > closed_through` | One comparison on the write path; no gaps or overlaps are possible; insert-only, so it fits the privilege model; the log is the audit trail of who closed what | No re-open; cannot close March while February stays open (which is rarely wanted) | Same idea as a "locked up to" date in small-business accounting software |
| **B. Period rows with status** (`periods(start, end, status)` updated between open and closed) | Familiar from ERP systems; supports re-open and arbitrary period shapes | Rows must be created ahead of time and kept free of gaps and overlaps; status is mutable; the write path does a range lookup; re-open undermines the point of closing | Original sketch |
| **C. A configuration value checked by the application** | Trivial | Not transactional with postings; nothing in the database | Rejected |

## Options considered: ordering a close against postings

At READ COMMITTED a posting can read the watermark, then a close can commit, then the posting commits an
entry dated inside the period just closed. Something must order the two.

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **1. Row lock.** Posting takes `FOR SHARE` on the ledger row; close takes `FOR UPDATE` | Plain SQL; visible in the schema | Every posting in a ledger share-locks the same row. Many concurrent share-lockers on one row are tracked through multixacts, a known source of overhead at high concurrency | To measure before relying on it |
| **2. Advisory lock.** Posting takes a shared transaction-level advisory lock keyed by the ledger; close takes it exclusively | No row is touched; released automatically at transaction end; a waiting close is not starved by new postings | Convention rather than schema: any write path that forgets the lock breaks the guarantee; the key is a hash, so two ledgers can share one (harmless: they would only block each other during a close) | To measure: lock-manager wait at 64+ clients on W1 |
| **3. SERIALIZABLE for postings and closes** | The database detects the conflict | Ties period close to one concurrency strategy; ADR-0001 proposes READ COMMITTED as the default | |
| **4. Detect afterwards.** No lock; `verify` or a trigger looks for entries dated on or before a watermark that existed when they committed | No cost on the write path | Detection after the fact is a broken close; invariant 7 would be "usually" | Rejected |

## Options considered: source of the effective date

| Option | Pros | Cons |
|--------|------|------|
| **X. Required, supplied by the caller; checked only against the watermark** | Works on a simulated clock; no time-zone conversion in the write path; producers own their business date | A producer bug can date entries far in the past (if open) or the future |
| **Y. Defaults to "today in Asia/Kolkata" when omitted** | Convenient for manual use | Hidden conversion from an instant to a business date around midnight; wrong on a simulated clock |
| **Z. X plus a guard against a configured business clock** (reject dates more than N days from it) | Catches producer bugs | Bahi then needs a clock port and something to drive it; more surface for MVP |

Late entries for a closed period: **reject** with `period-closed` and the current watermark, and let the
producer choose the new date and reference the original. Silently moving an entry to the next open date
would make Bahi rewrite a business fact it was not asked to decide.

## Recommendation (reviewer)

**A, 2 and X.** A forward-only watermark is the smallest model that makes invariant 7 a single comparison,
and it matches the "locked up to" rule this project already knows. The advisory lock orders close against
posting without putting a hot row lock on every posting; because it is a convention, it must live in the
same store helper that locks balance rows, and the racing post/close test must exist before the feature
is called done.

Other rules that follow:

- A commit of a pending entry and a reversal each carry their own effective date, which must be after the
  watermark. The dates of the pending entry or of the reversed entry do not matter.
- Open pending entries do not block a close.
- `closed_through` must be later than the current watermark; equal or earlier is rejected.
- Whether a close may be dated in the future relative to the wall clock is left open, for the same reason
  as option X.

## Decision

Decided by Hardik Agrawal on 2026-12-18, in his words, edited for the record:

- **A forward-only close watermark (option A).** "Books locked up to a date" only moves forward and is never
  re-opened; a correction to a closed period is a new entry in the open period. Re-opening would need a new
  ADR.
- **Close is ordered against postings with an advisory lock (option 2):** postings take a shared lock keyed
  by the ledger, a close takes it exclusively, so one always waits for the other. It lives in the same store
  helper that locks balance rows.
- **The effective date is always supplied by the caller (option X)** and is never defaulted. An entry dated on
  or before the watermark is **rejected** with `period-closed`; it is never moved silently to the next open
  date. A close later than today in Asia/Kolkata is rejected (`close-in-future`, contract review R7).

## Consequences

- Positive: invariant 7 is one comparison on the write path; no gaps or overlaps of periods are possible;
  works on a simulated clock; no time-zone conversion in the write path.
- Negative / accepted risks: no re-open, so a mistaken close can only be corrected forward; every posting
  takes a shared advisory lock; a producer bug can date entries anywhere in the open range.
- Follow-ups: racing post/close test; `verify` query comparing each entry's creation time with the close log;
  README note that re-open is not supported.

## How we'll know we were wrong

Proposed signals:

- The shared advisory lock appears as a wait in write-path profiles at benchmark concurrency.
- A real workflow needs re-open or non-contiguous closing (then B, with its costs).
- Entries with implausible effective dates appear in scenario runs (then Z).
