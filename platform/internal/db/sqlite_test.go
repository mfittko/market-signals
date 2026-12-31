package db_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

const tsGlob = `'[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'`

// schemaColumns is every table of the Postgres migrations 001 to 015 in its final state, then the tables of the
// later SQLite migrations.
var schemaColumns = map[string][]string{
	"agents":             {"id", "name", "instrument", "granularity", "runtime", "model", "strategy_name", "allowed_tools", "budgets", "enabled", "created_at", "legacy_bot"},
	"sessions":           {"id", "agent_id", "notes", "created_at"},
	"snapshots":          {"id", "idem_key", "instrument", "granularity", "event", "source", "payload", "digest", "taken_at"},
	"runs":               {"id", "agent_id", "session_id", "snapshot_id", "trigger", "status", "attempts_made", "max_attempts", "followups_used", "cancel_requested", "run_after", "wait_reason", "wait_until", "stop_reason", "proposal", "validation", "legacy_decision", "comparison", "usage", "created_at", "updated_at", "finished_at", "strategy"},
	"attempts":           {"id", "run_id", "attempt_no", "worker_id", "fence", "status", "lease_expires_at", "pending_wait", "tool_calls", "started_at", "ended_at", "error", "usage"},
	"run_events":         {"id", "run_id", "attempt_id", "kind", "payload", "at"},
	"watch_audit":        {"watch_id", "bar_time", "candle", "decision", "inputs"},
	"watch_triggers":     {"id", "watch_id", "instrument", "granularity", "bar_time", "signal", "arrived_at"},
	"watches":            {"id", "instrument", "opened_at", "deadline", "hard_deadline", "state", "outcome", "held_back"},
	"workers":            {"id", "runtimes", "capabilities", "last_seen"},
	"instruments":        {"symbol", "name", "market", "created_at", "source", "provider_symbol", "kind"},
	"candles":            {"instrument", "granularity", "time", "open", "high", "low", "close", "volume"},
	"candle_spreads":     {"instrument", "granularity", "time", "spread"},
	"signals":            {"instrument", "granularity", "time", "kind", "signal", "price", "win_rate", "verdict", "reason", "notified"},
	"signal_snapshots":   {"instrument", "granularity", "time", "schema_version", "snapshot", "filter_verdict", "filter_model", "filter_prompt_hash", "filter_prompt_version", "context"},
	"strategies":         {"name", "version", "prompt", "spec", "instruments", "created_by", "created_at", "active", "archived", "instrument", "granularity", "dedicated", "engine_id"},
	"trades":             {"source_key", "position_id", "instrument", "granularity", "side", "notional", "units", "entry_price", "entry_time", "close_price", "close_time", "leverage", "realized", "close_reason", "strategy_hash", "strategy_name"},
	"bot_journal":        {"source_key", "at", "action", "position_id", "reason", "context"},
	"portfolio_account":  {"id", "starting_balance", "cash", "halted", "peak_equity", "created_at"},
	"chat_threads":       {"source_key", "title", "instrument", "granularity", "created_at"},
	"chat_messages":      {"source_key", "thread_key", "role", "content", "context", "created_at"},
	"standing_rules":     {"id", "source_key", "content", "weight", "source", "archived", "created_at", "updated_at"},
	"prompt_versions":    {"id", "gate", "version", "prompt", "created_by", "created_at", "active", "engine_id", "local"},
	"predictions":        {"id", "engine_id", "instrument", "granularity", "candle_time", "forming", "price", "horizon_bars", "asked_at", "provider", "model", "action", "probabilities", "confidence", "quality", "trend_confirmed", "latency_ms", "state"},
	"rechecks":           {"source_key", "instrument", "granularity", "signal_time", "at", "verdict", "reason", "prompt_version"},
	"import_runs":        {"id", "started_at", "source", "dry_run", "report"},
	"shadow_positions":   {"id", "agent_id", "run_id", "instrument", "granularity", "side", "notional", "entry_price", "entry_time", "initial_stop", "stop", "target", "plan", "bars_held", "best", "last_close", "last_bar_time", "last_fired", "status", "exit_price", "exit_time", "exit_reason", "realized", "wakes", "failed_wakes", "needs_attention", "created_at"},
	"position_events":    {"id", "position_id", "at", "kind", "payload"},
	"news_triage":        {"instrument", "title", "title_en", "relevant", "url", "summary", "summarized_at", "created_at"},
	"settings_revisions": {"revision", "source", "keys", "created_at"},
	"settings":           {"key", "value", "revision"},
	"ledger_account":     {"id", "starting_balance", "cash", "halted", "created_at", "peak_equity"},
	"ledger_positions":   {"id", "instrument", "side", "notional", "units", "entry_price", "entry_time", "leverage", "margin", "stop", "target", "last_mark", "last_mark_at", "granularity", "parent_id", "closed_at", "last_judged_at"},
	"ledger_trades":      {"id", "position_id", "instrument", "side", "notional", "units", "entry_price", "entry_time", "close_price", "close_time", "leverage", "realized", "close_reason", "granularity"},
	"ledger_journal":     {"id", "at", "action", "position_id", "reason", "context", "idempotency_key"},
	"ledger_requests":    {"idempotency_key", "op", "target_id", "position_id", "created_at", "mark_halted"},
	"model_spend":        {"id", "at", "call_site", "provider", "model", "priced_as", "prompt_tokens", "completion_tokens", "estimated", "cost_usd", "run_id"},
	"alert_deliveries":   {"alert_id", "adapter", "event", "status", "attempts", "next_attempt_at", "last_error", "created_at", "updated_at"},
	"cycle_cursor":       {"granularity", "minutes", "bucket", "started_at", "finished_at", "outcome", "detail"},

	// SQLite migration 003
	"news":                       {"instrument", "source", "title", "time", "summary", "url", "tone", "themes", "escalation", "fetched_at", "provider"},
	"news_provider_state":        {"provider", "instrument", "last_attempt_at", "last_success_at", "disabled_reason", "disabled_until", "requests_used"},
	"news_provider_observations": {"instrument", "provider", "provider_item_id", "canonical_url", "normalized_title", "publisher", "source_uri", "event_uri", "published_at", "first_seen_at", "is_duplicate", "sentiment"},

	// SQLite migration 010
	"alert_rules":      {"id", "version", "instrument", "timeframe", "conditions", "cooldown_bars", "mode", "expires_at", "muted", "evaluated_to", "reason"},
	"alert_rule_fires": {"rule_id", "bar_time", "close"},

	// SQLite migration 012
	"strategy_reviews": {"due_at", "reviewed_at", "balance_reset_at", "entries"},

	// SQLite migration 013
	"copilot_actions": {"id", "at", "source", "action", "object", "old_value", "new_value", "reverses"},

	// SQLite migration 015
	"alpaca_orders": {"id", "account_id", "kind", "symbol", "side", "quantity", "type", "time_in_force", "state", "sent_at", "send_until", "alpaca_id", "status", "filled_quantity", "average_price", "filled_at", "reason"},
	"alpaca_stops":  {"id", "account_id", "started_at", "difference", "ended_at"},

	// SQLite migration 019
	"login_factors":  {"user", "secret", "session_key", "recovery_hash", "last_step", "wrong_codes", "first_wrong_at"},
	"login_passkeys": {"id", "user", "host", "public_key", "created_at"},
}

