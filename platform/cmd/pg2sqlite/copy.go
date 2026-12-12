package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/migrations"
)

// wantMigrations are the Postgres migrations whose final state migrations/sqlite/001_schema.sql reproduces.
var wantMigrations = []string{
	"001_init.sql", "002_instruments_and_history.sql", "003_shadow_positions.sql", "004_news_triage.sql",
	"005_prediction_tool.sql", "006_run_strategy.sql", "007_settings.sql", "008_ledger.sql", "009_ledger_replay.sql",
	"010_strategy_engine_id.sql", "011_model_spend.sql", "012_claude_code_runtime.sql", "013_alert_delivery.sql",
	"014_json_lists.sql", "015_settings_keys_json.sql",
}

// wantTables is the number of Postgres tables reproduced by 001_schema.sql.
const wantTables = 33

// Migrations 004 and 005 rebuild tables and change their keys. Copy against
// the original Postgres schema before applying the SQLite-only migrations.
func initCopySchema(ctx context.Context, d *sql.DB) error {
	schema, err := fs.ReadFile(migrations.SQLite, "001_schema.sql")
	if err != nil {
		return err
	}
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, string(schema)+"\nPRAGMA user_version=1;")
		return err
	})
}

// seqSQL returns a query on the source that yields the last id the key sequence of table.col handed out.
type seqSQL func(table, col string) string

// pgSeq reads a bigserial sequence; last_value is NULL until the sequence hands out its first id.
func pgSeq(table, col string) string {
	return fmt.Sprintf(`SELECT COALESCE(last_value, 0) FROM pg_sequences `+
		`WHERE format('%%I.%%I', schemaname, sequencename) = pg_get_serial_sequence('%s', '%s')`, table, col)
}

// afterCopy runs between the copy and the check. Tests use it to change one side.
var afterCopy = func(ctx context.Context, src *sql.Tx, dst *sql.DB) error { return nil }

type table struct {
	name    string
	cols    []string // in target schema order
	pk      []string
	intKey  string // the single INTEGER PRIMARY KEY column, or ""
	autoinc bool
}

func q(name string) string { return `"` + name + `"` }

func quoteAll(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = q(n)
	}
	return strings.Join(out, ", ")
}

// copyDB copies every table of src into a new SQLite file at to. It writes <to>.partial and moves it to to only
// after the counts, keys and SQLite checks all pass, so a failed run leaves no file at to.
func copyDB(ctx context.Context, src *sql.DB, seq seqSQL, to string, out io.Writer) error {
	partial := to + ".partial"
	unlock, err := db.LockStack(partial, "ms-pg2sqlite")
	if err != nil {
		return err
	}
	defer unlock()
	dst, err := db.Open(ctx, partial)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := initCopySchema(ctx, dst); err != nil {
		return err
	}
	tables, err := targetTables(ctx, dst)
	if err != nil {
		return err
	}
	// One repeatable-read snapshot serves every read, so a copy beside a running stack is still consistent.
	tx, err := src.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkMigrations(ctx, tx); err != nil {
		return err
	}
	for _, t := range tables {
		if err := checkColumns(ctx, tx, t); err != nil {
			return err
		}
	}
	for _, t := range tables {
		if err := copyTable(ctx, tx, dst, seq, t); err != nil {
			return fmt.Errorf("copy %s: %w", t.name, err)
		}
	}
	if err := db.MigrateSQLite(ctx, dst, migrations.SQLite); err != nil {
		return err
	}
	if err := afterCopy(ctx, tx, dst); err != nil {
		return err
	}
	if err := check(ctx, tx, dst, tables, out); err != nil {
		return err
	}
	var busy, logN, done int
	if err := dst.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logN, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("wal_checkpoint(TRUNCATE) could not finish")
	}
	if err := dst.Close(); err != nil {
		return err
	}
	// Link refuses an existing target, so a file that appeared at to during the copy is never replaced.
	if err := os.Link(partial, to); err != nil {
		return err
	}
	if err := os.Remove(partial); err != nil {
		return fmt.Errorf("the copy is complete at %s, but %s could not be removed: %w", to, partial, err)
	}
	os.Remove(partial + ".lock") // the lock file holds only the holder note; a leftover one blocks nothing
	return nil
}

