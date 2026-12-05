// Package db opens the stack's SQLite file, holds its stack lock and applies the versioned schema.
package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	"github.com/mfittko/market-signals/platform/migrations"
)

// OpenStack opens the stack's SQLite file at path for one process: it takes the stack lock in owner's name, opens
// the file and applies the schema. release closes the database first and then frees the lock; later calls do
// nothing. The caller must keep release until shutdown, because a dropped release lets the GC free the lock.
func OpenStack(ctx context.Context, path, owner string) (*sql.DB, func(), error) {
	unlock, err := LockStack(path, owner)
	if err != nil {
		return nil, nil, err
	}
	d, err := Open(ctx, path)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	if err := MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		d.Close()
		unlock()
		return nil, nil, fmt.Errorf("migrate: %w", err)
	}
	var once sync.Once
	return d, func() {
		once.Do(func() {
			d.Close()
			unlock()
		})
	}, nil
}