// wantTimeColumns is the 51 timestamptz columns of the Postgres migrations 001 to 015 plus the 2 of SQLite migration 002,
// the 7 of SQLite migration 003, the 3 of SQLite migration 010, the 3 of SQLite migration 012, the one of SQLite migration 013,
// the 5 of SQLite migration 015 and the 2 of SQLite migration 019.
const wantTimeColumns = 74

func TestSQLiteConnectionsCarryThePragmas(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var conns []*sql.Conn
	for range 3 {
		c, err := d.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	for i, c := range conns {
		var fk, busy, syncMode int
		var journal string
		for q, dst := range map[string]any{
			`PRAGMA foreign_keys`: &fk, `PRAGMA journal_mode`: &journal, `PRAGMA busy_timeout`: &busy, `PRAGMA synchronous`: &syncMode,
		} {
			if err := c.QueryRowContext(ctx, q).Scan(dst); err != nil {
				t.Fatalf("conn %d %s: %v", i, q, err)
			}
		}
		if fk != 1 || journal != "wal" || busy != 10000 || syncMode != 2 {
			t.Fatalf("conn %d: foreign_keys=%d journal_mode=%s busy_timeout=%d synchronous=%d", i, fk, journal, busy, syncMode)
		}
	}
}

func TestSQLiteSchemaAppliesOnceAndCompletely(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}

	rows, err := d.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string]string{}
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		tables[name] = ddl
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for name := range tables {
		got = append(got, name)
	}
	for name := range schemaColumns {
		want = append(want, name)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("tables:\n got %v\nwant %v", got, want)
	}

	timeColumns := 0
	for table, wantCols := range schemaColumns {
		var cols []string
		crow, err := d.QueryContext(ctx, `SELECT name, type FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatal(err)
		}
		for crow.Next() {
			var name, typ string
			if err := crow.Scan(&name, &typ); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, name)
			if typ == "TIMESTAMP" {
				timeColumns++
				if !strings.Contains(tables[table], "CHECK ("+name+" GLOB "+tsGlob+")") {
					t.Errorf("%s.%s has no time-format CHECK", table, name)
				}
			}
		}
		crow.Close()
		if !slices.Equal(cols, wantCols) {
			t.Errorf("%s columns:\n got %v\nwant %v", table, cols, wantCols)
		}
	}
	if timeColumns != wantTimeColumns {
		t.Errorf("TIMESTAMP columns: got %d, want %d", timeColumns, wantTimeColumns)
	}

	for _, idx := range []string{"runs_claim_idx", "attempts_lease_idx", "shadow_positions_one_open"} {
		var partial int
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ? AND sql LIKE '% WHERE %'`, idx).Scan(&partial); err != nil {
			t.Fatal(err)
		}
		if partial != 1 {
			t.Errorf("partial index %s is missing", idx)
		}
	}

	// SQLite lets NULL into a TEXT PRIMARY KEY unless the column says NOT NULL; Postgres never does.
	if _, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES (NULL, 'x', 'x')`); err == nil {
		t.Error("a NULL text primary key was accepted")
	}

	// Constraints the Postgres migrations reached through DROP CONSTRAINT and type changes.
	for _, c := range []struct {
		q  string
		ok bool
	}{
		{`INSERT INTO settings_revisions (source, keys) VALUES ('api', '[]')`, false},
		{`INSERT INTO settings_revisions (source, keys) VALUES ('api', '["a"]')`, true},
		{`INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools) VALUES ('a1', 'a', 'WTI', 'M5', 'claude-code', '[]')`, true},
		{`INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest) VALUES ('m1', 'WTI', 'M5', 'signal', 'monitor', '{}', 'x')`, true},
	} {
		if _, err := d.ExecContext(ctx, c.q); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want accepted = %v", c.q, err, c.ok)
		}
	}

	// The schema has no IF NOT EXISTS, so a second application would fail on the first CREATE TABLE.
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		t.Fatalf("second run: %v", err)
	}
	var version int
	if err := d.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 20 {
		t.Fatalf("user_version = %d, want 20", version)
	}
	for files, want := range map[int]bool{18: true, 19: true, 20: false} {
		if newer, err := db.SchemaNewer(ctx, d, migrationsThrough(t, files)); err != nil || newer != want {
			t.Errorf("a program with %d migrations: newer = %v, want %v (%v)", files, newer, want, err)
		}
	}
}

// migrationsThrough is the first n migrations.
func migrationsThrough(t *testing.T, n int) fs.FS {
	t.Helper()
	names, err := fs.Glob(migrations.SQLite, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{}
	for _, name := range names[:n] {
		data, err := fs.ReadFile(migrations.SQLite, name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	return files
}

func TestSQLiteWatchRulesApplyToADatabaseAtTen(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "ten.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	migrate := func(files fs.FS, want int) {
		t.Helper()
		if err := db.MigrateSQLite(ctx, d, files); err != nil {
			t.Fatal(err)
		}
		var version int
		if err := d.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != want {
			t.Fatalf("version %d, want %d (%v)", version, want, err)
		}
	}
	migrate(migrationsThrough(t, 10), 10)
	if _, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'Oil', 'commodities')`); err != nil {
		t.Fatal(err)
	}
	migrate(migrationsThrough(t, 11), 11)
	var instruments, violations int
	if err := d.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM instruments), (SELECT count(*) FROM pragma_foreign_key_check)`).
		Scan(&instruments, &violations); err != nil || instruments != 1 || violations != 0 {
		t.Fatalf("%d instruments, %d foreign key violations (%v)", instruments, violations, err)
	}

	const at = "2026-01-05T10:06:00.000000Z"
	outcomes := []string{"", "lifetime", "retraced", "unconfirmed", "reversal", "exhausted", "other"}
	for state, accepted := range map[string][]string{
		"open": {""}, "waiting for data": {""}, "discarded": {"lifetime", "retraced", "unconfirmed"},
		"concluded": {"reversal", "exhausted"}, "other": nil,
	} {
		for _, outcome := range outcomes {
			_, err := d.ExecContext(ctx, `INSERT INTO watches(instrument,opened_at,deadline,hard_deadline,state,outcome)
				VALUES(?,?,?,?,?,?)`, state, at, at, at, state, outcome)
			if (err == nil) != slices.Contains(accepted, outcome) {
				t.Errorf("state %q with outcome %q: err = %v", state, outcome, err)
			}
		}
	}
	// One instrument has one active watch next to any number of ended ones.
	for _, c := range []struct {
		state, outcome string
		ok             bool
	}{{"concluded", "reversal", true}, {"discarded", "lifetime", true}, {"open", "", true}, {"waiting for data", "", false}} {
		_, err := d.ExecContext(ctx, `INSERT INTO watches(instrument,opened_at,deadline,hard_deadline,state,outcome)
			VALUES('WTI',?,?,?,?,?)`, at, at, at, c.state, c.outcome)
		if (err == nil) != c.ok {
			t.Errorf("%s watch: err = %v, want accepted = %v", c.state, err, c.ok)
		}
	}
	for i, signal := range []any{"buy", "sell", "", nil} {
		_, err := d.ExecContext(ctx, `INSERT INTO watch_triggers(instrument,granularity,bar_time,signal,arrived_at) VALUES(?,'M1',?,?,?)`,
			i, at, signal, at)
		if (err == nil) != (i < 2) {
			t.Errorf("trigger signal %v: err = %v", signal, err)
		}
	}
}

func TestSQLiteStrategyReviewsApplyToADatabaseAtEleven(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "eleven.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := db.MigrateSQLite(ctx, d, migrationsThrough(t, 11)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'Oil', 'commodities')`); err != nil {
		t.Fatal(err)
	}
	if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	var version, instruments int
	if err := d.QueryRowContext(ctx, `SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM instruments)`).
		Scan(&version, &instruments); err != nil || version != 20 || instruments != 1 {
		t.Fatalf("version %d, %d instruments (%v)", version, instruments, err)
	}
	const due, next = "2026-01-10T06:00:00.000000Z", "2026-01-17T06:00:00.000000Z"
	for _, c := range []struct {
		name                string
		due, reset, entries any
		ok                  bool
	}{
		{"no reset", due, nil, "[]", true},
		{"same due time", due, nil, "[]", false},
		{"no due time", nil, nil, "[]", false},
		{"other time format", next, "2026-01-10", "[]", false},
		{"no JSON", next, nil, "x", false},
		{"with a reset", next, due, "[]", true},
	} {
		_, err := d.ExecContext(ctx, `INSERT INTO strategy_reviews VALUES (?,?,?,?)`, c.due, due, c.reset, c.entries)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want accepted = %v", c.name, err, c.ok)
		}
	}
}

