# W1-02 · Money package

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 1 | W1-01 | AI draft, owner review line by line | Sonnet | 2 |

## Context
Amounts are integer minor units with an asset code; never floats (design §6.1, ADR-0008). An asset is a
currency (`INR`, scale 2) or a security (ISIN-like code, scale 0). Scale is 0 to 8 and never changes.
Go's `int64` addition wraps silently on overflow, so the package provides checked arithmetic. Amounts
cross the API as base-10 integer strings over the full `int64` range (design Q15, decided 2026-12-18), so the
package provides strict parse and format functions for that form.

## Scope
In `internal/money`:
- `type Asset struct { Code string; Kind Kind; Scale int8 }` with `Kind` = `Currency` or `Security`;
  `Asset.Validate()` rejects empty codes, scale outside 0..8, and a currency whose code or scale disagrees
  with the built-in ISO 4217 table.
- A small ISO 4217 table (at least INR 2, USD 2, EUR 2, GBP 2, JPY 0, AED 2, SGD 2).
- `type Amount struct { Minor int64; Asset string }`.
- `Add(a, b int64) (int64, error)` and `Sub(a, b int64) (int64, error)` returning `ErrOverflow`; `Sub` also
  returns `ErrNegative` when the result would be below zero (totals are never negative).
- `ValidateLineAmount(minor int64) error`: must be > 0. No upper cap below `math.MaxInt64`: amounts cross
  the wire as strings, so the earlier `MaxWire = 1<<53 - 1` bound is dropped (ADR-0008, Q15).
- `ParseMinor(s string) (int64, error)` and `FormatMinor(int64) string` for the contract's integer-string
  form `^(0|-?[1-9][0-9]{0,18})$` within the `int64` range.

## Out of scope
Parsing decimal text, formatting for display, rounding, multiplication, division. Bahi never rounds.
(Decimal parsing arrives with statement import in milestone M2.)

## Acceptance tests
Table-driven tests covering at least:
- `Add(math.MaxInt64, 1)` → `ErrOverflow`; `Add(math.MaxInt64-1, 1)` → ok.
- `Sub(5, 6)` → `ErrNegative`; `Sub(5, 5)` → 0.
- `ValidateLineAmount`: 0 and −1 rejected; 1, 2^53 and `math.MaxInt64` accepted.
- `ParseMinor`: rejects `""`, `"-0"`, `"+1"`, `"007"`, `"1.5"`, `"1e3"` and values outside `int64`.
- `Asset.Validate`: `INR` scale 2 ok; `INR` scale 3 rejected; currency `XXQ` rejected; security
  `INE000X01010` scale 0 ok; scale 9 rejected; scale −1 rejected.
- A property test (`pgregory.net/rapid`): for any non-negative a, b, `Add` either errors or returns a value
  ≥ both inputs.

## Files likely touched
`internal/money/*.go`, `internal/money/*_test.go`.

## Definition of done
- Tests pass with `-race`; coverage of the package ≥ 85%.
- No float type appears anywhere in the package (add a test that greps the package source for `float`).
- Pull request explains in two sentences why checked arithmetic is needed in Go but not in Postgres.
