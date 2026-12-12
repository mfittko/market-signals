package main

import (
	"bytes"
	"context"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// sqliteSeq stands in for pgSeq on a SQLite source; a table that never got a row has no sqlite_sequence row.
func sqliteSeq(table, _ string) string {
	return `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = '` + table + `'), 0)`
}

func exec(t *testing.T, d *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := d.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func postgresSchema(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := initCopySchema(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

// source returns a SQLite stand-in for the live Postgres: the schema, the Postgres migration record, and rows that
// need the time, bool and JSON conversions, a self-referencing child stored before its parent, a singleton account,
// and an AUTOINCREMENT table whose deleted tail id must not come back.
func source(t *testing.T) *sql.DB {
	t.Helper()
	d := postgresSchema(t)
	exec(t, d, `INSERT INTO standing_rules VALUES('memory:7','rule',2,'chat',0,'2026-01-02T03:04:05.000000Z','2026-01-02T03:04:05.000000Z');
		INSERT INTO prompt_versions VALUES('filter',1,'advice','manual','2026-01-02T03:04:05.000000Z',1)`)
	exec(t, d, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY)`)
	for _, m := range wantMigrations {
		exec(t, d, `INSERT INTO schema_migrations VALUES (?)`, m)
	}
	exec(t, d, `INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools, enabled, created_at)
		VALUES ('a1', 'A', 'WTI', 'M5', 'mock', '["x"]', 0, '2026-01-02T03:04:05.123456Z')`)
	exec(t, d, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'WTI', 'oil')`)
	for i := 0; i < 3; i++ {
		exec(t, d, `INSERT INTO import_runs (source, dry_run, report) VALUES ('s', 0, '{}')`)
	}
	exec(t, d, `DELETE FROM import_runs WHERE id = 3`)
	pos := `INSERT INTO ledger_positions (id, instrument, side, notional, units, entry_price, entry_time, leverage,
		margin, stop, last_mark, last_mark_at, parent_id) VALUES (?, 'WTI', 'long', 100, 1, 70, '2026-01-02T03:04:05.000000Z',
		1, 100, 69, 70, '2026-01-02T03:04:05.000000Z', ?)`
	exec(t, d, pos, 2, nil)
	exec(t, d, pos, 1, 2) // the child has the lower id, so the copy inserts it before its parent
	exec(t, d, `INSERT INTO portfolio_account (id, starting_balance, cash, halted, created_at)
		VALUES (1, 1000, 1000, 1, '2026-01-02T03:04:05.000000Z')`)
	return d
}

// runCopy runs the command against src with MS_DATABASE_URL set.
func runCopy(t *testing.T, src *sql.DB, to string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	getenv := func(k string) string {
		if k == "MS_DATABASE_URL" {
			return "postgres://test"
		}
		return ""
	}
	open := func(string) (*sql.DB, seqSQL, error) { return src, sqliteSeq, nil }
	code := run(context.Background(), []string{"-to", to}, getenv, open, &out, &errOut)
	return code, out.String(), errOut.String()
}

func setAfterCopy(t *testing.T, fn func(context.Context, *sql.Tx, *sql.DB) error) {
	prev := afterCopy
	afterCopy = fn
	t.Cleanup(func() { afterCopy = prev })
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestCopyPrintsEqualPairsKeepsIDsAndSequencesAndMovesThePartialFile(t *testing.T) {
	dir := t.TempDir()
	to := filepath.Join(dir, "ms.db")
	code, out, errOut := runCopy(t, source(t), to)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, errOut, out)
	}
	for _, want := range []string{
		"import_runs: rows postgres=2 sqlite=2, max(id) postgres=2 sqlite=2",
		"ledger_positions: rows postgres=2 sqlite=2, max(id) postgres=2 sqlite=2",
		"portfolio_account: rows postgres=1 sqlite=1, max(id) postgres=1 sqlite=1",
		"settings_revisions: rows postgres=0 sqlite=0, max(revision) postgres=0 sqlite=0",
		"agents: rows postgres=1 sqlite=1\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report misses %q:\n%s", want, out)
		}
	}
	pairs := regexp.MustCompile(`postgres=(\d+) sqlite=(\d+)`).FindAllStringSubmatch(out, -1)
	for _, p := range pairs {
		if p[1] != p[2] {
			t.Errorf("unequal pair %q", p[0])
		}
	}
	if got := strings.Count(out, ": rows postgres="); got != wantTables {
		t.Errorf("report has %d table lines, want %d", got, wantTables)
	}
	if keys := strings.Count(out, ", max("); keys != 15 {
		t.Errorf("report has %d key lines, want 15 (13 AUTOINCREMENT tables and 2 singleton accounts)", keys)
	}
	if got := dirNames(t, dir); !slices.Equal(got, []string{"ms.db"}) {
		t.Errorf("directory holds %v, want only ms.db", got)
	}

	d, err := db.Open(context.Background(), to)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var preserved bool
	if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM standing_rules WHERE id>0 AND source_key='memory:7')
		AND EXISTS(SELECT 1 FROM prompt_versions WHERE id>0 AND gate='filter' AND version=1 AND prompt='advice' AND active=1 AND local=0)`).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("migrated histories: %v, %v", preserved, err)
	}
	var created, tools, enabledType string
	var enabled int
	if err := d.QueryRow(`SELECT created_at, allowed_tools, enabled, typeof(enabled) FROM agents WHERE id = 'a1'`).
		Scan(&created, &tools, &enabled, &enabledType); err != nil {
		t.Fatal(err)
	}
	if created != "2026-01-02T03:04:05.123456Z" || tools != `["x"]` || enabled != 0 || enabledType != "integer" {
		t.Errorf("agent row = %q %q %d %s", created, tools, enabled, enabledType)
	}
	var parent int64
	if err := d.QueryRow(`SELECT parent_id FROM ledger_positions WHERE id = 1`).Scan(&parent); err != nil || parent != 2 {
		t.Errorf("child parent_id = %d, %v; want 2", parent, err)
	}
	var seq int64
	if err := d.QueryRow(`SELECT seq FROM sqlite_sequence WHERE name = 'import_runs'`).Scan(&seq); err != nil || seq != 3 {
		t.Errorf("import_runs sequence = %d, %v; want 3, the deleted tail id", seq, err)
	}
	var next int64
	if err := d.QueryRow(`INSERT INTO import_runs (source, dry_run, report) VALUES ('s', 0, '{}') RETURNING id`).Scan(&next); err != nil || next != 4 {
		t.Errorf("next import_runs id = %d, %v; want 4", next, err)
	}
}

func TestCopyExitsOneAndLeavesNoTargetWhenTheSidesDiffer(t *testing.T) {
	cases := map[string]func(context.Context, *sql.Tx, *sql.DB) error{
		"a target row removed": func(ctx context.Context, _ *sql.Tx, dst *sql.DB) error {
			_, err := dst.ExecContext(ctx, `DELETE FROM instruments WHERE symbol = 'WTI'`)
			return err
		},
		"the source changed between copy and check": func(ctx context.Context, src *sql.Tx, _ *sql.DB) error {
			_, err := src.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('BRENT', 'Brent', 'oil')`)
			return err
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			setAfterCopy(t, change)
			dir := t.TempDir()
			to := filepath.Join(dir, "ms.db")
			code, out, errOut := runCopy(t, source(t), to)
			if code != 1 || !strings.Contains(errOut, "the copy differs from the source") {
				t.Fatalf("exit %d, stderr %q", code, errOut)
			}
			if !regexp.MustCompile(`instruments: rows postgres=(\d) sqlite=(\d)`).MatchString(out) ||
				strings.Contains(out, "instruments: rows postgres=1 sqlite=1") {
				t.Errorf("report does not show the instruments difference:\n%s", out)
			}
			if _, err := os.Stat(to); !os.IsNotExist(err) {
				t.Errorf("a failed copy left %s: %v", to, err)
			}
			if _, err := os.Stat(to + ".partial"); err != nil {
				t.Errorf("a failed copy must keep %s.partial: %v", to, err)
			}
			// the next run refuses until the partial file is deleted
			setAfterCopy(t, func(context.Context, *sql.Tx, *sql.DB) error { return nil })
			code, _, errOut = runCopy(t, source(t), to)
			if code == 0 || !strings.Contains(errOut, to+".partial exists") {
				t.Errorf("rerun: exit %d, stderr %q", code, errOut)
			}
		})
	}
}

