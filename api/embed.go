// Package api holds the pinned copy of Bahi's public contract: the OpenAPI
// document and the event schemas. The copy is read-only; see README.md.
package api

import "embed"

// Files is the contract, with paths as in this directory, for example
// "events/envelope.schema.json".
//
//go:embed openapi.yaml events examples
var Files embed.FS
