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

// StoreOldOwnerFlags stores the four job owner flags of an older store as one settings revision. The settings schema
// no longer holds these keys, so settings.Write refuses them.
func StoreOldOwnerFlags(t testing.TB, d *sql.DB, owner string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO settings_revisions (source, keys)
			VALUES ('operator', '["jobOwner.alerts","jobOwner.bot","jobOwner.candles","jobOwner.news"]');
		INSERT INTO settings (key, value, revision) SELECT k.value, json_quote(?), (SELECT max(revision) FROM settings_revisions)
			FROM json_each('["jobOwner.alerts","jobOwner.bot","jobOwner.candles","jobOwner.news"]') k`, owner); err != nil {
		t.Fatal(err)
	}
}
