// Package migrations embeds Auth's Goose SQL migrations.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