// targetTables lists the schema's tables in creation order, so every foreign-key parent comes before its child.
func targetTables(ctx context.Context, dst *sql.DB) ([]table, error) {
	rows, err := dst.QueryContext(ctx,
		`SELECT name, sql FROM sqlite_schema WHERE type = 'table' AND substr(name, 1, 7) <> 'sqlite_' ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var tables []table
	for rows.Next() {
		var t table
		var ddl string
		if err := rows.Scan(&t.name, &ddl); err != nil {
			rows.Close()
			return nil, err
		}
		t.autoinc = strings.Contains(ddl, "AUTOINCREMENT")
		tables = append(tables, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(tables) != wantTables {
		return nil, fmt.Errorf("the SQLite schema has %d tables, want %d", len(tables), wantTables)
	}

	for i := range tables {
		t := &tables[i]
		rows, err := dst.QueryContext(ctx, `SELECT name, type, pk FROM pragma_table_info(?) ORDER BY cid`, t.name)
		if err != nil {
			return nil, err
		}
		pk := map[int]string{}
		var intPK bool
		for rows.Next() {
			var name, typ string
			var n int
			if err := rows.Scan(&name, &typ, &n); err != nil {
				rows.Close()
				return nil, err
			}
			t.cols = append(t.cols, name)
			if n > 0 {
				pk[n] = name
				intPK = strings.EqualFold(typ, "INTEGER")
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for n := 1; n <= len(pk); n++ {
			t.pk = append(t.pk, pk[n])
		}
		if len(t.pk) == 0 {
			return nil, fmt.Errorf("table %s has no primary key", t.name)
		}
		if len(t.pk) == 1 && intPK {
			t.intKey = t.pk[0]
		}
	}
	return tables, nil
}

func checkMigrations(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("schema_migrations: %w", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return err
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, w := range wantMigrations {
		if !slices.Contains(got, w) {
			return fmt.Errorf("schema_migrations: %s is missing", w)
		}
	}
	for _, g := range got {
		if !slices.Contains(wantMigrations, g) {
			return fmt.Errorf("schema_migrations: unknown migration %s", g)
		}
	}
	return nil
}

func checkColumns(ctx context.Context, tx *sql.Tx, t table) error {
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+q(t.name)+` LIMIT 0`)
	if err != nil {
		return fmt.Errorf("table %s: %w", t.name, err)
	}
	cols, err := rows.Columns()
	rows.Close()
	if err != nil {
		return err
	}
	for _, c := range t.cols {
		if !slices.Contains(cols, c) {
			return fmt.Errorf("table %s: column %s exists only in SQLite", t.name, c)
		}
	}
	for _, c := range cols {
		if !slices.Contains(t.cols, c) {
			return fmt.Errorf("table %s: column %s exists only in Postgres", t.name, c)
		}
	}
	return nil
}

// copyTable copies one table in one write transaction. Foreign keys are checked at its commit, so a row may
// reference a later row of the same table.
func copyTable(ctx context.Context, src *sql.Tx, dst *sql.DB, seq seqSQL, t table) error {
	var pkIdx []int
	for _, p := range t.pk {
		pkIdx = append(pkIdx, slices.Index(t.cols, p))
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(t.cols)), ", ")
	return db.Write(ctx, dst, func(w *sql.Tx) error {
		if _, err := w.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
			return err
		}
		ins, err := w.PrepareContext(ctx, `INSERT INTO `+q(t.name)+` (`+quoteAll(t.cols)+`) VALUES (`+marks+`)`)
		if err != nil {
			return err
		}
		defer ins.Close()
		rows, err := src.QueryContext(ctx, `SELECT `+quoteAll(t.cols)+` FROM `+q(t.name)+` ORDER BY `+quoteAll(t.pk))
		if err != nil {
			return err
		}
		defer rows.Close()
		vals := make([]any, len(t.cols))
		ptrs := make([]any, len(t.cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			args, err := convertRow(t.name, t.cols, pkIdx, vals)
			if err != nil {
				return err
			}
			if _, err := ins.ExecContext(ctx, args...); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		if !t.autoinc {
			return nil
		}
		// The sequence, not the largest copied id, holds the ids of deleted tail rows, which must never come back.
		var last int64
		if err := src.QueryRowContext(ctx, seq(t.name, t.intKey)).Scan(&last); err != nil {
			return fmt.Errorf("sequence of %s.%s: %w", t.name, t.intKey, err)
		}
		res, err := w.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = ? WHERE name = ?`, last, t.name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			_, err = w.ExecContext(ctx, `INSERT INTO sqlite_sequence (name, seq) VALUES (?, ?)`, t.name, last)
		}
		return err
	})
}

