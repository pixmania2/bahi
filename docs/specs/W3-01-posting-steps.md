# Spec W3-01: posting steps and lock order

- **Status:** Approved by the owner 2026-12-18 (drafted by Claude, handbook D15). T1 and T2 accepted as proposed;
  T3 and T4 decided 2026-12-22 while W3-01 was built, T5 and T6 the same day for W3-03.
- **Implements:** ADR-0001 (lock first, ascending order), ADR-0003 option B (claim and lease), ADR-0004 (outbox
  after locks), ADR-0009 (UUIDv7 via `github.com/google/uuid`), ADR-0011 (advisory lock, watermark); domain rules
  from `W2-05-domain-rules.md`.
- **Used by:** W3-01, then W3-03, W4-01 and W4-02, which reuse the same helper and the same order.

## Steps

| Id | Step | Why it is here |
|----|------|----------------|
| P0 | **Claim transaction** (own, short): claim the idempotency key as `in_progress` with a new `lease_token`, or answer at once (replay, `idempotency-key-reused`, `idempotency-key-in-progress`). | ADR-0003 B |
| P1 | Begin the mutation transaction at READ COMMITTED; `set_config('app.tenant_id', $tenant, true)`; `SET LOCAL lock_timeout = '5s'`. | ADR-0010, ADR-0001 |
| P2 | Savepoint `before_work`. | Lets a business error roll back the work but still store its outcome |
| P3 | Shared transaction-level advisory lock keyed by the ledger; if the entry has an external reference that the ledger already uses → `duplicate-external-ref` (T3); read the watermark; `effective_date <= watermark` → `period-closed`. Then read `created_at = clock_timestamp()`. | ADR-0011, invariant 7; T3 |
| P4 | Resolve accounts by id or by code within the ledger. If one of them is `SYSTEM_ONLY` and the API key lacks `ledger:system` → `forbidden`, not stored. | W2-05 V3; M2-13 |
| P5 | Lock the touched balance rows through **the one helper**: `ORDER BY account_id FOR NO KEY UPDATE`. | ADR-0001 |
| P6 | `ledger.NewEntry`, then `ledger.Apply` against the locked rows. Entry id = UUIDv7. | W2-05 rules |
| P7 | Insert the entry and its lines; relative update of the balance rows, `version = version + 1`. | ADR-0002 |
| P8 | Insert one outbox row. | ADR-0004 |
| P9 | Complete the key: `UPDATE ... WHERE lease_token = $mine`. Zero rows → roll back everything and answer `idempotency-key-in-progress` (T4). | ADR-0003 B |
| P10 | Commit. On a business error from P3-P7: roll back to `before_work`, store the problem on the key (as P9), commit. | |

## What breaks if the order changes

| Change | What breaks |
|--------|-------------|
| P3 after P5, or the watermark read before the advisory lock | A close can commit between the check and the insert: an entry lands in a closed period (invariant 7) |
| `created_at` read before P3 | `verify`'s comparison of entry creation time against the close log becomes meaningless |
| P8 before P5 | Two entries on one account can commit in one order and get outbox `seq` in the other: per-account event order breaks |
| P9 in a separate transaction | After a lease takeover, two attempts could both commit: a double posting |
| Rows locked in any order other than ascending `account_id`, or outside the helper | Deadlocks become possible |
| The external reference checked only by the insert in P7 | An entry sent again with a new key can answer `limit-exceeded` or `period-closed`, though it was already posted |
| P2 missing | A business failure could not be stored without also storing the half-done work |

## Owner decisions (accepted 2026-12-18)

| # | Question | Proposal |
|---|----------|----------|
| T1 | How long may a posting wait for a lock? | `lock_timeout = 5s` |
| T2 | What does a lock timeout answer? | `503 retry-exhausted` with `Retry-After: 1`; the claim is released and nothing is stored, so a retry with the same key runs afresh |
| T3 | An entry is sent again with a new key and the same external reference, and by now it would also break a limit or fall in a closed period. Which answer? *(2026-12-22)* | `duplicate-external-ref`, checked first in P3. The unique index still decides when two arrive at the same moment |
| T4 | What does an attempt answer when a retry took over its key (P9, zero rows)? *(2026-12-22)* | `409 idempotency-key-in-progress`; the client retries later with the same key |
| T5 | A pending entry that is already resolved is committed again (new key), dated in a period that is closed by now. Which answer? *(2026-12-22, W3-03)* | `already-resolved`, checked in P3 before the watermark, and again after P5, where the answer is final |
| T6 | May a pending entry be voided when its own date, which the void copies (W2-05 C4), is in a closed period by now? *(2026-12-22, W3-03)* | Yes. A void does not check the watermark: it has no lines, so no posted figure changes |
