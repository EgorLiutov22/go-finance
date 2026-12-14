// Package migrations embeds Ledger's Goose SQL migrations.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