func TestCopyExitsOneOnAForeignKeyCheckRow(t *testing.T) {
	setAfterCopy(t, func(ctx context.Context, _ *sql.Tx, dst *sql.DB) error {
		conn, err := dst.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `UPDATE ledger_positions SET parent_id = 99 WHERE id = 1`)
		return err
	})
	to := filepath.Join(t.TempDir(), "ms.db")
	code, _, errOut := runCopy(t, source(t), to)
	if code != 1 || !strings.Contains(errOut, "foreign_key_check: ledger_positions row 1 references a missing ledger_positions row") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Errorf("a failed copy left %s: %v", to, err)
	}
}

func TestCopyKeepsATargetThatAppearedDuringTheCopy(t *testing.T) {
	to := filepath.Join(t.TempDir(), "ms.db")
	setAfterCopy(t, func(context.Context, *sql.Tx, *sql.DB) error {
		return os.WriteFile(to, []byte("keep"), 0o600)
	})
	code, _, errOut := runCopy(t, source(t), to)
	if code != 1 {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
	if b, err := os.ReadFile(to); err != nil || string(b) != "keep" {
		t.Errorf("the target changed: %d bytes, %v", len(b), err)
	}
	if _, err := os.Stat(to + ".partial"); err != nil {
		t.Errorf("a refused move must keep %s.partial: %v", to, err)
	}
}

func TestCopyRefusesAnExistingTargetBeforeItReadsTheURL(t *testing.T) {
	for _, suffix := range []string{"", "-wal", "-shm", ".partial", ".partial-wal", ".partial-shm"} {
		t.Run("ms.db"+suffix, func(t *testing.T) {
			dir := t.TempDir()
			to := filepath.Join(dir, "ms.db")
			if err := os.WriteFile(to+suffix, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			var asked []string
			getenv := func(k string) string { asked = append(asked, k); return "" }
			open := func(string) (*sql.DB, seqSQL, error) { t.Fatal("the source was opened"); return nil, nil, nil }
			var out, errOut bytes.Buffer
			code := run(context.Background(), []string{"-to", to}, getenv, open, &out, &errOut)
			if code == 0 || !strings.Contains(errOut.String(), "refusing: "+to+suffix+" exists") {
				t.Errorf("exit %d, stderr %q", code, errOut.String())
			}
			if len(asked) != 0 {
				t.Errorf("read %v before the refusal", asked)
			}
			if b, err := os.ReadFile(to + suffix); err != nil || string(b) != "keep" {
				t.Errorf("the existing file changed: %q, %v", b, err)
			}
			if got := dirNames(t, dir); !slices.Equal(got, []string{"ms.db" + suffix}) {
				t.Errorf("directory holds %v", got)
			}
		})
	}
	var errOut bytes.Buffer
	code := run(context.Background(), []string{"-to", filepath.Join(t.TempDir(), "ms.db")}, func(string) string { return "" }, nil, &bytes.Buffer{}, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "MS_DATABASE_URL must name") {
		t.Errorf("unset URL: exit %d, stderr %q", code, errOut.String())
	}
}

func TestCopyRefusesASchemaItDoesNotKnow(t *testing.T) {
	cases := []struct {
		name, want string
		change     func(t *testing.T, d *sql.DB)
	}{
		{"a missing migration", "schema_migrations: 015_settings_keys_json.sql is missing", func(t *testing.T, d *sql.DB) {
			exec(t, d, `DELETE FROM schema_migrations WHERE version = '015_settings_keys_json.sql'`)
		}},
		{"an unknown migration", "schema_migrations: unknown migration 016_next.sql", func(t *testing.T, d *sql.DB) {
			exec(t, d, `INSERT INTO schema_migrations VALUES ('016_next.sql')`)
		}},
		{"no migration record", "schema_migrations:", func(t *testing.T, d *sql.DB) {
			exec(t, d, `DROP TABLE schema_migrations`)
		}},
		{"a column only in the source", "table instruments: column extra exists only in Postgres", func(t *testing.T, d *sql.DB) {
			exec(t, d, `ALTER TABLE instruments ADD COLUMN extra TEXT`)
		}},
		{"a column only in the target", "table instruments: column market exists only in SQLite", func(t *testing.T, d *sql.DB) {
			exec(t, d, `ALTER TABLE instruments DROP COLUMN market`)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := source(t)
			c.change(t, src)
			to := filepath.Join(t.TempDir(), "ms.db")
			code, _, errOut := runCopy(t, src, to)
			if code == 0 || !strings.Contains(errOut, c.want) {
				t.Errorf("exit %d, stderr %q, want %q", code, errOut, c.want)
			}
			if _, err := os.Stat(to); !os.IsNotExist(err) {
				t.Errorf("a refused copy left %s: %v", to, err)
			}
		})
	}
}

func TestConvertGivesValuesTheTargetChecksAccept(t *testing.T) {
	d := testutil.DB(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("CET", 3600))
	insert := func(table string, cols []string, vals ...any) {
		t.Helper()
		args, err := convertRow(table, cols, []int{0}, vals)
		if err != nil {
			t.Fatal(err)
		}
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
		exec(t, d, `INSERT INTO `+table+` (`+quoteAll(cols)+`) VALUES (`+marks+`)`, args...)
	}
	insert("agents", []string{"id", "name", "instrument", "granularity", "runtime", "model", "allowed_tools", "enabled", "created_at"},
		"a1", "A", "WTI", "M5", "mock", nil, []byte(`["x"]`), true, at)
	insert("model_spend", []string{"id", "at", "call_site", "provider", "model", "priced_as", "prompt_tokens",
		"completion_tokens", "estimated", "cost_usd", "run_id"},
		int64(7), at, "c", "p", "m", "m", int64(5), int64(6), false, 0.25, nil)
	var created, tools, enabledType string
	var enabled int
	if err := d.QueryRow(`SELECT created_at, allowed_tools, enabled, typeof(enabled) FROM agents`).Scan(&created, &tools, &enabled, &enabledType); err != nil {
		t.Fatal(err)
	}
	if created != "2026-01-02T02:04:05.123456Z" || tools != `["x"]` || enabled != 1 || enabledType != "integer" {
		t.Errorf("agents row = %q %q %d %s", created, tools, enabled, enabledType)
	}
	var cost float64
	var estimated, tokens int64
	if err := d.QueryRow(`SELECT cost_usd, estimated, prompt_tokens FROM model_spend WHERE id = 7 AND run_id IS NULL`).Scan(&cost, &estimated, &tokens); err != nil ||
		cost != 0.25 || estimated != 0 || tokens != 5 {
		t.Errorf("model_spend row = %v %d %d, %v", cost, estimated, tokens, err)
	}
}

func TestConvertRowStopsOnNaNAndUnknownTypesNamingTableColumnAndKey(t *testing.T) {
	cols := []string{"instrument", "granularity", "time", "open"}
	pk := []int{0, 1, 2}
	_, err := convertRow("candles", cols, pk, []any{"WTI", "M5", "2026-01-02T03:04:05.000000Z", math.NaN()})
	if err == nil || err.Error() != "table candles, column open, key WTI,M5,2026-01-02T03:04:05.000000Z: NaN has no SQLite form" {
		t.Errorf("NaN: %v", err)
	}
	_, err = convertRow("candles", cols, pk, []any{"WTI", "M5", "2026-01-02T03:04:05.000000Z", int32(1)})
	if err == nil || !strings.Contains(err.Error(), "column open, key WTI,M5,") || !strings.Contains(err.Error(), "unsupported value type int32") {
		t.Errorf("int32: %v", err)
	}
}

func TestEveryForeignKeyParentTableIsCopiedBeforeItsChild(t *testing.T) {
	d := postgresSchema(t)
	tables, err := targetTables(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	pos := map[string]int{}
	for i, tb := range tables {
		pos[tb.name] = i
	}
	for i, tb := range tables {
		rows, err := d.Query(`SELECT "table" FROM pragma_foreign_key_list(?)`, tb.name)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var parent string
			if err := rows.Scan(&parent); err != nil {
				t.Fatal(err)
			}
			if p, ok := pos[parent]; parent != tb.name && (!ok || p >= i) {
				t.Errorf("%s is copied before its parent %s", tb.name, parent)
			}
		}
		rows.Close()
	}
}