// convertRow converts one source row into values the target CHECKs accept. An error names the table, column and key.
func convertRow(table string, cols []string, pkIdx []int, vals []any) ([]any, error) {
	out := make([]any, len(vals))
	for i, v := range vals {
		c, err := convert(v)
		if err != nil {
			key := make([]string, len(pkIdx))
			for j, k := range pkIdx {
				key[j] = fmt.Sprint(vals[k])
			}
			return nil, fmt.Errorf("table %s, column %s, key %s: %w", table, cols[i], strings.Join(key, ","), err)
		}
		out[i] = c
	}
	return out, nil
}

func convert(v any) (any, error) {
	switch x := v.(type) {
	case nil, int64, string:
		return x, nil
	case float64:
		// SQLite would store NaN as NULL, which silently changes the value.
		if math.IsNaN(x) {
			return nil, errors.New("NaN has no SQLite form")
		}
		return x, nil
	case time.Time:
		return db.TS(x), nil
	case bool:
		if x {
			return int64(1), nil
		}
		return int64(0), nil
	case []byte:
		return string(x), nil
	}
	return nil, fmt.Errorf("unsupported value type %T", v)
}

// check prints the row counts and the largest INTEGER PRIMARY KEY of both sides per table, and fails on any
// difference, on an integrity_check result other than ok, and on any foreign_key_check row.
func check(ctx context.Context, src *sql.Tx, dst *sql.DB, tables []table, out io.Writer) error {
	same := true
	for _, t := range tables {
		var pgN, sqN int64
		count := `SELECT count(*) FROM ` + q(t.name)
		if err := src.QueryRowContext(ctx, count).Scan(&pgN); err != nil {
			return err
		}
		if err := dst.QueryRowContext(ctx, count).Scan(&sqN); err != nil {
			return err
		}
		line := fmt.Sprintf("%s: rows postgres=%d sqlite=%d", t.name, pgN, sqN)
		same = same && pgN == sqN
		if t.intKey != "" {
			var pgK, sqK int64
			maxQ := `SELECT COALESCE(max(` + q(t.intKey) + `), 0) FROM ` + q(t.name)
			if err := src.QueryRowContext(ctx, maxQ).Scan(&pgK); err != nil {
				return err
			}
			if err := dst.QueryRowContext(ctx, maxQ).Scan(&sqK); err != nil {
				return err
			}
			line += fmt.Sprintf(", max(%s) postgres=%d sqlite=%d", t.intKey, pgK, sqK)
			same = same && pgK == sqK
		}
		fmt.Fprintln(out, line)
	}
	if !same {
		return errors.New("the copy differs from the source")
	}
	var res []string
	rows, err := dst.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return err
		}
		res = append(res, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(res) != 1 || res[0] != "ok" {
		return fmt.Errorf("integrity_check: %s", strings.Join(res, "; "))
	}
	rows, err = dst.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var tbl string
		var rowid sql.NullInt64
		var parent string
		var fkid int
		if err := rows.Scan(&tbl, &rowid, &parent, &fkid); err != nil {
			return err
		}
		return fmt.Errorf("foreign_key_check: %s row %v references a missing %s row", tbl, rowid.Int64, parent)
	}
	return rows.Err()
}
