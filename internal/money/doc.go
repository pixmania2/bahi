// Package money holds assets (a currency or a security with a fixed scale),
// Amount (integer minor units plus an asset code), checked arithmetic, and
// the strict integer-string form amounts take on the wire. Floats are never
// used for money, and nothing here rounds, multiplies or divides (ADR-0008).
package money
