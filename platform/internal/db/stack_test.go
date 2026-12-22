package db_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
)

func TestOpenStackMigratesHoldsTheLockAndReopensWithoutMigratingAgain(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ms.db")
	d, release, err := db.OpenStack(ctx, path, "ms-api 127.0.0.1:9001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTICO/USD', 'WTI', 'commodity')`); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := d.QueryRowContext(ctx, `SELECT name FROM instruments WHERE symbol = 'WTICO/USD'`).Scan(&name); err != nil || name != "WTI" {
		t.Fatalf("read back: name %q, err %v", name, err)
	}

	_, _, err = db.OpenStack(ctx, path, "ms-import")
	if err == nil {
		t.Fatal("second OpenStack succeeded while the first holds the lock")
	}
	for _, want := range []string{fmt.Sprintf("pid %d", os.Getpid()), "ms-api 127.0.0.1:9001"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}

	release()
	release() // a second call does nothing
	if err := d.PingContext(ctx); err == nil {
		t.Fatal("release left the database open")
	}

	d, release, err = db.OpenStack(ctx, path, "ms-import")
	if err != nil {
		t.Fatalf("OpenStack after release: %v", err)
	}
	defer release()
	var version, rows int
	if err := d.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM instruments`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if version != 10 || rows != 1 {
		t.Fatalf("reopen: user_version %d, instruments %d; want 10 and 1", version, rows)
	}
}

func TestOpenStackFreesTheLockWhenOpenFails(t *testing.T) {
	ctx := context.Background()
	// a directory cannot be opened as a database file
	path := t.TempDir()
	if _, _, err := db.OpenStack(ctx, path, "ms-api"); err == nil {
		t.Fatal("OpenStack on a directory succeeded")
	}
	release, err := db.LockStack(path, "ms-api")
	if err != nil {
		t.Fatalf("lock still held after a failed OpenStack: %v", err)
	}
	release()
}

func TestOpenStackFreesTheLockWhenTheSchemaFails(t *testing.T) {
	ctx := context.Background()
	// a file at user_version 0 that already has an agents table makes the schema's CREATE TABLE agents fail
	path := filepath.Join(t.TempDir(), "ms.db")
	d, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE agents (x)`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, _, err := db.OpenStack(ctx, path, "ms-api"); err == nil || !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("OpenStack on a conflicting schema: err %v, want a migrate error", err)
	}
	release, err := db.LockStack(path, "ms-api")
	if err != nil {
		t.Fatalf("lock still held after a failed migration: %v", err)
	}
	release()
}
