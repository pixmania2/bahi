# ADR-0008: Money and asset representation

- **Status:** Accepted (2026-12-18)
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Bahi stores amounts of money and of securities. The standing rule for the stack is integer minor units
with a code, never floats. Because the same ledger also runs a securities depository, an account holds an
**asset** (a currency or a security) with a **scale**, and entries balance per asset (invariant 1). This
ADR fixes the numeric type, the wire format, where assets are registered, and the limits that follow.

## Options considered: amount type

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. `int64` minor units + asset code; scale looked up from the asset** (`bigint` in Postgres) | Exact; fast; fixed width; equality and ordering are trivial; overflow is detectable | A hard ceiling; scale must never change; every multiply or divide is someone else's job | ₹92 quadrillion of lifetime turnover per account at scale 2 before overflow |
| **B. Arbitrary-precision decimal** (`numeric` in Postgres, a decimal library in Go) | No ceiling; any scale | Slower and variable width; a new dependency in the core type; invites storing fractions of a minor unit, which then have to be rounded somewhere | |
| **C. `int64` at one global scale for all assets** (for example millionths) | No per-asset scale lookup | Wastes range; wrong for anything finer; hides the real minor unit from readers | |
| **D. Floating point** | None for a ledger | Not exact | Rejected by the stack's standing rule |

Sub-decisions:

| Topic | Options | Proposal |
|-------|---------|----------|
| Sign | Signed amounts vs positive amount plus direction | Positive only (`amount_minor > 0`); direction is `D` or `C` |
| Arithmetic in Go | Plain `+` vs checked add | Checked add and subtract that return an error on overflow. Go wraps silently; Postgres `bigint` raises |
| Aggregates | `sum(bigint)` returns `numeric` in Postgres | Cast back to `bigint` in the query so overflow is an error, not a silent widening the Go side must handle |
| Totals | Signed balance vs cumulative debit and credit totals | Cumulative totals (ADR-0002). Note the ceiling applies to **lifetime turnover**, not to the balance |
| Scale range | Unbounded vs bounded | 0 to 8. At scale 8 the ceiling is about 92 billion units of lifetime turnover per account, which is the practical limit of this design |
| Scale mutability | Mutable vs immutable | Immutable. No update path and no `UPDATE` grant on `assets` |
| Asset registry | Global table; per tenant; per ledger | Per tenant. A depository tenant registers instruments at run time; other tenants never see them. Currency codes and scales are validated against an ISO 4217 table in the binary so tenants cannot disagree about `INR` |
| Multi-asset entries | One asset per entry vs several, each balanced | Several allowed; each asset balances on its own. No conversion inside Bahi |
| Rounding | In Bahi vs in producers | Bahi never rounds and never multiplies or divides an amount. Producers send explicit round-off lines |
| Parsing decimal text | Anywhere vs import boundary only | Only in the statement importer: digits, optional separators, at most `scale` decimals, otherwise reject |

## Options considered: amounts on the wire

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **W1. JSON number** (`"amount_minor": 1180000`) | Matches the stack's existing contract examples; natural for every client | JavaScript and TypeScript clients parse numbers as doubles; integers above 2^53 − 1 lose precision silently | Two planned producers are TypeScript |
| **W2. JSON string** (`"amount_minor": "1180000"`) | Exact in every language | Every client converts; departs from the existing examples; easy to send garbage that must be validated | |
| **W3. JSON number with a documented bound** of 2^53 − 1 on every amount the API accepts or returns | Keeps W1's shape and makes the unsafe range unreachable | A total above the bound cannot be returned as a number; needs a defined behaviour (error, or string for that field) | 2^53 − 1 minor units is about ₹90 trillion at scale 2 |

## Recommendation (reviewer)

**A** with the sub-proposals, and **W3** on the wire: accept and return JSON integers, reject any input
amount above 2^53 − 1, and reject non-integer or exponent forms. For returned totals above the bound,
fail the read with a specific problem type rather than return a number a client will corrupt; in this
project that case can only arise with a high-scale asset and enormous turnover.

The decision that is expensive to change later is the wire format, because it is in the public contract.
It should be settled before the OpenAPI document is written.

**Owner input, 2026-12-18 (design Q15):** the owner chose **W2, JSON strings**, against the W3
recommendation above, because scale-8 assets make the 2^53 − 1 bound reachable (about 90 million units)
and the MCP server and Munshi are TypeScript clients. The Decision section is still the owner's to write
in the ADR pass.

## Decision

Decided by Hardik Agrawal on 2026-12-18, in his words, edited for the record:

- **Amounts are `int64` minor units plus an asset code (option A).** Exact, fast, native in Go and Postgres.
  An arbitrary-precision decimal buys a ceiling nobody will reach and invites fractions of a minor unit,
  which a ledger must never hold. The ceiling applies to an account's lifetime turnover (ADR-0002 keeps
  cumulative totals); at scale 2 that is about ₹92 quadrillion, far beyond any realistic account.
- **Rounding belongs to the caller, never to the ledger.** Bahi never multiplies, divides or rounds. A producer
  that computes tax or interest rounds to the minor unit and posts an explicit round-off line (for example to
  `5900 Round off`) so the entry balances. A ledger that rounds is inventing money.
- **An asset's scale is immutable.** Changing it would silently revalue every stored amount. More precision
  means a new asset and an explicit conversion entry.
- **Amounts on the wire are base-10 integer strings (W2)**, not JSON numbers, over the full `int64` range.
  JavaScript reads numbers as doubles and silently loses precision above 2^53 − 1; at scale 8 that is only
  about 90 million units. A string costs every client one parse; a number risks a silently wrong balance.
  This departs from the reviewer's W3 recommendation above.
- **Assets are registered per tenant**, with currency codes and scales checked against an ISO 4217 table in
  the binary. One tenant's instruments are never visible to another, and no tenant can register `INR` with
  the wrong scale.
- The sub-decisions in the table above are accepted as proposed: positive amounts with a direction,
  checked arithmetic, aggregates cast back to `bigint`, scale 0 to 8, multi-asset entries balanced per
  asset, decimal text parsed only at the statement-import boundary.

## Consequences

- Positive: amounts are exact end to end; overflow is an error, never a silent wrap; the contract cannot
  corrupt amounts in any client language; rounding policy lives in one visible place per producer.
- Negative / accepted risks: every client converts strings to integers; producers must implement rounding
  and round-off lines themselves; an asset needing more than 8 decimals does not fit; a scale mistake at
  registration can only be fixed by registering a new asset.
- Follow-ups: checked-arithmetic tests at the `int64` boundaries (W1-02); strict string parse/format in the
  money package and the decoder (W1-02, W2-02); ISO 4217 table with a test that `INR` is scale 2.

## How we'll know we were wrong

Proposed signals:

- A needed asset has more than 8 decimal places, or a realistic scenario reaches the turnover ceiling.
- A producer needs to send a fraction of a minor unit (then rounding has leaked into the ledger's
  contract and the boundary with producers needs revisiting, not the type).
- A client reports a mismatched amount that traces to number parsing.
