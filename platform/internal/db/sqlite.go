package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// tsLayout is the one stored time format: UTC with microseconds, 27 characters, so text order is time order.
const tsLayout = "2006-01-02T15:04:05.000000Z"

// EscapePath escapes path for a file: URI. A raw '?', '#' or '%' would end or decode the file name.
func EscapePath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(path)
}

// Open opens the SQLite file at path. Every connection gets the pragmas, and every write transaction starts with
// BEGIN IMMEDIATE, so writes are serial. synchronous keeps its default, FULL, because the store holds the ledger.
// recursive_triggers is on so a REPLACE that removes a row fires its BEFORE DELETE trigger, which keeps snapshots
// immutable.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	d, err := sql.Open("sqlite", "file:"+EscapePath(path)+
		"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=recursive_triggers(1)"+
		"&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	if err := d.PingContext(ctx); err != nil {
		d.Close()
		return nil, fmt.Errorf("sqlite %s: %w", path, err)
	}
	return d, nil
}

// writeMu makes the writes of this process serial, so they never wait on each other's SQLite write lock. It holds
// while one process writes the store; a second writing process relies on BEGIN IMMEDIATE and busy_timeout. fn must not call Write again.
var writeMu sync.Mutex

// Write runs fn in one write transaction. It commits when fn returns nil and rolls back otherwise.
func Write(ctx context.Context, d *sql.DB, fn func(*sql.Tx) error) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Rollback also runs when fn panics, so the write lock is never left held; after Commit it is a no-op.
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// TS formats t for a TIMESTAMP column. A column's CHECK refuses any other form.
func TS(t time.Time) string {
	return t.UTC().Format(tsLayout)
}

// SchemaNewer reports whether a newer version of the program migrated d: its user_version is above the number of files.
// MigrateSQLite accepts such a database, because the files are numbered without gaps.
func SchemaNewer(ctx context.Context, d *sql.DB, files fs.FS) (bool, error) {
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return false, err
	}
	var version int
	err = d.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version)
	return version > len(names), err
}

// MigrateSQLite applies each NNN_*.sql file of files whose number is above PRAGMA user_version, in name order.
// Each file runs in one write transaction that reads and sets user_version, so concurrent starters apply it once.
func MigrateSQLite(ctx context.Context, d *sql.DB, files fs.FS) error {
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for i, name := range names {
		n, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return fmt.Errorf("migration %s: the name must start with its number: %w", name, err)
		}
		// user_version holds one number, so a gap or a duplicate would skip a file without notice.
		if n != i+1 {
			return fmt.Errorf("migration %s: want number %d, the files must be numbered 1, 2, 3 without gaps", name, i+1)
		}
		sqlText, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		err = Write(ctx, d, func(tx *sql.Tx) error {
			var current int
			if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
				return err
			}
			if n <= current {
				return nil
			}
			if _, err := tx.ExecContext(ctx, string(sqlText)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, n))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	return nil
}
