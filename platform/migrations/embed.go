// Package migrations embeds the versioned SQL files applied by db.Migrate and db.MigrateSQLite.
package migrations

import (
	"embed"
	"io/fs"
)

//go:embed *.sql
var FS embed.FS

//go:embed sqlite/*.sql
var sqliteFiles embed.FS

// SQLite holds the SQLite schema files applied by db.MigrateSQLite, at its root.
var SQLite, _ = fs.Sub(sqliteFiles, "sqlite")
