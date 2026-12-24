# Spec M2-13: who may move a SYSTEM_ONLY account

- **Status:** Proposed. Drafted by Claude with the recommended option on every question, as the owner asked on
  2026-12-24. It counts as approved when the owner merges the pull request that adds it.
- **Implements:** design §6.1 (account flags), §11 (scopes), §17 (Q12); section 2 of
  `docs/reference/from-accounting-product.md` (tax and stock accounts are not posted by hand).
- **Extends:** the error order of `W2-05-domain-rules.md` section 6, and step P4 of `W3-01-posting-steps.md`.

## Rules

| Id | Rule |
|----|------|
| Y1 | An API key may move an account that has the flag `SYSTEM_ONLY` only if it has the scope `ledger:system`. "Move" means change any of the account's four totals, posted or pending. |
| Y2 | So the rule covers all five operations: `post` and `pending` by their own lines, `commit` and `void` by the lines of the pending entry, and reversal by the lines of the original. |
| Y3 | One such line is enough. The whole entry is refused, whatever its other lines are. |
| Y4 | `ledger:system` is needed in addition to `ledger:write`. No scope includes another. |
| Y5 | The answer is `403 forbidden` with `account_id` and `line_no` of the first line on such an account. For commit, void and reversal it is a line of the pending or original entry. |
| Y6 | The refusal is not stored. The idempotency key is unused afterwards, so the same request with the same `Idempotency-Key` succeeds once it comes with an API key that has the scope. |
| Y7 | The refusal changes nothing and takes no balance lock, so a client without the scope cannot slow down those accounts. |
| Y8 | Only the API key of the present request counts, not who created the pending or original entry. |
| Y9 | Nothing else needs the scope: not creating an account with the flag, reading its balance or statement, or closing a period. |

## Which error wins

`forbidden` is reported as soon as the accounts are known. The rest of the order in W2-05 section 6 stays as it is.

| Operation | Place of this check |
|-----------|---------------------|
| Post, pending (E3) | After `duplicate-external-ref` and `period-closed`, before `invalid-entry` for the number of lines |
| Commit, void (E4, E5) | After `not-found`, before `not-pending` |
| Reverse (E6) | After `not-found`, before `not-reversible` |

A replay (E2 step 6) comes earlier. A key without the scope that repeats a stored request gets the stored answer, because
idempotency keys belong to the tenant and a replay moves nothing.

A void entry has no lines, so committing, voiding or reversing one is never `forbidden` by this rule.

## Questions and the options taken

| # | Question | Option taken | Why |
|---|----------|--------------|-----|
| Y-Q1 | Do commit and void need the scope too? | Yes, both | Otherwise any key could cancel, or make final, a reservation of the producer that owns the account |
| Y-Q2 | Does a reversal need it? | Yes | A reversal is a posting on the same accounts; without the check it would be a way around the rule |
| Y-Q3 | `403`, or a stored `409` or `422`? | `403`, not stored | The entry is fine and the key is not. A stored refusal would outlive the correction of the key |
| Y-Q4 | Must the entry also carry an external reference, as the reference document suggests? | No | The scope already names the authorised producer. An external reference is text that any client can write |
| Y-Q5 | Does creating a `SYSTEM_ONLY` account need the scope? | No | A new account is empty, and whoever sets up the chart need not be the producer |

## What breaks if this changes

| Change | What breaks |
|--------|-------------|
| The check moves after P5 | Requests that will be refused wait for, and hold, the balance rows of the busiest tax and stock accounts |
| The refusal is stored like a business failure | A producer that was given the wrong key gets `403` for 7 days for every entry it tried |
| The store assumes permission unless told otherwise | A new caller that forgets the field bypasses the rule. The field therefore defaults to "not allowed" |
