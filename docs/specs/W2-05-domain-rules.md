# Spec W2-05: ledger domain rules

- **Status:** Approved by the owner on 2026-12-18, with S1-S4 accepted as proposed. Drafted by Claude (handbook D15:
  the owner owns the spec, Claude implements). Changes go through a new PR that the owner approves.
- **Implements:** design §3, §6.2, §9 (invariants 1, 3, 4, 5, 8, 11); ADR-0005 (two-phase as entries), ADR-0008 (money).
- **Used by:** W2-05 (domain package), W3-01 (posting), W3-03 (commit and void), W4-01 (reversal), W4-04 (the
  property-test model is written from this table, in a separate session, without reading the code).

Every row has an id. The implementation PR maps each id to at least one passing and one failing test.

## 1. Building an entry (`NewEntry`, kinds `post` and `pending`)

| Id | Rule | On violation |
|----|------|--------------|
| V1 | An entry has at least 2 and at most 500 lines (cap provisional, design Q14). | `invalid-entry` |
| V2 | Each line names exactly one account (by id or by code), a direction (`debit` or `credit`) and an amount > 0. | `validation-failed` (shape) |
| V3 | Every account exists **in the entry's ledger**. An account of another ledger is treated as unknown. | `unknown-account` + `line_no` |
| V4 | A line's asset is its account's asset. The caller never supplies an asset on a line. | n/a (by construction) |
| V5 | For **each asset** in the entry: Σ debits = Σ credits, using checked addition. | `unbalanced-entry` + `asset`, both sums |
| V6 | Follows from V2 and V5: every asset in the entry has at least one debit and one credit, and its total is > 0. | `unbalanced-entry` |
| V7 | A sum that overflows `int64` while checking V5 rejects the entry. | `invalid-entry` |
| V8 | `effective_date` is required and is a valid calendar date. The close-watermark check is **not** here: it needs the ledger lock, so it belongs to the store (W3-01 step 3). | `validation-failed` |
| V9 | `kind` is `post` or `pending`. `commit`, `void` and reversals are built only by their own functions (§3, §4). | `validation-failed` |
| V10 | The same account may appear on several lines, including on both sides. *(Proposal; see S1.)* | allowed |
| V11 | `line_no` is assigned 1..n in request order. The domain never reorders lines. | n/a |

## 2. Applying an entry to balances (`Apply`)

Input: the entry's kind and lines, and the **locked** balance rows of every account it touches.
Output: the new rows, or an error. `Apply` changes nothing on error.

| Id | Rule | On violation |
|----|------|--------------|
| A1 | `post`: a debit line adds to `debits_posted`, a credit line to `credits_posted`. | |
| A2 | `pending`: a debit line adds to `debits_pending`, a credit line to `credits_pending`. | |
| A3 | `commit` of pending entry P: for each line of P, subtract the amount from the pending total and add it to the posted total **on the same side**. | |
| A4 | `void` of pending entry P: for each line of P, subtract the amount from the pending total on the same side. | |
| A5 | After applying, for each touched account with `limit_debits`: `debits_posted + debits_pending ≤ credits_posted`. With `limit_credits`, the mirror image. Pending counts on the limited side, so a reservation cannot overdraw either. | `limit-exceeded` + `account_id`, first `line_no` on that account |
| A6 | A5 is **not re-checked for `commit` and `void`.** Proof: a commit moves an amount from pending to posted on the same side, so the limited side's left-hand total is unchanged, and the other side's posted total can only grow; a void only shrinks a left-hand total. The database `CHECK` still guards both. | n/a |
| A7 | A **closed** account rejects `post`, `pending`, `commit` and reversal lines. `void` is allowed on a closed account, because it only releases a reservation. *(Proposal; see S2. Closing accounts is outside M1, so this is unreachable until then.)* | `account-closed` + `account_id` |
| A8 | All arithmetic is checked. An account total that would go past `int64` rejects the entry, because valid amounts can add up to that *(owner decision, 2026-12-22)*. A pending total that would go below zero is a bug, never a client error. | `invalid-entry` for a total past `int64`; `internal` (and a log line) for the bug |
| A9 | Each touched account's `version` increases by exactly 1 per entry, however many lines touch it. | n/a |
| A10 | Posted totals never decrease (invariant 11): only A3 and A4 ever subtract, and only from pending totals. | `internal` |

