# W2-05 · Ledger domain package (pure Go)

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 2 | W1-02 | **Owner spec:** rule table (what makes an entry valid, what `Reverse` produces, what `Hash` covers). Claude implements and tests | Sonnet | 3 |

## Context
This package is the core of Bahi and the part the owner must be able to defend line by line. It has no
database or HTTP imports. It turns a request into a valid `Entry` or an error, and it decides whether a set
of balance changes is allowed. Rules (design §3, §6, §9):
- An entry has at least 2 and at most 500 lines; each line has one account, a direction `D` or `C`, and an
  amount > 0.
- A line's asset is its account's asset. For each asset in the entry, Σ debits = Σ credits.
- All accounts belong to the entry's ledger. No account is closed.
- Limit flags, counting pending on the limited side: an account with `limit_debits` needs
  `debits_posted + debits_pending ≤ credits_posted` after the entry; `limit_credits` is the mirror image.
- A reversal has the same lines with directions flipped and refers to the original. Only `post` and `commit`
  entries that are not themselves reversals can be reversed.
- `content_hash` = SHA-256 over a canonical encoding of the entry header and lines.

## Scope
In `internal/ledger`:
- Types: `Account` (id, ledger, code, asset, type, flags), `Balance` (four totals, flags copy, closed,
  version), `Line`, `Entry` (id, ledger, kind, effective date, description, external ref, links, lines, hash).
- `NewEntry(input, accounts map[AccountID]Account) (Entry, error)` returning typed errors that map one to
  one onto problem slugs: `ErrUnbalanced{Asset, Debits, Credits}`, `ErrInvalidEntry`, `ErrUnknownAccount{Line}`.
- `Apply(kind, lines, balances) (map[AccountID]Balance, error)`: returns the new totals or
  `ErrLimitExceeded{Account, Line}`, `ErrAccountClosed{Account}`; uses `money.Add`/`money.Sub` only.
- `Reverse(original Entry, effectiveDate, description) (Entry, error)` with `ErrNotReversible`.
- `Hash(Entry) [32]byte` with a documented canonical encoding (field order, integer encoding, line order by `line_no`).

## Out of scope
SQL, locking, idempotency, HTTP. Nothing here may import `pgx` or `net/http`.

## Acceptance tests
- Table tests for every rule above, one passing and one failing case each.
- Every posting rule row in `docs/reference/from-accounting-product.md` §3 as a fixture entry that
  `NewEntry` accepts (synthetic amounts).
- Property tests (`rapid`): any generated input either errors or yields an entry balanced per asset;
  `Apply` never returns a negative total; an entry followed by its reversal leaves each account's
  `debits_posted − credits_posted` unchanged; `Hash` is stable under re-encoding and changes when any field changes.
- A test that the package's import graph contains no database or HTTP package.

## Files likely touched
`internal/ledger/*.go`, `internal/ledger/*_test.go`.

## Definition of done
- Coverage ≥ 85%; tests pass with `-race`.
- `NewEntry`, `Apply`, `Reverse` and `Hash` implement the owner's rule table row by row; the pull request maps
  each table row to its test and explains the canonical encoding in a paragraph (explain-back).
