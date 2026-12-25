// Package migrations embeds the authoritative SQL migrations in the binary.
package migrations

import "embed"

// FS holds forward migrations at the root (*.up.sql) and development-only
// rollback scripts under down/. Forward migrations are applied in lexical order.
//
//go:embed *.up.sql down/*.sql
var FS embed.FS
