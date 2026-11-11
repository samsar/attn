// Package migrations holds the schema of attn.db as goose migrations,
// embedded in the binary and applied in order when the daemon starts.
// Each is applied in a transaction; attn copies the database first
// (internal/store/sqlite, Migrate).
package migrations

import "embed"

// FS holds the migrations.
//
//go:embed *.sql
var FS embed.FS