A8 limits each total, not the balance worked out from them. Valid posted and pending totals can together put an account's
*available* balance past `int64`. Such an entry is accepted, and reading that balance answers `500 internal` rather
than a wrong number *(owner decision, 2026-12-23)*.

## 3. Reversal (`Reverse`)

| Id | Rule | On violation |
|----|------|--------------|
| X1 | Only entries of kind `post` that are not themselves reversals, and entries of kind `commit`, can be reversed. A pending entry is voided, not reversed. | `not-reversible` |
| X2 | An entry is reversed at most once. The domain refuses when the original already has `reversed_by`; the unique index on `reverses_entry_id` is the backstop under concurrency. An entry that is already reversed says so even if the new reversal's date is in a closed period *(owner decision, 2026-12-22)*. | `already-reversed` + `reversed_by` |
| X3 | The reversal is a new `post` entry in the same ledger: same accounts and amounts, **every direction flipped**, same line order, `reverses_entry_id` = the original's id. | |
| X4 | Its `effective_date` is supplied by the caller (required). It does not have to equal the original's date. | `validation-failed` |
| X5 | It carries **no external reference** (the original's is unique per ledger). Its description defaults to `Reversal of <original id>` when none is given. | |
| X6 | It goes through `Apply` as a `post`, so limit flags (A5) and closed accounts (A7) apply. This follows design Q4's proposal: reversing a deposit that was already spent fails. | `limit-exceeded`, `account-closed` |
| X7 | Original followed by its reversal leaves every account's `debits_posted − credits_posted` unchanged. (Property test.) | |

## 4. Commit and void (`Commit`, `Void`)

| Id | Rule | On violation |
|----|------|--------------|
| C1 | Only an entry of kind `pending` can be committed or voided. | `not-pending` |
| C2 | A pending entry is resolved at most once, by a commit **or** a void, never both (invariant 5). The domain refuses when `resolved_by` is set; the unique index on `resolves_entry_id` is the backstop. | `already-resolved` + `resolved_by` |
| C3 | A commit is a new entry of kind `commit` whose lines copy the pending entry's lines (accounts, directions, amounts, order) into the posted book, with the commit's own `effective_date` (required). | |
| C4 | A void is a new entry of kind `void` with **no lines** and the pending entry's `effective_date` (contract review R3). | |
| C5 | Both set `resolves_entry_id` = the pending entry's id and go through `Apply` (A3, A4). | |

## 5. Content hash (`Hash`)

| Id | Rule |
|----|------|
| H1 | `content_hash` = SHA-256 over a canonical byte encoding of the entry. It is computed once, before insert, and never changes (invariant 8). `bahi verify` recomputes it. |
| H2 | Encoding: the ASCII prefix `bahi-entry-v1`, then each field in the order below. A UUID is its 16 raw bytes; an integer is 8 bytes big-endian; a string or optional field is a 4-byte big-endian length followed by UTF-8 bytes (length 0 for absent). An optional UUID (`reverses_entry_id`, `resolves_entry_id`) is length 16 followed by its 16 raw bytes, or length 0 for absent *(owner decision, 2026-12-22)*. Length prefixes make the encoding unambiguous without escaping. |
| H3 | Header fields, in order: `id`, `ledger_id`, `kind`, `effective_date` (as `YYYY-MM-DD`), `description`, `external_ref.system`, `external_ref.id`, `reverses_entry_id`, `resolves_entry_id`. |
| H4 | Then the line count, then each line in `line_no` order: `line_no`, `account_id`, `asset`, `direction` (`D` or `C`), `amount_minor`. |
| H5 | **Not** hashed: `created_at`, `created_by`, `content_hash` itself, account codes (the id is enough). *(Proposal; see S3.)* |
| H6 | Changing any hashed field changes the hash; re-encoding the same entry gives the same hash. (Property test.) |
| H7 | A new encoding gets a new prefix (`bahi-entry-v2`); old entries keep their v1 hash. |

## 6. Which error wins

Approved by the owner on 2026-12-23. An entry can break several rules at once; this section says which one is
reported. The problem types and their extension members are in design §7.3.

**E1.** Checks run in the order listed, and the first one that fails is the answer. Only `validation-failed` lists
several problems at once. A refused request changes no entry, balance or watermark.

**E2. Every entry and close request, first:**

1. `unauthenticated`
2. `idempotency-key-missing`
3. `forbidden`
4. `validation-failed` (V2, V8, V9, X4 and any other malformed field)
5. `not-found`, if the id in the path is not a UUID
6. The idempotency key. A different request under a used key is `idempotency-key-reused`. The same request gets its
   stored answer, even if the ledger has changed since, or `idempotency-key-in-progress` if the first attempt is
   still running.

Only successes and the 409 and 422 answers from E3 to E7 are stored under the key. After a 400 or 404 the key is
still unused.

**E3. Post and pending, then:**

1. `duplicate-external-ref`: any entry in the ledger has the reference, even one that was voided or reversed
2. `period-closed`
3. `invalid-entry`: number of lines (V1)
4. `unknown-account`: the first such line. An unknown ledger has no references or watermark, so it ends up here with
   line 1
5. `invalid-entry`: the debits or credits of one asset add up past `int64` (V7)
6. `unbalanced-entry`: of the unbalanced assets, the one that appears first in the lines
7. `account-closed`: the first such account in the lines
8. `invalid-entry`: one of an account's four totals would go past `int64` (A8)
9. `limit-exceeded`: checked after all lines are applied. It names the first account in the lines that is over its
   limit, and that account's first line. Posted plus pending past `int64` counts as over the limit

**E4. Commit, then:** `not-found`, `not-pending`, `already-resolved`, `period-closed` (the commit's own date),
`account-closed`, `invalid-entry` (as E3.8).

**E5. Void, then:** `not-found`, `not-pending`, `already-resolved`.

**E6. Reverse, then:** `not-found`, `not-reversible`, `already-reversed`, `period-closed` (the reversal's own date),
`account-closed`, `invalid-entry` (as E3.8), `limit-exceeded` (as E3.9).

**E7. Close, then:** `not-found`, `close-not-forward`, `close-in-future`. The last two never apply together, because
the watermark is never later than today.

**E8. Create accounts:** E2 (without step 5), then `not-found` (ledger), `validation-failed` (asset not registered),
`duplicate-code`. Creating an asset or a ledger also starts with E2, then `duplicate-code`; a ledger whose template
needs an asset that is registered differently is `validation-failed`. As in E2, a success and `duplicate-code` are
stored under the key, and a 400 or 404 leaves it unused. *(Changed 2026-12-24: creation is replayed, as the contract
says. Before, the key was required but not used. The owner approves this by merging the pull request.)*

**E9. Accounts with `SYSTEM_ONLY`:** `forbidden` can also come later than E2 step 3, once the accounts are known: in E3
after step 2, and in E4, E5 and E6 right after `not-found`. Like the other `403`, it is not stored
(`M2-13-system-only.md`).

## Questions for the owner

| # | Question | Proposal |
|---|----------|----------|
| S1 | May one account appear on several lines of an entry, even on both sides? | Yes. Rejecting it adds a rule with no correctness gain, and real vouchers sometimes split one account across lines |
| S2 | Commit or void touching an account closed in the meantime? | Commit rejected, void allowed |
| S3 | Include `created_at` in the hash? | No. It is set by the database clock after the lock (W3-01 step 3) and is evidence of *when*, not *what*; keeping it out lets the domain compute the hash before insert |
| S4 | Default description of a reversal | `Reversal of <original id>` |