func TestSQLiteAlpacaTablesApplyWholeAndKeepTheirRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fourteen.db")
	start := func(files fs.FS) (*sql.DB, error) {
		t.Helper()
		d, err := db.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		return d, db.MigrateSQLite(ctx, d, files)
	}
	state := func(d *sql.DB) (version, tables int) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM sqlite_master WHERE name LIKE 'alpaca%')`).
			Scan(&version, &tables); err != nil {
			t.Fatal(err)
		}
		return
	}
	with := func(name, text string) fs.FS {
		files := migrationsThrough(t, 20).(fstest.MapFS)
		old := ""
		if f := files[name]; f != nil {
			old = string(f.Data)
		}
		files[name] = &fstest.MapFile{Data: []byte(old + text)}
		return files
	}

	// the program ends in the middle of the migration
	d, err := start(with("015_alpaca.sql", "\nCREATE TABLE alpaca_stops (x);"))
	if v, tables := state(d); err == nil || v != 14 || tables != 0 {
		t.Fatalf("after a failed migration: version %d, %d tables and indexes, %v", v, tables, err)
	}
	d.Close()
	if d, err = start(migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	if v, tables := state(d); v != 20 || tables != 3 {
		t.Fatalf("after the next start: version %d, %d tables and indexes", v, tables)
	}
	const at = "2026-01-05T15:30:00.000000Z"
	stop := `INSERT INTO alpaca_stops (account_id, started_at, difference, ended_at) VALUES (?, ?, 'x', ?)`
	for i, c := range []struct {
		account string
		ended   any
		ok      bool
	}{{"a", nil, true}, {"a", nil, false}, {"a", at, true}, {"b", nil, true}} {
		if _, err := d.ExecContext(ctx, stop, c.account, at, c.ended); (err == nil) != c.ok {
			t.Errorf("stop %d: err = %v, want accepted = %v", i, err, c.ok)
		}
	}
	for i, c := range []struct {
		id    any
		state string
		ok    bool
	}{{"ms-1", "known", true}, {"ms-1", "known", false}, {nil, "known", false}, {"ms-2", "other", false}} {
		if _, err := d.ExecContext(ctx, `INSERT INTO alpaca_orders (id, account_id, kind, symbol, side, quantity, type, time_in_force, state, send_until, filled_quantity)
			VALUES (?, 'a', 'test', 'SPY', 'buy', '1', 'market', 'day', ?, ?, '0.123456789')`, c.id, c.state, at); (err == nil) != c.ok {
			t.Errorf("order %d: err = %v, want accepted = %v", i, err, c.ok)
		}
	}
	for name, files := range map[string]fs.FS{"a second start": migrations.SQLite, "a rebuild": migrationsThrough(t, 20), "a later version": with("021_later.sql", "CREATE TABLE later (x INTEGER);")} {
		d.Close()
		if d, err = start(files); err != nil {
			t.Fatal(name, err)
		}
		var orders, open int
		if err := d.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM alpaca_orders WHERE id = 'ms-1' AND state = 'known' AND filled_quantity = '0.123456789'),
			(SELECT count(*) FROM alpaca_stops WHERE ended_at IS NULL)`).Scan(&orders, &open); err != nil || orders != 1 || open != 2 {
			t.Fatalf("after %s: %d orders and %d open stops, %v", name, orders, open, err)
		}
	}
}

