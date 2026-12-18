// Package ledger is the pure domain core: entry construction, the per-asset
// balance check, flag rules and the content hash. It never touches the
// database (design §5).
//
// Implemented by W2-05 from the owner's spec in docs/specs/W2-05-domain-rules.md.
package ledger
