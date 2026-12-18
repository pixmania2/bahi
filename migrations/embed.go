// Package migrations embeds the goose SQL migrations, so the migration tool
// and the test harness run exactly the files in this directory, whatever the
// working directory.
package migrations

import "embed"

// FS holds every *.sql file in this directory, at its root.
//
//go:embed *.sql
var FS embed.FS