// The instruments of a database at 13 get the present source. The program of 13 still starts and works on the new table,
// a later version keeps each source, and no write changes a source.
func TestSQLiteInstrumentSourceAppliesToADatabaseAtThirteen(t *testing.T) {
	ctx := t.Context()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "thirteen.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	migrate := func(files fs.FS) {
		t.Helper()
		if err := db.MigrateSQLite(ctx, d, files); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	rows := func() (out string) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SELECT group_concat(concat_ws(' ', symbol, source, COALESCE(provider_symbol, '-'), kind), ', ' ORDER BY symbol)
			FROM instruments`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const oldInsert = `INSERT INTO instruments (symbol, name, market) VALUES `
	migrate(migrationsThrough(t, 13))
	exec(oldInsert + `('BCO/USD', 'Brent', 'commodities')`)
	migrate(migrations.SQLite)
	exec(`INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind) VALUES ('ALP/SPY', 'Fund', 'funds', 'alpaca', 'SPY', 'etf')`)

	migrate(migrationsThrough(t, 13)) // the start of the program of 13
	exec(oldInsert + `('XAU/USD', 'Gold', 'metals')`)
	exec(oldInsert + `('XAU/USD', 'Gold', 'metals') ON CONFLICT DO NOTHING`)
	var symbol, name, market string
	if err := d.QueryRowContext(ctx, `SELECT symbol, name, market FROM instruments WHERE replace(lower(symbol),'/','-')=$1`, "xau-usd").
		Scan(&symbol, &name, &market); err != nil || symbol != "XAU/USD" || name != "Gold" || market != "metals" {
		t.Errorf("old read: %q %q %q %v", symbol, name, market, err)
	}

	const want = "ALP/SPY alpaca SPY etf, BCO/USD oanda - cfd, XAU/USD oanda - cfd"
	later := migrationsThrough(t, 20).(fstest.MapFS)
	later["021_later.sql"] = &fstest.MapFile{Data: []byte(`ALTER TABLE instruments ADD COLUMN later TEXT`)}
	migrate(later)
	if got := rows(); got != want {
		t.Errorf("rows %q, want %q", got, want)
	}

	for _, q := range []string{`UPDATE instruments SET source = 'massive' WHERE symbol = 'ALP/SPY'`, `UPDATE instruments SET source = 'alpaca'`} {
		if _, err := d.ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), "add a new instrument") {
			t.Errorf("%s: %v", q, err)
		}
	}
	if _, err := d.ExecContext(ctx, `UPDATE instruments SET kind = 'bond'`); err == nil {
		t.Error("an unknown kind was accepted")
	}
	exec(`UPDATE instruments SET provider_symbol = 'NEW' WHERE symbol = 'ALP/SPY'`)
	if got := rows(); got != strings.Replace(want, " SPY etf", " NEW etf", 1) {
		t.Errorf("rows after the updates %q", got)
	}
}

func TestSQLiteLeftoverMarketsLeaveADatabaseAtFifteen(t *testing.T) {
	ctx := t.Context()
	const at, both = "2026-01-05T00:00:00.000000Z", "WTICO_USD NAS100_USD"
	const position = `INSERT INTO ledger_positions (instrument, side, notional, units, entry_price, entry_time, leverage, margin, stop, last_mark, last_mark_at)
		VALUES ('%s', 'long', 1, 1, 1, '` + at + `', 1, 1, 1, 1, '` + at + `');`
	const agent = `INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools) VALUES ('a', 'a', '%s', 'M5', 'mock', '[]');`

	start := func(t *testing.T, path string, files fs.FS) (*sql.DB, error) {
		t.Helper()
		d, err := db.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		d.SetMaxOpenConns(1) // a temporary table shows only on its own connection
		t.Cleanup(func() { d.Close() })
		return d, db.MigrateSQLite(ctx, d, files)
	}
	exec := func(t *testing.T, d *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// atFifteen is a database at version 15 where each market has bars candles, a spread and a signal.
	atFifteen := func(t *testing.T, path string, bars int) *sql.DB {
		t.Helper()
		d, err := start(t, path, migrationsThrough(t, 15))
		if err != nil {
			t.Fatal(err)
		}
		for symbol, group := range map[string]string{"WTICO_USD": "unknown", "NAS100_USD": "unknown", "OLD_USD": "unknown",
			"WTICO/USD": "commodities", "NAS100/USD": "indices"} {
			exec(t, d, `INSERT INTO instruments (symbol, name, market) VALUES ($1, $1, $2)`, symbol, group)
			exec(t, d, `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < $1)
				INSERT INTO candles SELECT $2, 'M5', strftime('%Y-%m-%dT%H:%M:%S.000000Z', '2026-01-05', '+' || (5 * i) || ' minutes'), i, i + 2, i - 1, i + 1, 9 FROM n`, bars, symbol)
			exec(t, d, `INSERT INTO candle_spreads VALUES ($1, 'M5', $2, 0.5)`, symbol, at)
			exec(t, d, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ($1, 'M5', $2, 'flip', 'sell', 70)`, symbol, at)
		}
		return d
	}
	// stored is the content of the four tables, one line for each row, without the markets that without names.
	stored := func(t *testing.T, d *sql.DB, without string) map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, table := range []string{"instruments", "candles", "candle_spreads", "signals"} {
			cols := schemaColumns[table]
			var text string
			if err := d.QueryRowContext(ctx, `SELECT COALESCE(group_concat(r, char(10) ORDER BY r), '') FROM
				(SELECT json_array(`+strings.Join(cols, ", ")+`) AS r FROM `+table+` WHERE instr($1, `+cols[0]+`) = 0)`, without).Scan(&text); err != nil {
				t.Fatal(table, err)
			}
			out[table] = text
		}
		return out
	}
	check := func(t *testing.T, d *sql.DB, version int, want map[string]string) {
		t.Helper()
		var v, temporary int
		if err := d.QueryRowContext(ctx, `SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM sqlite_temp_master)`).
			Scan(&v, &temporary); err != nil || v != version || temporary != 0 {
			t.Fatalf("version %d, want %d; %d temporary tables (%v)", v, version, temporary, err)
		}
		for table, got := range stored(t, d, "") {
			if got != want[table] {
				t.Errorf("%s: the %d lines differ from the wanted %d", table, strings.Count(got, "\n")+1, strings.Count(want[table], "\n")+1)
			}
		}
	}
	checkCounts := func(t *testing.T, rows map[string]string, symbols string, bars, others int) {
		t.Helper()
		for _, symbol := range strings.Fields(symbols) {
			for table, text := range rows {
				want := others
				if table == "candles" {
					want = bars
				}
				if n := strings.Count(text, `["`+symbol+`",`); n != want {
					t.Errorf("%s has %d rows in %s, want %d", symbol, n, table, want)
				}
			}
		}
	}

	for _, c := range []struct {
		name, change, removed string
		bars                  int
	}{
		{"both", ``, both, 5300},
		{"a trade", `INSERT INTO trades (source_key, position_id, instrument, side, notional, units, entry_price, entry_time, close_price, close_time, leverage, realized, close_reason)
			VALUES ('t', 1, 'WTICO_USD', 'long', 1, 1, 1, '` + at + `', 1, '` + at + `', 1, 0, 'stop')`, "NAS100_USD", 3},
		{"a ledger position", fmt.Sprintf(position, "NAS100_USD"), "WTICO_USD", 3},
		{"a ledger trade", fmt.Sprintf(position, "WTICO/USD") + `INSERT INTO ledger_trades (position_id, instrument, side, notional, units, entry_price, entry_time, close_price, close_time, leverage, realized, close_reason)
			VALUES (1, 'WTICO_USD', 'long', 1, 1, 1, '` + at + `', 1, '` + at + `', 1, 0, 'stop')`, "NAS100_USD", 3},
		{"a shadow position", fmt.Sprintf(agent, "NAS100/USD") + `INSERT INTO sessions (agent_id) VALUES ('a');
			INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest) VALUES ('k', 'NAS100/USD', 'M5', 'flip', 'engine', '{}', 'x');
			INSERT INTO runs (agent_id, session_id, snapshot_id, trigger) VALUES ('a', 1, 1, 'flip');
			INSERT INTO shadow_positions (agent_id, run_id, instrument, granularity, side, notional, entry_price, entry_time, initial_stop, stop)
			VALUES ('a', 1, 'NAS100_USD', 'M5', 'long', 1, 1, '` + at + `', 1, 1)`, "WTICO_USD", 3},
		{"an agent", fmt.Sprintf(agent, "WTICO_USD"), "NAS100_USD", 3},
		{"another group", `UPDATE instruments SET market = 'commodities' WHERE symbol = 'WTICO_USD'`, "NAS100_USD", 3},
		{"another source", `REPLACE INTO instruments (symbol, name, market, source) VALUES ('NAS100_USD', 'NAS100_USD', 'unknown', 'alpaca')`, "WTICO_USD", 3},
		{"no leftover market", `DELETE FROM candles WHERE instrument IN ('WTICO_USD', 'NAS100_USD');
			DELETE FROM signals WHERE instrument IN ('WTICO_USD', 'NAS100_USD'); DELETE FROM instruments WHERE symbol IN ('WTICO_USD', 'NAS100_USD')`, "", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := atFifteen(t, filepath.Join(t.TempDir(), "fifteen.db"), c.bars)
			if c.change != "" {
				exec(t, d, c.change)
			}
			checkCounts(t, stored(t, d, ""), c.removed, c.bars, 1)
			want := stored(t, d, c.removed)
			began := time.Now()
			if err := db.MigrateSQLite(ctx, d, migrations.SQLite); err != nil {
				t.Fatal(err)
			}
			t.Logf("the migration with %d candles per market took %v", c.bars, time.Since(began))
			check(t, d, 20, want)
			checkCounts(t, stored(t, d, ""), c.removed, 0, 0)
		})
	}

	t.Run("a failed start, the next one, a second one and a rebuild", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "fifteen.db")
		d := atFifteen(t, path, 3)
		before, after := stored(t, d, ""), stored(t, d, both)
		checkCounts(t, before, both, 3, 1)
		d.Close()

		failing := migrationsThrough(t, 16).(fstest.MapFS)
		failing["016_leftover_markets.sql"].Data = append(failing["016_leftover_markets.sql"].Data, "SELECT * FROM missing;"...)
		d, err := start(t, path, failing)
		if err == nil || !strings.Contains(err.Error(), "no such table: missing") {
			t.Fatalf("err = %v, want the one of the added statement", err)
		}
		check(t, d, 15, before)
		for _, files := range []fs.FS{migrations.SQLite, migrations.SQLite, migrationsThrough(t, 20)} {
			d.Close()
			if d, err = start(t, path, files); err != nil {
				t.Fatal(err)
			}
			check(t, d, 20, after)
		}
	})
}

