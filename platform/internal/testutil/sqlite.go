// Package testutil gives tests a migrated database: DB gives each test its own SQLite file.
package testutil

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/migrations"
)

// migrated holds the bytes of a migrated database file. The migrations run once for each test binary, because they take
// most of the time of a small test under the race detector.
var migrated = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "testdb")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, path := context.Background(), filepath.Join(dir, "test.db")
	d, err := db.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		d.Close()
		return nil, err
	}
	// the close of the last connection moves the write-ahead log into the file
	if err := d.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// DB returns a migrated SQLite database on a fresh file under t.TempDir. It needs no service, so tests may run in
// parallel.
func DB(t testing.TB) *sql.DB {
	t.Helper()
	file, err := migrated()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// StoreSettings stores settings without the checks of settings.Write, as an older or changed store can hold them.
func StoreSettings(t testing.TB, d *sql.DB, values map[string]any) {
	t.Helper()
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO settings_revisions (source, keys) SELECT 'api', json_group_array(key) FROM json_each($1)`,
		`INSERT INTO settings (key, value, revision) SELECT key, $1 -> fullkey, (SELECT max(revision) FROM settings_revisions) FROM json_each($1)
			WHERE true ON CONFLICT (key) DO UPDATE SET value = excluded.value, revision = excluded.revision`,
	} {
		if _, err := d.Exec(q, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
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
