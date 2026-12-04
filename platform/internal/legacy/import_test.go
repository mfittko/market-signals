package legacy

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const fixtureDDL = `
CREATE TABLE candles (instrument TEXT, granularity TEXT, time TEXT, open REAL, high REAL, low REAL, close REAL, volume REAL);
CREATE TABLE signals (instrument TEXT, granularity TEXT, time TEXT, signal TEXT, price REAL, win_rate REAL, verdict TEXT, reason TEXT, notified INTEGER, kind TEXT);
CREATE TABLE signal_snapshots (instrument TEXT, granularity TEXT, time TEXT, schema_version INTEGER, snapshot TEXT, filter_verdict TEXT, filter_model TEXT, filter_prompt_hash TEXT, context TEXT, filter_prompt_version TEXT);
CREATE TABLE strategies (id INTEGER PRIMARY KEY, name TEXT, version INTEGER, prompt TEXT, spec TEXT, instruments TEXT, created_by TEXT, created_at TEXT, active INTEGER, archived INTEGER, instrument TEXT, granularity TEXT, dedicated INTEGER);
CREATE TABLE bot_trades (id INTEGER PRIMARY KEY, position_id INTEGER, instrument TEXT, side TEXT, notional REAL, units REAL, entry_price REAL, entry_time TEXT, close_price REAL, close_time TEXT, leverage REAL, realized REAL, close_reason TEXT, granularity TEXT);
CREATE TABLE bot_journal (id INTEGER PRIMARY KEY, at TEXT, action TEXT, position_id INTEGER, reason TEXT, context TEXT);
CREATE TABLE portfolio (id INTEGER PRIMARY KEY, starting_balance REAL, cash REAL, halted INTEGER, created_at TEXT);
CREATE TABLE bot_state (key TEXT PRIMARY KEY, value REAL);
CREATE TABLE positions (id INTEGER PRIMARY KEY);
CREATE TABLE chat_threads (id INTEGER PRIMARY KEY, title TEXT, created_at TEXT, instrument TEXT, granularity TEXT);
CREATE TABLE chat_messages (id INTEGER PRIMARY KEY, thread_id INTEGER, role TEXT, content TEXT, context TEXT, created_at TEXT);
CREATE TABLE memories (id INTEGER PRIMARY KEY, content TEXT, weight INTEGER, source TEXT, created_at TEXT, updated_at TEXT, archived INTEGER);
CREATE TABLE gate_prompts (id INTEGER PRIMARY KEY, gate TEXT, version INTEGER, prompt TEXT, created_by TEXT, created_at TEXT, active INTEGER);
CREATE TABLE signal_rechecks (id INTEGER PRIMARY KEY, signal_time TEXT, instrument TEXT, granularity TEXT, at TEXT, verdict TEXT, reason TEXT, prompt_version TEXT);

INSERT INTO candles VALUES ('WTICO/USD','M5','2026-07-22T07:40:00.000000000Z',1,2,1,1.5,10),('WTICO/USD','M5','2026-07-22T07:45:00.000000000Z',1.5,2,1,1.6,NULL),('XAU/USD','M5','2026-07-22T07:40:00.000000000Z',9,9,9,9,1);
INSERT INTO signals VALUES ('WTICO/USD','M5','2026-07-22T07:40:00.000Z','sell',1.5,0.5,'valid','x',1,'supertrend-flip');
INSERT INTO strategies VALUES (1,'wti-s',1,'prompt',NULL,NULL,'manual','2026-07-01T00:00:00.000Z',1,0,'WTICO/USD','M5',1);
INSERT INTO bot_journal VALUES (1,'2026-07-22T08:00:00.000Z','open',7,'go','{"strategyVersion":"abc123"}'),(2,'2026-07-22T09:00:00.000Z','close',7,'done',NULL),(4,'2026-07-22T08:00:00.000Z','decision',NULL,'go','{"strategyName":"wti-s","executed":{"opened":7}}');
INSERT INTO bot_trades VALUES (1,7,'WTICO/USD','long',1000,10,1.5,'2026-07-22T08:00:00.000Z',1.6,'2026-07-22T09:00:00.000Z',20,1.0,'target','M5');
INSERT INTO portfolio VALUES (1,100,101,0,'2026-07-01T00:00:00.000Z');
INSERT INTO chat_threads VALUES (1,'t','2026-07-01T00:00:00.000Z',NULL,NULL);
INSERT INTO chat_messages VALUES (1,1,'user','hi',NULL,'2026-07-01T00:00:00.000Z'),(2,99,'user','orphan',NULL,'2026-07-01T00:00:00.000Z');
`

func fixture(t *testing.T, cash float64) Options {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "candles.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(fixtureDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE portfolio SET cash=?`, cash); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settings, []byte(`{"OPENAI_API_KEY":"never-read","bot":{"bots":{"WTICO/USD|M5":{"enabled":true,"strategyName":"wti-s"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return Options{SQLitePath: path, SettingsPath: settings, SymbolsPath: filepath.Join(dir, "none.json")}
}