func TestSQLiteReadIndexesApplyToADatabaseAtSixteen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "sixteen.db")
	var d *sql.DB
	start := func(files fs.FS) error {
		t.Helper()
		if d != nil {
			d.Close()
		}
		var err error
		if d, err = db.Open(ctx, path); err != nil {
			t.Fatal(err)
		}
		return db.MigrateSQLite(ctx, d, files)
	}
	t.Cleanup(func() { d.Close() })
	tables := []string{"snapshots", "ledger_journal", "signals", "candles"}
	state := func() (version, indexes int, rows string) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SELECT (SELECT user_version FROM pragma_user_version), (SELECT count(*) FROM sqlite_master
			WHERE type = 'index' AND sql IS NOT NULL AND tbl_name IN ('`+strings.Join(tables, "','")+`'))`).Scan(&version, &indexes); err != nil {
			t.Fatal(err)
		}
		for _, table := range tables {
			var text string
			if err := d.QueryRowContext(ctx, `SELECT group_concat(r, char(10) ORDER BY r) FROM (SELECT json_array(`+
				strings.Join(schemaColumns[table], ", ")+`) AS r FROM `+table+`)`).Scan(&text); err != nil {
				t.Fatal(table, err)
			}
			rows += text + "\n"
		}
		return
	}

	if err := start(migrationsThrough(t, 16)); err != nil {
		t.Fatal(err)
	}
	const at = "2026-01-05T10:05:00.000000Z"
	if _, err := d.ExecContext(ctx, `INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest)
			VALUES ('paper:WTI:M5:x', 'WTI', 'M5', 'flip', 'engine', '{"asOf":"x","late":true}', 'x'), ('other', 'WTI', 'M5', 'flip', 'engine', '[]', 'x');
		INSERT INTO ledger_journal (at, action, context, idempotency_key) VALUES ('`+at+`', 'decision', '{"snapshotId":1}', 'paper:WTI:M5:x'), ('`+at+`', 'skip', NULL, NULL);
		INSERT INTO signals (instrument, granularity, time, kind, signal, verdict) VALUES ('WTI', 'M5', '`+at+`', 'supertrend-flip', 'buy', 'alert'),
			('WTI', 'D', '`+at+`', 'other', 'buy', NULL);
		INSERT INTO candles VALUES ('WTI', 'M5', '`+at+`', 1, 2, 0.5, 1.5, NULL)`); err != nil {
		t.Fatal(err)
	}
	_, _, want := state()
	check := func(step string, version, indexes int) {
		t.Helper()
		if v, n, rows := state(); v != version || n != indexes || rows != want {
			t.Fatalf("%s: version %d, want %d; %d indexes, want %d; rows\n%s\nwant\n%s", step, v, version, n, indexes, rows, want)
		}
	}
	check("before", 16, 0)

	// the program ends in the middle of the second file
	failing := migrationsThrough(t, 20).(fstest.MapFS)
	failing["018_candle_index.sql"].Data = append(failing["018_candle_index.sql"].Data, "\nSELECT * FROM missing;"...)
	if err := start(failing); err == nil || !strings.Contains(err.Error(), "no such table: missing") {
		t.Fatalf("err = %v, want the one of the added statement", err)
	}
	check("a failed start", 17, 6)
	later := migrationsThrough(t, 20).(fstest.MapFS)
	later["021_later.sql"] = &fstest.MapFile{Data: []byte(`CREATE TABLE later (x INTEGER)`)}
	for _, c := range []struct {
		step    string
		files   fs.FS
		version int
	}{{"the next start", migrations.SQLite, 20}, {"a second start", migrations.SQLite, 20}, {"a rebuild", migrationsThrough(t, 20), 20}, {"a later version", later, 21}} {
		if err := start(c.files); err != nil {
			t.Fatal(c.step, err)
		}
		check(c.step, c.version, 7)
	}
}

func TestSQLiteAlertRulesApplyToADatabaseAtNine(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "nine.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	state := func(files fs.FS) (version, rules, instruments int) {
		t.Helper()
		if err := db.MigrateSQLite(ctx, d, files); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRowContext(ctx, `SELECT (SELECT user_version FROM pragma_user_version),
			(SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'alert_rule%'), (SELECT count(*) FROM instruments)`).
			Scan(&version, &rules, &instruments); err != nil {
			t.Fatal(err)
		}
		return
	}
	if v, rules, _ := state(migrationsThrough(t, 9)); v != 9 || rules != 0 {
		t.Fatalf("before: version %d, %d rule tables", v, rules)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'Oil', 'commodities')`); err != nil {
		t.Fatal(err)
	}
	if v, rules, instruments := state(migrationsThrough(t, 10)); v != 10 || rules != 2 || instruments != 1 {
		t.Fatalf("after: version %d, %d rule tables, %d instruments", v, rules, instruments)
	}
}

