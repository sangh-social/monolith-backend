// Package migrations holds the numbered SQL migrations, embedded so the program
// can run them wherever its image runs.
package migrations

import "embed"

// FS holds the SQL files.
//
//go:embed *.sql
var FS embed.FS
