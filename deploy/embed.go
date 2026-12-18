// Package deploy holds the files an operator runs against a database outside
// the goose migrations. Bootstrap embeds deploy/bootstrap.sql so tests can
// run it without knowing where the repository is on disk.
package deploy

import _ "embed" // for //go:embed

// Bootstrap is the content of bootstrap.sql: psql script that creates the
// Bahi database roles. It needs the psql variables listed at its top.
//
//go:embed bootstrap.sql
var Bootstrap []byte