func TestSQLiteMigrateRefusesAnUnnumberedFile(t *testing.T) {
	d := testutil.DB(t)
	err := db.MigrateSQLite(context.Background(), d, fstest.MapFS{"schema.sql": {Data: []byte(`SELECT 1`)}})
	if err == nil || !strings.Contains(err.Error(), "must start with its number") {
		t.Fatalf("err = %v", err)
	}
}

func TestSQLiteFailingMigrationLeavesNoPartialSchema(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	files := fstest.MapFS{"001_a.sql": {Data: []byte(`CREATE TABLE t (x INTEGER); SELECT * FROM missing;`)}}
	if err := db.MigrateSQLite(ctx, d, files); err == nil || !strings.Contains(err.Error(), "001_a.sql") {
		t.Fatalf("err = %v", err)
	}
	var version, tables int
	if err := d.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 't'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if version != 0 || tables != 0 {
		t.Fatalf("user_version = %d, table t count = %d, want 0 and 0", version, tables)
	}
}

// The queue SQL keeps Postgres placeholders. The driver must bind $N to argument N and share a reused $N.
func TestSQLitePlaceholdersBindByNumber(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	if _, err := d.ExecContext(ctx, `CREATE TABLE p (a TEXT, b TEXT, c TEXT, n INTEGER);
		INSERT INTO p VALUES ('x','y','x',1), ('y','x','y',2), ('x','y','y',3)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT n FROM p WHERE a=$1 AND b=$2 AND c=$1`, "x", "y").Scan(&n); err != nil || n != 1 {
		t.Fatalf("n = %d, err = %v, want row 1", n, err)
	}
}

