// Package ledger is the pure domain core: entry construction, the per-asset
// balance check, limit rules and the content hash. It never touches the
// database or HTTP (design §5); a test checks its imports.
//
// It implements the owner's spec, docs/specs/W2-05-domain-rules.md. Comments
// such as "V5" or "A7" are the ids of that spec's rules.
package ledger