var ctx = context.Background()

// onBoth runs test on a fresh SQLite store and on the Postgres store emptied of the imported tables.
func onBoth(t *testing.T, test func(*testing.T, *sql.DB)) {
	t.Run("sqlite", func(t *testing.T) { test(t, testutil.DB(t)) })
	t.Run("postgres", func(t *testing.T) {
		pool := testutil.Pool(t)
		if _, err := pool.Exec(ctx, `TRUNCATE candles, signals, signal_snapshots, strategies, trades, bot_journal, portfolio_account, chat_threads, standing_rules, prompt_versions, rechecks, instruments CASCADE; DELETE FROM agents WHERE legacy_bot`); err != nil {
			t.Fatal(err)
		}
		test(t, queue.New(pool).DB)
	})
}

func count(t *testing.T, d *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := d.QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// imported counts the rows of every table the import writes.
func imported(t *testing.T, d *sql.DB) int {
	t.Helper()
	n := count(t, d, `SELECT count(*) FROM agents WHERE legacy_bot`)
	for _, tbl := range []string{"candles", "signals", "signal_snapshots", "strategies", "trades", "bot_journal", "portfolio_account",
		"chat_threads", "chat_messages", "standing_rules", "prompt_versions", "rechecks", "instruments"} {
		n += count(t, d, `SELECT count(*) FROM `+tbl)
	}
	return n
}

// run calls Run and checks that it recorded exactly one import_runs row with its dry-run flag.
func run(t *testing.T, d *sql.DB, o Options) *Report {
	t.Helper()
	before := count(t, d, `SELECT count(*) FROM import_runs`)
	r, err := Run(ctx, d, o)
	if err != nil {
		t.Fatal(err)
	}
	var dry bool
	if err := d.QueryRowContext(ctx, `SELECT dry_run FROM import_runs ORDER BY id DESC LIMIT 1`).Scan(&dry); err != nil || dry != o.DryRun {
		t.Fatalf("import_runs dry_run %v %v, want %v", dry, err, o.DryRun)
	}
	if n := count(t, d, `SELECT count(*) FROM import_runs`); n != before+1 {
		t.Fatalf("import_runs grew from %d to %d, want one row per run", before, n)
	}
	return r
}

func TestImportIsIdempotentAndChecksTheBooks(t *testing.T) {
	onBoth(t, testImportIsIdempotentAndChecksTheBooks)
}

func testImportIsIdempotentAndChecksTheBooks(t *testing.T, d *sql.DB) {
	// cash 102 does not equal start 100 + realized 1: the books do not reconcile, so nothing may commit
	bad := run(t, d, fixture(t, 102))
	if bad.OK() || bad.Committed {
		t.Fatalf("a mismatch must block the commit: %+v", bad.Invariants)
	}
	if n := imported(t, d); n != 0 {
		t.Fatalf("a blocked import must leave nothing behind, found %d rows", n)
	}

	opts := fixture(t, 101)
	dry := opts
	dry.DryRun = true
	if r := run(t, d, dry); !r.OK() || r.Committed {
		t.Fatalf("dry run: %+v", r)
	}
	if n := imported(t, d); n != 0 {
		t.Fatalf("a dry run must not write, found %d rows", n)
	}

	first := run(t, d, opts)
	if !first.Committed {
		t.Fatalf("first import: %+v", first)
	}
	if first.Tables["candles"].Inserted != 3 || first.Tables["chat_messages"].Source != 1 {
		t.Fatalf("unexpected counts (the orphan message must be left out): %+v", first.Tables)
	}
	if second := run(t, d, opts); !second.Committed {
		t.Fatalf("second import: %+v", second)
	} else {
		for name, tr := range second.Tables {
			if tr.Inserted != 0 {
				t.Fatalf("re-run inserted %d rows into %s", tr.Inserted, name)
			}
		}
	}
	var hash, sname string
	if err := d.QueryRowContext(ctx, `SELECT strategy_hash, strategy_name FROM trades`).Scan(&hash, &sname); err != nil || hash != "abc123" {
		t.Fatalf("trade must link to the strategy version recorded when it opened, got %q %v", hash, err)
	}
	if sname != "wti-s" {
		t.Fatalf("trade must carry the strategy name from the decision entry, the grill looks it up by name; got %q", sname)
	}
	if n := count(t, d, `SELECT count(*) FROM agents WHERE legacy_bot`); n != 1 {
		t.Fatalf("one llm agent per bot, got %d", n)
	}
	var llmOn bool
	var tools string
	if err := d.QueryRowContext(ctx, `SELECT enabled, allowed_tools FROM agents WHERE id='legacy-wtico-usd-m5-llm'`).Scan(&llmOn, &tools); err != nil {
		t.Fatal(err)
	}
	if llmOn {
		t.Fatal("the LLM twin must start disabled so an import never spends money")
	}
	var list []string
	want := []string{"get_snapshot", "get_portfolio", "get_recent_candles", "get_recent_signals", "get_prediction", "schedule_followup"}
	if err := json.Unmarshal([]byte(tools), &list); err != nil || !slices.Equal(list, want) {
		t.Fatalf("allowed_tools %q: %v", tools, err)
	}
}

func TestReimportFollowsNewTradesAndFlagsVersionClashes(t *testing.T) {
	onBoth(t, testReimportFollowsNewTradesAndFlagsVersionClashes)
}

func testReimportFollowsNewTradesAndFlagsVersionClashes(t *testing.T, d *sql.DB) {
	opts := fixture(t, 101)
	if r := run(t, d, opts); !r.Committed {
		t.Fatalf("first import: %+v", r)
	}

	// the live engine closes another trade: cash and realized profit both move
	alterSource(t, opts,
		`INSERT INTO bot_journal VALUES (3,'2026-07-22T10:00:00.000Z','open',8,'go','{"strategyVersion":"abc123"}')`,
		`INSERT INTO bot_trades VALUES (2,8,'WTICO/USD','long',1000,10,1.5,'2026-07-22T10:00:00.000Z',1.7,'2026-07-22T11:00:00.000Z',20,2.0,'target','M5')`,
		`UPDATE portfolio SET cash=103`)
	if r := run(t, d, opts); !r.Committed {
		t.Fatalf("a re-import after a new trade must reconcile and commit: %+v", r.Invariants)
	}
	var cash float64
	if err := d.QueryRowContext(ctx, `SELECT cash FROM portfolio_account WHERE id=1`).Scan(&cash); err != nil || cash != 103 {
		t.Fatalf("cash must follow the source, got %v %v", cash, err)
	}

	// a console edit that took the same name and number must be reported, not skipped silently
	if _, err := d.ExecContext(ctx, `UPDATE strategies SET prompt='console edit' WHERE name='wti-s' AND version=1`); err != nil {
		t.Fatal(err)
	}
	if c := run(t, d, opts); c.OK() || c.Committed {
		t.Fatalf("a version clash must block the commit: %+v", c.Invariants)
	}
}

// alterSource runs statements on the source file of a fixture.
func alterSource(t *testing.T, o Options, qs ...string) {
	t.Helper()
	src, err := sql.Open("sqlite", o.SQLitePath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for _, q := range qs {
		if _, err := src.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAFailingStepReturnsAnErrorAndWritesNothing(t *testing.T) {
	onBoth(t, testAFailingStepReturnsAnErrorAndWritesNothing)
}

func testAFailingStepReturnsAnErrorAndWritesNothing(t *testing.T, d *sql.DB) {
	opts := fixture(t, 101)
	// candles import first, then the signals step fails on the missing table
	alterSource(t, opts, `DROP TABLE signals`)
	if r, err := Run(ctx, d, opts); err == nil {
		t.Fatalf("a failing step must return an error, not a quiet rollback: %+v", r)
	}
	if n := imported(t, d); n != 0 {
		t.Fatalf("a failed import must leave nothing behind, found %d rows", n)
	}
}

func TestAnUnreadableCandleTimeIsSkippedAndNoted(t *testing.T) {
	onBoth(t, testAnUnreadableCandleTimeIsSkippedAndNoted)
}

func testAnUnreadableCandleTimeIsSkippedAndNoted(t *testing.T, d *sql.DB) {
	opts := fixture(t, 101)
	alterSource(t, opts, `INSERT INTO candles VALUES ('WTICO/USD','M5','garbage',1,1,1,1,1)`)
	opts.DryRun = true
	r := run(t, d, opts)
	if got := r.Tables["candles"].Inserted; got != 3 {
		t.Fatalf("the three readable candles must insert, got %d", got)
	}
	if !slices.Contains(r.Notes, "candles: 1 rows skipped for an unreadable time") {
		t.Fatalf("the skip must be noted: %v", r.Notes)
	}
}

func TestSnapshotHoldsTheCommittedStateWhileTheEngineWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	w, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(`CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (1),(2)`); err != nil {
		t.Fatal(err)
	}
	// the engine is mid-write: committed rows sit in the WAL and a transaction is open
	tx, err := w.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(`INSERT INTO t VALUES (3)`); err != nil {
		t.Fatal(err)
	}
	snap, cleanup, err := OpenCopy(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	var n int
	if err := snap.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("the snapshot must hold the committed rows only: %d %v", n, err)
	}
	var mode string
	if err := snap.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode == "wal" {
		t.Fatalf("the snapshot is one self-contained file, journal mode %q %v", mode, err)
	}
}