func TestSQLiteOpenUsesThePathLiterally(t *testing.T) {
	ctx := context.Background()
	// SQLite reports the resolved path, and the macOS temp dir sits behind a symlink.
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(tmp, "a#b%41?c")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "x.db")
	d, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var seq, busy int
	var schema, file string
	if err := d.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&seq, &schema, &file); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if file != path || busy != 10000 {
		t.Fatalf("database file = %q, busy_timeout = %d, want %q and 10000", file, busy, path)
	}
}

func TestSQLiteSnapshotsAreImmutable(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	if _, err := d.ExecContext(ctx, `INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest)
		VALUES ('k', 'WTI', 'M5', 'signal', 'engine', '{}', 'x')`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE snapshots SET digest = 'y'`, `DELETE FROM snapshots`,
		`REPLACE INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest)
			VALUES ('k', 'WTI', 'M5', 'signal', 'engine', '{}', 'y')`} {
		if _, err := d.ExecContext(ctx, q); err == nil || !strings.Contains(err.Error(), "snapshots are immutable") {
			t.Fatalf("%s: err = %v", q, err)
		}
	}
}

// jsonColumns is every column that holds a JSON value or array.
var jsonColumns = [][2]string{
	{"agents", "allowed_tools"}, {"agents", "budgets"}, {"sessions", "notes"}, {"snapshots", "payload"},
	{"runs", "proposal"}, {"runs", "validation"}, {"runs", "legacy_decision"}, {"runs", "usage"}, {"runs", "strategy"},
	{"attempts", "pending_wait"}, {"attempts", "usage"}, {"run_events", "payload"}, {"workers", "runtimes"},
	{"workers", "capabilities"}, {"signal_snapshots", "snapshot"}, {"signal_snapshots", "context"}, {"strategies", "spec"},
	{"bot_journal", "context"}, {"chat_messages", "context"}, {"import_runs", "report"}, {"shadow_positions", "plan"},
	{"shadow_positions", "last_fired"}, {"position_events", "payload"}, {"settings_revisions", "keys"},
	{"settings", "value"}, {"ledger_journal", "context"}, {"alert_deliveries", "event"},
	{"predictions", "probabilities"}, {"predictions", "state"}, {"watch_audit", "candle"},
	{"watch_audit", "inputs"}, {"alert_rules", "conditions"}, {"strategy_reviews", "entries"},
}

func TestSQLiteJSONColumnsRefuseInvalidJSONAndBlobs(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	if len(jsonColumns) != 33 {
		t.Fatalf("jsonColumns lists %d columns, want 33", len(jsonColumns))
	}
	for _, c := range jsonColumns {
		var ddl string
		if err := d.QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = ?`, c[0]).Scan(&ddl); err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		if want := "CHECK (typeof(" + c[1] + ") <> 'blob' AND json_valid(" + c[1] + "))"; !strings.Contains(ddl, want) {
			t.Errorf("%s.%s has no %s", c[0], c[1], want)
		}
	}

	for _, q := range []string{
		`INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools) VALUES ('a1', 'a', 'WTI', 'M5', 'mock', '[]')`,
		`INSERT INTO sessions (agent_id) VALUES ('a1')`,
		`INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest) VALUES ('k', 'WTI', 'M5', 'flip', 'engine', '{}', 'x')`,
		`INSERT INTO runs (agent_id, session_id, snapshot_id, trigger, proposal) VALUES ('a1', 1, 1, 'flip', NULL)`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var nullProposal bool
	if err := d.QueryRowContext(ctx, `SELECT proposal IS NULL FROM runs WHERE id = 1`).Scan(&nullProposal); err != nil || !nullProposal {
		t.Fatalf("a NULL runs.proposal: stored as NULL = %v, err = %v", nullProposal, err)
	}

	insertEvent := `INSERT INTO run_events (run_id, kind, payload) VALUES (1, 'x', ?)`
	if _, err := d.ExecContext(ctx, insertEvent, []byte(`{"a":1}`)); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("a []byte bind into run_events.payload: err = %v, want a CHECK error", err)
	}
	if _, err := d.ExecContext(ctx, insertEvent, `{"a":1}`); err != nil {
		t.Fatalf("a string bind into run_events.payload: %v", err)
	}

	// STRICT rejects a BLOB before checking JSON syntax.
	at := "2026-01-05T10:06:00.000000Z"
	if _, err := d.ExecContext(ctx, `INSERT INTO watches(instrument,opened_at,deadline,hard_deadline,state)
		VALUES('WTI',?,?,?,'open')`, at, at, at); err != nil {
		t.Fatal(err)
	}
	insertBar := `INSERT INTO watch_audit(watch_id,bar_time,candle,decision,inputs) VALUES(1,?,?,'observe','{}')`
	if _, err := d.ExecContext(ctx, insertBar, at, []byte("{}")); err == nil || !strings.Contains(err.Error(), "cannot store BLOB") {
		t.Fatalf("watch_audit.candle accepted a blob or failed unexpectedly: %v", err)
	}
	if _, err := d.ExecContext(ctx, insertBar, at, "{"); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("watch_audit.candle accepted malformed JSON or failed unexpectedly: %v", err)
	}
}

