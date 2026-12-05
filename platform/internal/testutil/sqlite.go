// Package testutil gives tests a migrated database: DB gives each test its own SQLite file.
package testutil

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/migrations"
)

// DB returns a migrated SQLite database on a fresh file under t.TempDir. It needs no service, so tests may run in
// parallel.
func DB(t testing.TB) *sql.DB {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	return d
}
