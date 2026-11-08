// Package migrations embeds the goose SQL migrations, so code and tests can
// migrate a database without the files on disk.
package migrations

import "embed"

// FS holds the migration files at its root.
//
//go:embed *.sql
var FS embed.FS