func TestSQLiteWritesAreSerial(t *testing.T) {
	t.Run("immediate transactions", func(t *testing.T) { checkSerialWrites(t, testutil.DB(t)) })
	// Without BEGIN IMMEDIATE only the Write lock keeps the read-then-increment writes apart, as on Postgres.
	t.Run("deferred transactions", func(t *testing.T) {
		d, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "deferred.db")+"?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		checkSerialWrites(t, d)
	})
}

func checkSerialWrites(t *testing.T, d *sql.DB) {
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `CREATE TABLE counter (n INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO counter (n) VALUES (0)`); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 400)
	for range 8 {
		wg.Go(func() {
			for range 50 {
				errs <- db.Write(ctx, d, func(tx *sql.Tx) error {
					var n int
					if err := tx.QueryRowContext(ctx, `SELECT n FROM counter`).Scan(&n); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, `UPDATE counter SET n = ?`, n+1)
					return err
				})
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT n FROM counter`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 400 {
		t.Fatalf("counter = %d, want 400", n)
	}
}

func TestSQLiteMigrateRefusesAGapOrADuplicate(t *testing.T) {
	for name, files := range map[string]fstest.MapFS{
		"gap":       {"001_a.sql": {Data: []byte(`SELECT 1`)}, "003_b.sql": {Data: []byte(`SELECT 1`)}},
		"duplicate": {"001_a.sql": {Data: []byte(`SELECT 1`)}, "001_b.sql": {Data: []byte(`SELECT 1`)}},
	} {
		d := testutil.DB(t)
		if err := db.MigrateSQLite(context.Background(), d, files); err == nil || !strings.Contains(err.Error(), "want number 2") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSQLiteWriteReleasesTheLockWhenFnPanics(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	func() {
		defer func() { _ = recover() }()
		_ = db.Write(ctx, d, func(*sql.Tx) error { panic("boom") })
	}()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := db.Write(ctx, d, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'Oil', 'commodities')`)
		return err
	}); err != nil {
		t.Fatalf("write after a panic: %v", err)
	}
}

func TestSQLiteWriteRollsBackOnError(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	boom := errors.New("boom")
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'Oil', 'commodities')`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM instruments`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("rows after rollback = %d, want 0", n)
	}
}

func TestSQLiteTimesHaveOneFormat(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	times := []time.Time{
		time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 4, 9, 0, 0, 5_000_000, time.UTC),
		time.Date(2026, 12, 4, 9, 0, 0, 4_999_000, time.UTC),
		time.Date(2026, 12, 4, 9, 30, 0, 0, time.FixedZone("CET", 3600)), // 08:30 UTC
	}
	var texts []string
	for _, tm := range times {
		s := db.TS(tm)
		if len(s) != 27 {
			t.Fatalf("TS(%v) = %q, %d characters", tm, s, len(s))
		}
		texts = append(texts, s)
	}
	sortedByTime := slices.Clone(times)
	slices.SortFunc(sortedByTime, func(a, b time.Time) int { return a.Compare(b) })
	sortedByText := slices.Clone(texts)
	sort.Strings(sortedByText)
	for i := range sortedByTime {
		if db.TS(sortedByTime[i]) != sortedByText[i] {
			t.Fatalf("text order differs from time order at %d: %v vs %v", i, sortedByText, sortedByTime)
		}
	}

	before := db.TS(time.Now().Truncate(time.Millisecond))
	if _, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ('WTI', 'Oil', 'commodities')`); err != nil {
		t.Fatal(err)
	}
	after := db.TS(time.Now())
	var defaulted string
	if err := d.QueryRowContext(ctx, `SELECT CAST(created_at AS TEXT) FROM instruments`).Scan(&defaulted); err != nil {
		t.Fatal(err)
	}
	if len(defaulted) != 27 || defaulted < before || defaulted > after {
		t.Fatalf("defaulted time %q, want 27 characters between %s and %s", defaulted, before, after)
	}

	_, err := d.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market, created_at) VALUES ('X', 'x', 'x', ?)`, time.Now())
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("raw time.Time bind: err = %v", err)
	}

	stored := time.Date(2026, 12, 4, 9, 30, 15, 123_456_000, time.UTC)
	if _, err := d.ExecContext(ctx, `INSERT INTO news_triage (instrument, title, relevant, summarized_at) VALUES ('WTI', 'a', 1, ?), ('WTI', 'b', 0, NULL)`, db.TS(stored)); err != nil {
		t.Fatal(err)
	}
	var plain time.Time
	if err := d.QueryRowContext(ctx, `SELECT summarized_at FROM news_triage WHERE title = 'a'`).Scan(&plain); err != nil {
		t.Fatal(err)
	}
	if !plain.Equal(stored) {
		t.Fatalf("time.Time scan = %v, want %v", plain, stored)
	}
	var some, none sql.NullTime
	if err := d.QueryRowContext(ctx, `SELECT summarized_at FROM news_triage WHERE title = 'a'`).Scan(&some); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT summarized_at FROM news_triage WHERE title = 'b'`).Scan(&none); err != nil {
		t.Fatal(err)
	}
	if !some.Valid || !some.Time.Equal(stored) || none.Valid {
		t.Fatalf("sql.NullTime scans: %+v, %+v", some, none)
	}
}

func TestSQLiteTestDBIsPerTestAndRunsWithoutAService(t *testing.T) {
	var mu sync.Mutex
	files := map[string]bool{}
	t.Run("group", func(t *testing.T) {
		for _, name := range []string{"a", "b"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				d := testutil.DB(t)
				var seq int
				var schema, file string
				if err := d.QueryRow(`PRAGMA database_list`).Scan(&seq, &schema, &file); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				files[file] = true
				mu.Unlock()
			})
		}
	})
	if len(files) != 2 {
		t.Fatalf("database files = %v, want two separate files", files)
	}
}
