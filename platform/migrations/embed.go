// Package migrations embeds the versioned SQLite schema files applied by db.MigrateSQLite.
package migrations

import (
	"embed"
	"io/fs"
)

//go:embed sqlite/*.sql
var sqliteFiles embed.FS

// SQLite holds the SQLite schema files applied by db.MigrateSQLite, at its root.
var SQLite, _ = fs.Sub(sqliteFiles, "sqlite")
