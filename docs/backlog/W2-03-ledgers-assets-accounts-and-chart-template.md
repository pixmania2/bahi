# W2-03 · Ledgers, assets, accounts endpoints and the chart template

| Milestone | Week | Depends on | Author | Suggested model | Owner hours |
|-----------|------|------------|--------|-----------------|-------------|
| M1 Ledger core | 2 | W1-05, W2-01, W2-02 | AI draft, owner review | Sonnet | 2 |

## Context
A tenant has ledgers; a ledger has accounts; an account holds one asset and has a type and immutable flags
(design §6.1). A ledger can be created from a chart template: a data file listing accounts. MVP ships one
template, `in-smb-trading`, from `docs/reference/from-accounting-product.md` §2. Sub-ledger accounts such as
`2100:sup-x` are ordinary accounts created later by callers; the colon is only a naming convention.
All three endpoints are mutations and require `Idempotency-Key`; until W3-01 lands the shared idempotency
store, these handlers may rely on unique constraints and return `409` on duplicates.

## Scope
- `POST /v1/assets` `{code, kind, scale}` → `201`. Validates with `money.Asset.Validate`.
- `POST /v1/ledgers` `{name, template?}` → `201` with the ledger and, if a template was given, its accounts.
  Creation of the ledger, the `INR` asset (if absent) and all template accounts happens in one transaction.
- `POST /v1/accounts` `{ledger_id, accounts: [{code, name, type, asset, flags[]}]}` → `201`; all or nothing;
  at most 1,000 accounts per request. Every account gets its `account_balances` row in the same statement,
  with `limit_debits` / `limit_credits` copied from the flags.
- `GET /v1/ledgers/{id}`, `GET /v1/accounts/{id}`.
- Account code grammar: 1 to 64 characters from `[A-Za-z0-9:_-]`.
- Template file `internal/ledger/templates/in-smb-trading.json`, embedded with `go:embed`, containing exactly:
  1000 Cash in hand (asset) · 1010 Bank account (asset) · 1200 Stock (asset) · 1310 Input CGST (asset) ·
  1311 Input SGST (asset) · 1312 Input IGST (asset) · 1999 Suspense (asset) · 2310 Output CGST (liability) ·
  2311 Output SGST (liability) · 2312 Output IGST (liability) · 3000 Capital and opening balances (equity) ·
  4000 Sales (income) · 4010 Sales returns (income) · 4100 Charges recovered from parties (income) ·
  4200 Discount received (income) · 5000 Cost of goods sold (expense) · 5100 Stock written off (expense) ·
  5200 Discount allowed (expense) · 5900 Round off (expense). All in `INR`, no flags.

## Out of scope
Updating or closing accounts; listing endpoints; `SYSTEM_ONLY` enforcement (open question Q12).

## Acceptance tests
- Create a ledger with the template → 19 accounts, each with a zeroed balance row.
- Unknown template → `422 invalid-entry` is wrong here: use `400 validation-failed`.
- Duplicate account code in the same ledger → `409`; same code in another ledger → ok.
- Account with an asset the tenant has not registered → `422 unknown-account` is wrong here: use `400 validation-failed` naming `asset`.
- Batch of 3 accounts where the second is invalid → none created.
- 1,001 accounts → `400`.
- Another tenant's ledger id in `ledger_id` → `404`.

## Files likely touched
`internal/api/ledgers.go`, `internal/api/accounts.go`, `internal/api/assets.go`, `internal/store/queries/*.sql`,
`internal/ledger/templates/in-smb-trading.json`, `internal/ledger/template.go`.

## Definition of done
- Integration tests through the real HTTP handler against Testcontainers Postgres pass.
- Scope `ledger:write` required for the three POSTs, `ledger:read` for the GETs.
- Pull request notes that the template codes follow `docs/reference/`, not any other example.
