package legacy_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/prediction"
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
CREATE TABLE positions (id INTEGER PRIMARY KEY, instrument TEXT, side TEXT, notional REAL, units REAL, entry_price REAL, entry_time TEXT, leverage REAL, margin REAL, stop REAL, target REAL, last_mark REAL, stale INTEGER, granularity TEXT, last_mark_at TEXT);
CREATE TABLE chat_threads (id INTEGER PRIMARY KEY, title TEXT, created_at TEXT, instrument TEXT, granularity TEXT);
CREATE TABLE chat_messages (id INTEGER PRIMARY KEY, thread_id INTEGER, role TEXT, content TEXT, context TEXT, created_at TEXT);
CREATE TABLE memories (id INTEGER PRIMARY KEY, content TEXT, weight INTEGER, source TEXT, created_at TEXT, updated_at TEXT, archived INTEGER);
CREATE TABLE gate_prompts (id INTEGER PRIMARY KEY, gate TEXT, version INTEGER, prompt TEXT, created_by TEXT, created_at TEXT, active INTEGER);
CREATE TABLE signal_rechecks (id INTEGER PRIMARY KEY, signal_time TEXT, instrument TEXT, granularity TEXT, at TEXT, verdict TEXT, reason TEXT, prompt_version TEXT);
CREATE TABLE news (instrument TEXT NOT NULL, source TEXT NOT NULL, title TEXT NOT NULL, time TEXT, summary TEXT, url TEXT NOT NULL, tone REAL, themes TEXT, escalation INTEGER NOT NULL DEFAULT 0, fetched_at TEXT NOT NULL, provider TEXT, UNIQUE(instrument, url));
CREATE TABLE news_provider_state (provider TEXT NOT NULL, instrument TEXT NOT NULL, last_attempt_at TEXT, last_success_at TEXT, disabled_reason TEXT, disabled_until TEXT, requests_used INTEGER NOT NULL DEFAULT 0, cursor_news TEXT, PRIMARY KEY (provider, instrument));
CREATE TABLE news_provider_observations (instrument TEXT NOT NULL, provider TEXT NOT NULL, provider_item_id TEXT NOT NULL, canonical_url TEXT, normalized_title TEXT, publisher TEXT, source_uri TEXT, event_uri TEXT, published_at TEXT, first_seen_at TEXT NOT NULL, is_duplicate INTEGER, sentiment REAL, PRIMARY KEY (instrument, provider, provider_item_id));

INSERT INTO candles VALUES ('WTICO/USD','M5','2026-07-22T07:40:00.000000000Z',1,2,1,1.5,10),('WTICO/USD','M5','2026-07-22T07:45:00.000000000Z',1.5,2,1,1.6,NULL),('XAU/USD','M5','2026-07-22T07:40:00.000000000Z',9,9,9,9,1);
INSERT INTO signals VALUES ('WTICO/USD','M5','2026-07-22T07:40:00.000Z','sell',1.5,0.5,'valid','x',1,'supertrend-flip');
INSERT INTO strategies VALUES (1,'wti-s',1,'prompt',NULL,NULL,'manual','2026-07-01T00:00:00.000Z',1,0,'WTICO/USD','M5',1);
INSERT INTO bot_journal VALUES (1,'2026-07-22T08:00:00.000Z','open',7,'go','{"strategyVersion":"abc123"}'),(2,'2026-07-22T09:00:00.000Z','close',7,'done',NULL),(4,'2026-07-22T08:00:00.000Z','decision',NULL,'go','{"strategyName":"wti-s","executed":{"opened":7}}');
INSERT INTO bot_trades VALUES (1,7,'WTICO/USD','long',1000,10,1.5,'2026-07-22T08:00:00.000Z',1.6,'2026-07-22T09:00:00.000Z',20,1.0,'target','M5');
INSERT INTO portfolio VALUES (1,100,101,0,'2026-07-01T00:00:00.000Z');
INSERT INTO chat_threads VALUES (1,'t','2026-07-01T00:00:00.000Z',NULL,NULL);
INSERT INTO chat_messages VALUES (1,1,'user','hi',NULL,'2026-07-01T00:00:00.000Z'),(2,99,'user','orphan',NULL,'2026-07-01T00:00:00.000Z');
INSERT INTO news VALUES ('WTICO/USD','reuters','Oil rises','2026-07-22T07:40:00.000Z','s','https://a/1',NULL,NULL,1,'2026-07-22T07:41:00.000Z','newsapi-ai'),
  ('WTICO/USD','gdelt','No time',NULL,NULL,'https://a/2',NULL,NULL,0,'2026-07-22T07:42:00.000Z',NULL),
  ('WTICO/USD','poll-marker','marker',NULL,NULL,'poll-marker:WTICO/USD',NULL,NULL,0,'2026-07-22T07:43:00.000Z',NULL);
INSERT INTO news_provider_state VALUES ('newsapi-ai','WTICO/USD','2026-07-22T07:40:00.000Z','2026-07-22T07:40:00.000Z',NULL,NULL,300,NULL),
  ('newsapi-ai','*',NULL,NULL,'rate limited HTTP 429','2099-01-01T00:00:00.000Z',0,NULL),
  ('gnews','WTICO/USD','2026-07-22T07:40:00.000Z',NULL,NULL,NULL,5,NULL);
INSERT INTO news_provider_observations VALUES ('WTICO/USD','newsapi-ai','item-1','https://a/1','oil rises','reuters',NULL,NULL,'2026-07-22T07:40:00.000Z','2026-07-22T07:41:00.000Z',0,0.2),
  ('WTICO/USD','gdelt','https://a/2','https://a/2','no time','gdelt',NULL,NULL,NULL,'2026-07-22T07:42:00.000Z',NULL,NULL);
`

func fixture(t *testing.T, cash float64) legacy.Options {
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
	return legacy.Options{SQLitePath: path, SettingsPath: settings, SymbolsPath: filepath.Join(dir, "none.json")}
}

var ctx = context.Background()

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
		"chat_threads", "chat_messages", "standing_rules", "prompt_versions", "rechecks", "instruments",
		"news", "news_provider_observations", "news_provider_state"} {
		n += count(t, d, `SELECT count(*) FROM `+tbl)
	}
	return n
}

// run calls Run and checks that it recorded exactly one import_runs row with its dry-run flag.
func run(t *testing.T, d *sql.DB, o legacy.Options) *legacy.Report {
	t.Helper()
	before := count(t, d, `SELECT count(*) FROM import_runs`)
	r, err := legacy.Run(ctx, d, o)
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

func TestImportRefusesAuditTriggers(t *testing.T) {
	for _, scope := range []string{"", "TEMP"} {
		d, o := testutil.DB(t), fixture(t, 101)
		d.SetMaxOpenConns(1)
		if _, err := d.Exec(`INSERT INTO news_provider_state(provider,instrument,requests_used) VALUES('gnews','WTICO/USD',10);
			CREATE ` + scope + ` TRIGGER reset AFTER INSERT ON main.IMPORT_RUNS BEGIN
			UPDATE news_provider_state SET requests_used=0; END`); err != nil {
			t.Fatal(err)
		}
		for _, dry := range []bool{true, false} {
			o.DryRun = dry
			_, err := legacy.Run(ctx, d, o)
			if count(t, d, "SELECT requests_used FROM news_provider_state WHERE provider='gnews'") != 10 ||
				count(t, d, "SELECT count(*) FROM import_runs") != 0 || count(t, d, "SELECT count(*) FROM candles") != 0 ||
				err == nil || !strings.Contains(err.Error(), "import_runs") {
				t.Errorf("audit trigger not refused (scope=%q dry=%t): %v", scope, dry, err)
			}
		}
	}
}

func TestImportRejectsInvalidPeakEquity(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	alterSource(t, o, "DROP TABLE bot_state")
	o.DryRun = true
	if !run(t, d, o).OK() {
		t.Fatal("bot_state is optional before the first bot run")
	}
	alterSource(t, o, "CREATE TABLE bot_state (key TEXT PRIMARY KEY, value REAL)")
	for _, invalid := range []string{"'private-value'", "'NaN'", "1e999"} {
		alterSource(t, o, "INSERT OR REPLACE INTO bot_state VALUES ('peak_equity',"+invalid+")")
		for _, dry := range []bool{true, false} {
			o.DryRun = dry
			_, err := legacy.Run(ctx, d, o)
			if err == nil || !strings.Contains(err.Error(), "peak_equity") || strings.Contains(err.Error(), "private-value") || imported(t, d) != 0 {
				t.Errorf("invalid peak equity must fail without disclosure or writes (dry=%t)", dry)
			}
		}
	}
	alterSource(t, o, "UPDATE bot_state SET value=105")
	if !run(t, d, o).Committed || count(t, d, "SELECT peak_equity FROM portfolio_account") != 105 {
		t.Fatal("valid peak equity lost")
	}
}

func TestImportReportsFinalDestinationCounts(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	if _, err := d.Exec(`CREATE TRIGGER drift AFTER INSERT ON agents BEGIN DELETE FROM candles; END`); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		o.DryRun = dry
		r := run(t, d, o)
		if r.OK() || r.Committed || r.Tables["candles"] != (legacy.TableReport{Source: 3, Inserted: 3, Destination: 0}) ||
			!slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
				return c.Name == "rows:candles" && !c.OK && strings.Contains(c.Detail, "destination 0")
			}) {
			t.Errorf("stale counts (dry=%t): %+v", dry, r.Tables["candles"])
		}
	}
}

func TestChatSkipsOrphanEvenWithRetainedThread(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	if _, err := d.Exec(`INSERT INTO chat_threads (source_key,title,created_at)
		VALUES ('thread:99','old','2026-07-01T00:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		o.DryRun = dry
		r := run(t, d, o)
		if !r.OK() || r.Committed == dry || r.Tables["chat_messages"] != (legacy.TableReport{Source: 1, Inserted: 1, Destination: 1}) ||
			count(t, d, "SELECT count(*) FROM chat_messages WHERE source_key='message:2'") != 0 {
			t.Fatalf("orphan imported (dry=%t): %+v", dry, r.Tables["chat_messages"])
		}
	}
}

func TestChatReimportKeepsEveryRow(t *testing.T) {
	d, opts := testutil.DB(t), fixture(t, 101)
	alterSource(t, opts, `INSERT INTO chat_threads VALUES (2,'oil','2026-07-01T00:00:00.000Z','WTICO/USD','M5');
		INSERT INTO chat_messages VALUES
		(10,2,'assistant','80',NULL,'2026-07-01T00:00:00.000Z'),
		(9,2,'user','price?','{"price":80}','2026-07-01T00:00:00.000Z')`)
	native, err := chat.CreateThread(ctx, d, "native", "XAU/USD", "H1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chat.AppendMessage(ctx, d, native, "user", "gold?", nil); err != nil {
		t.Fatal(err)
	}
	snapshot := func(keys string) [2]string {
		t.Helper()
		var rows [2]string
		err := d.QueryRow(`SELECT
			(SELECT json_group_array(json_array(source_key,title,instrument,granularity,created_at)
				ORDER BY source_key) FROM chat_threads WHERE source_key GLOB ?),
			(SELECT json_group_array(json_array(source_key,thread_key,role,content,context,created_at)
				ORDER BY source_key) FROM chat_messages WHERE source_key GLOB ?)`, keys, keys).Scan(&rows[0], &rows[1])
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	nativeRows := snapshot("*")
	first := run(t, d, opts)
	if !first.Committed || first.Tables["chat_threads"].Destination != 3 || first.Tables["chat_messages"].Destination != 4 {
		t.Fatalf("first import: %+v", first)
	}
	if got := snapshot("go:*"); got != nativeRows {
		t.Fatalf("first import changed native chat: %v -> %v", nativeRows, got)
	}
	before := snapshot("*")
	second := run(t, d, opts)
	if !second.Committed || second.Tables["chat_threads"].Inserted != 0 || second.Tables["chat_messages"].Inserted != 0 {
		t.Fatalf("second import: %+v", second)
	}
	if after := snapshot("*"); after != before {
		t.Fatalf("chat changed on reimport: %v -> %v", before, after)
	}
	thread, err := chat.GetThread(ctx, d, "thread:1")
	if err != nil || thread.Title != "t" || thread.Instrument != nil || thread.Granularity != nil {
		t.Fatalf("legacy unscoped thread: %+v %v", thread, err)
	}
	key, err := chat.AppendMessage(ctx, d, "thread:2", "user", "more?", nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := chat.Messages(ctx, d, "thread:2")
	if err != nil || len(msg) != 3 || msg[0].Key != "message:9" || msg[0].Context == nil ||
		*msg[0].Context != `{"price":80}` || msg[1].Key != "message:10" || msg[2].Key != key {
		t.Fatalf("continued imported thread: %+v %v", msg, err)
	}
}

func TestPredictionImportRollbackAndRetry(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	alterSource(t, o, `CREATE TABLE predictions (id INTEGER PRIMARY KEY, instrument, granularity, candle_time, forming, price,
		horizon_bars, asked_at, provider, model, action, probabilities, confidence, quality, trend_confirmed, latency_ms, state)`,
		`INSERT INTO predictions VALUES(1,'WTICO/USD','M5','2026-01-01T00:00:00.000000000Z',1,NULL,3,
		'2026-01-01T00:01:00.000Z','typesafe-jev',NULL,'long','{"long":1,"short":0,"no_trade":0}',NULL,NULL,NULL,NULL,'{"volume":"average"}')`,
		`INSERT INTO predictions SELECT 2,instrument,granularity,candle_time,forming,price,horizon_bars,asked_at,
		provider,model,action,probabilities,confidence,quality,trend_confirmed,latency_ms,'invalid' FROM predictions`)
	if _, err := d.Exec(`INSERT INTO predictions VALUES(1,NULL,'WTICO/USD','M5','2026-01-01T00:00:00.000Z',1,0.5,3,
		'2026-01-01T00:02:00.000Z','typesafe-jev',NULL,'short','{"short":1,"long":0,"no_trade":0}',0.5,3,1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`price=1e999`, `price=-1e999`, `confidence=1e999`, `confidence=-1e999`,
		`state='invalid'`, `state='null'`, `state='[]'`, `state='{"x":null}'`,
		`probabilities='null'`, `probabilities='[]'`, `probabilities='{"long":"yes","short":1,"no_trade":0}'`,
		`probabilities='{"long":1}'`, `quality='bad'`, `asked_at='today'`,
		`asked_at='2026-01-01T24:00:00.000Z'`,
	} {
		alterSource(t, o, `UPDATE predictions SET state='{}',probabilities='{"long":1,"short":0,"no_trade":0}',quality=1,
			price=NULL,confidence=NULL,asked_at='2026-01-01T00:01:00.000Z' WHERE id=2`,
			"UPDATE predictions SET "+bad+" WHERE id=2")
		if _, err := legacy.Run(ctx, d, o); err == nil || count(t, d, "SELECT count(*) FROM predictions") != 1 ||
			count(t, d, "SELECT count(*) FROM predictions WHERE engine_id IS NULL AND price=0.5 AND confidence=0.5") != 1 {
			t.Fatal("partial import", bad, err)
		}
	}
	alterSource(t, o, "DELETE FROM predictions WHERE id=2")
	for _, want := range []int{1, 0} {
		r := run(t, d, o)
		if !r.Committed || r.Tables["predictions"] != (legacy.TableReport{Source: 1, Inserted: want, Destination: 2}) {
			t.Fatal(r)
		}
	}
	runs, err := prediction.List(ctx, d, "WTICO/USD", "M5", 20, false, time.Date(2026, 1, 1, 0, 6, 0, 0, time.UTC))
	if err != nil || len(runs) != 2 || runs[0].ID != 1 || runs[0].Action != "short" || !runs[0].Valid ||
		runs[1].Valid || runs[1].State["volume"] != "average" || !runs[1].Forming || runs[1].Probabilities["long"] != 1 ||
		runs[1].CandleTime != "2026-01-01T00:00:00.000000000Z" || runs[1].Confidence != nil || runs[1].LatencyMS != nil {
		t.Fatal(runs, err)
	}
	tool, err := json.Marshal(runs[1].ForTool())
	if err != nil || !strings.Contains(string(tool), `"setupQuality":null`) || !strings.Contains(string(tool), `"trendConfirmed":null`) || !strings.Contains(string(tool), `"price":null`) {
		t.Fatal(string(tool), err)
	}
}

func TestLocalPredictionsAreLeftOutAndOtherDetailsStop(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	alterSource(t, o, `CREATE TABLE predictions (id INTEGER PRIMARY KEY, instrument, granularity, candle_time, forming, price,
		horizon_bars, asked_at, provider, model, action, probabilities, confidence, quality, trend_confirmed, latency_ms, state, detail)`,
		`INSERT INTO predictions VALUES
		(1,'WTICO/USD','M5','2026-01-01T00:00:00.000Z',1,NULL,3,'2026-01-01T00:01:00.000Z','local',NULL,'long',
			'{"long":null,"short":null,"no_trade":null}',NULL,NULL,NULL,NULL,'{}','{"out":1}'),
		(2,'WTICO/USD','M5','2026-01-01T00:00:00.000Z',1,NULL,3,'2026-01-01T00:02:00.000Z','typesafe-jev',NULL,'long',
			'{"long":1,"short":0,"no_trade":0}',NULL,NULL,NULL,NULL,'{}',NULL)`)
	const note = "predictions: 1 rows of the provider local left out"
	o.DryRun = true
	r := run(t, d, o)
	if !r.OK() || !slices.Contains(r.Notes, note) || r.Tables["predictions"] != (legacy.TableReport{Source: 1, Inserted: 1, Destination: 1}) {
		t.Fatalf("dry run: %+v", r)
	}
	for _, name := range []string{"rows:predictions", "content:predictions", "source columns"} {
		if !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool { return c.Name == name && c.OK }) {
			t.Errorf("%s must pass: %+v", name, r.Invariants)
		}
	}

	alterSource(t, o, `UPDATE predictions SET detail='x' WHERE id=2`)
	want := legacy.Check{Name: "source columns", Detail: "1 source columns are not imported [predictions.detail]"}
	if r := run(t, d, o); r.OK() || !slices.Contains(r.Invariants, want) {
		t.Fatalf("a detail of another provider must fail the dry run: %+v", r.Invariants)
	}

	alterSource(t, o, `UPDATE predictions SET detail=NULL WHERE id=2`)
	o.DryRun = false
	if r := run(t, d, o); !r.Committed || !slices.Contains(r.Notes, note) {
		t.Fatalf("commit: %+v", r)
	}
	if count(t, d, "SELECT count(*) FROM predictions") != 1 || count(t, d, "SELECT engine_id FROM predictions") != 2 {
		t.Fatal("only the prediction of the other provider must be stored")
	}
}

func TestDryRunComparesJSONByContent(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	alterSource(t, o,
		`UPDATE bot_journal SET context='{"a":1,"b":{"c":[1,2],"d":0.5}}' WHERE id=2`,
		// A number above the float64 range cannot be decoded, so its text is compared.
		`INSERT INTO bot_journal VALUES (5,'2026-07-22T09:00:00.000Z','note',NULL,'x','{"x":1e400}')`,
		`UPDATE chat_messages SET context='{"price":80,"side":"long"}' WHERE id=1`,
		`INSERT INTO signal_snapshots VALUES ('WTICO/USD','M5','2026-07-22T07:40:00Z',1,'{"x":1,"y":null}',NULL,NULL,NULL,'{"p":1,"q":2}',NULL)`,
		`UPDATE strategies SET spec='{"rules":["a","b"],"size":1}'`)
	if !run(t, d, o).Committed {
		t.Fatal("first import")
	}
	o.DryRun = true
	if _, err := d.Exec(`UPDATE bot_journal SET context='{ "b": {"d": 5e-1, "c": [1.0, 2]}, "a": 1.0 }' WHERE source_key='journal:2';
		UPDATE chat_messages SET context='{"side": "long", "price": 8.0e1}';
		UPDATE signal_snapshots SET snapshot='{"y": null, "x": 1.0}', context='{"q": 2, "p": 1}';
		UPDATE strategies SET spec='{"size": 1.0, "rules": ["a", "b"]}'`); err != nil {
		t.Fatal(err)
	}
	r := run(t, d, o)
	if !r.OK() || r.Differences != nil {
		t.Fatalf("equal JSON must be no difference: %+v", r)
	}
	for _, name := range []string{"bot_journal", "chat_messages", "signal_snapshots", "strategies"} {
		if !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool { return c.Name == "content:"+name && c.OK }) {
			t.Errorf("content:%s must pass", name)
		}
	}

	// In this order: another value, another undecodable number, a missing key, a missing null key, another array order.
	if _, err := d.Exec(`UPDATE bot_journal SET context='{"a":2,"b":{"c":[1,2],"d":0.5}}' WHERE source_key='journal:2';
		UPDATE bot_journal SET context='{"x":1e401}' WHERE source_key='journal:5';
		UPDATE chat_messages SET context='{"price":80}';
		UPDATE signal_snapshots SET snapshot='{"x":1}';
		UPDATE strategies SET spec='{"rules":["b","a"],"size":1}'`); err != nil {
		t.Fatal(err)
	}
	want := map[string][]legacy.Difference{
		"bot_journal":      {{Key: "journal:2", State: "different"}, {Key: "journal:5", State: "different"}},
		"chat_messages":    {{Key: "message:1", State: "different"}},
		"signal_snapshots": {{Key: "WTICO/USD|M5|2026-07-22T07:40:00.000000Z", State: "different"}},
		"strategies":       {{Key: "wti-s|1", State: "different"}},
	}
	if r := run(t, d, o); r.OK() || !reflect.DeepEqual(r.Differences, want) {
		t.Fatalf("differences %+v, want %+v", r.Differences, want)
	}
}

func TestStrategyCheckCoversEnabledAgentsOnly(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		ok           bool
	}{
		{"active", `UPDATE strategies SET active=1`, true},
		{"archived", `UPDATE strategies SET archived=1`, false},
		{"missing", `DELETE FROM strategies`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, o := testutil.DB(t), fixture(t, 101)
			alterSource(t, o, tc.change)
			// The import creates the agent as disabled.
			if r := run(t, d, o); !r.Committed || count(t, d, "SELECT count(*) FROM agents WHERE legacy_bot AND NOT enabled AND strategy_name='wti-s'") != 1 {
				t.Fatalf("a disabled agent must not stop the import: %+v", r.Invariants)
			}
			if _, err := d.Exec("UPDATE agents SET enabled=1"); err != nil {
				t.Fatal(err)
			}
			want := legacy.Check{Name: "every bot strategy exists and is active", OK: tc.ok, Detail: "1 checked, 1 missing [wti-s]"}
			if tc.ok {
				want.Detail = "1 checked, 0 missing []"
			}
			if r := run(t, d, o); r.Committed != tc.ok || !slices.Contains(r.Invariants, want) {
				t.Fatalf("enabled agent: %+v, want %+v", r.Invariants, want)
			}
		})
	}
}

// The runbook command must stay silent for the expected NULL fields and name each row with another conflict.
func TestRunbookQueryNamesTradeAndPromptConflicts(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/job-owners.md")
	if err != nil {
		t.Fatal(err)
	}
	var command string
	for _, part := range strings.Split(string(doc), "```sh\n")[1:] {
		if block, _, _ := strings.Cut(part, "```"); strings.Contains(block, "node.gate_prompts") {
			command += block
		}
	}
	if strings.Count(command, "sqlite3 ") != 1 {
		t.Fatalf("want one command in the runbook, got %q", command)
	}

	d, o := testutil.DB(t), fixture(t, 101)
	alterSource(t, o,
		// The import takes the hash and the name from the newest journal row of a position.
		`INSERT INTO bot_journal VALUES (5,'2026-07-22T08:00:00.000Z','open',7,'go','{"strategyVersion":"def456"}'),
			(6,'2026-07-22T08:00:00.000Z','open',7,'go','not json'),
			(7,'2026-07-22T08:00:00.000Z','decision',NULL,'go','{"strategyName":"wti-t","executed":{"opened":7}}'),
			(8,'2026-07-22T08:00:00.000Z','open',8,'go',NULL)`,
		`INSERT INTO bot_trades VALUES (2,8,'WTICO/USD','short',1000,10,1.5,'2026-07-22T08:00:00.000Z',1.5,'2026-07-22T09:00:00.000Z',20,0,'stop',NULL)`,
		`INSERT INTO gate_prompts VALUES (8,'filter',1,'a','manual','2026-07-01T00:00:00.000Z',1),(9,'filter',2,'b','manual','2026-07-01T00:00:00.000Z',0)`)
	if r := run(t, d, o); !r.Committed {
		t.Fatalf("import: %+v", r)
	}
	root := t.TempDir()
	platform := filepath.Join(root, "platform")
	for _, dir := range []string{filepath.Join(platform, ".dev"), filepath.Join(root, "data")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, file := range map[string]string{filepath.Join(platform, ".dev/ms.db"): dbFile(t, d), filepath.Join(root, "data/candles.db"): o.SQLitePath} {
		if err := os.Symlink(file, link); err != nil {
			t.Fatal(err)
		}
	}
	check := func(change, want string) {
		t.Helper()
		if _, err := d.Exec(change); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", command)
		cmd.Dir = platform
		cmd.Env = append(os.Environ(), "HOME="+root) // no sqlite3 rc file of the user
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
			t.Errorf("after %q: got %q %v, want %q", change, out, err, want)
		}
	}
	check(`SELECT 1`, "")
	// The import keeps the Go value of active, so a different one is no conflict.
	check(`UPDATE trades SET strategy_name=NULL; UPDATE prompt_versions SET engine_id=NULL, active=0`, "")
	for _, column := range []string{"position_id=99", "instrument='x'", "granularity='x'", "side='short'", "notional=2", "units=2", "entry_price=2",
		"entry_time='2026-07-22T08:00:01.000000Z'", "close_price=2", "close_time='2026-07-22T09:00:01.000000Z'", "leverage=2", "realized=2",
		"close_reason='x'", "strategy_hash='abc123'", "strategy_hash=NULL", "strategy_name='wti-s'"} {
		check(`CREATE TABLE kept AS SELECT * FROM trades; UPDATE trades SET `+column+` WHERE source_key='trade:1'`, "trades|trade:1\n")
		check(`DELETE FROM trades; INSERT INTO trades SELECT * FROM kept; DROP TABLE kept`, "")
	}
	for _, column := range []string{"prompt='x'", "created_by='x'", "created_at='2026-07-01T00:00:01.000000Z'", "engine_id=7"} {
		check(`CREATE TABLE kept AS SELECT * FROM prompt_versions; UPDATE prompt_versions SET `+column+` WHERE version=1`, "prompt_versions|filter|1\n")
		check(`DELETE FROM prompt_versions; INSERT INTO prompt_versions SELECT * FROM kept; DROP TABLE kept`, "")
	}
	check(`UPDATE trades SET strategy_name='x' WHERE source_key='trade:2'; UPDATE prompt_versions SET prompt='x' WHERE version=2`,
		"trades|trade:2\nprompt_versions|filter|2\n")
}

func TestPromptReimportKeepsHistory(t *testing.T) {
	d := testutil.DB(t)
	opts := fixture(t, 101)
	alterSource(t, opts, `INSERT INTO gate_prompts VALUES(8,'filter',1,'a','manual','2026-07-01T00:00:00.000Z',1)`)
	if r := run(t, d, opts); !r.Committed {
		t.Fatal(r)
	}
	alterSource(t, opts, `UPDATE gate_prompts SET active=0;
		INSERT INTO gate_prompts VALUES(9,'filter',2,'b','chat','2026-07-01T00:00:00.000Z',1)`)
	opts.DryRun = true
	if r := run(t, d, opts); !r.OK() || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
		return c.Name == "content:prompt_versions" && strings.Contains(c.Detail, "retained active 2")
	}) {
		t.Fatal("expected retained prompt activation")
	}
	alterSource(t, opts, "UPDATE gate_prompts SET prompt='changed' WHERE id=8")
	if run(t, d, opts).OK() {
		t.Fatal("retained activation masked prompt drift")
	}
	alterSource(t, opts, "UPDATE gate_prompts SET prompt='a' WHERE id=8")
	opts.DryRun = false
	if r := run(t, d, opts); !r.Committed || r.Tables["prompt_versions"].Inserted != 1 {
		t.Fatal(r)
	}
	if count(t, d, "SELECT count(*) FROM prompt_versions WHERE (engine_id=8 AND active=1) OR (engine_id=9 AND active=0)") != 2 {
		t.Fatal("bulk reimport lost history or replaced activation")
	}
}

func TestImportIsIdempotentAndChecksTheBooks(t *testing.T) {
	testImportIsIdempotentAndChecksTheBooks(t, testutil.DB(t))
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
	if first.Tables["candles"].Inserted != 3 || first.Tables["chat_messages"].Source != 1 || first.Tables["news"].Inserted != 2 {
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
	testReimportFollowsNewTradesAndFlagsVersionClashes(t, testutil.DB(t))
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
func alterSource(t *testing.T, o legacy.Options, qs ...string) {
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
	testAFailingStepReturnsAnErrorAndWritesNothing(t, testutil.DB(t))
}

func testAFailingStepReturnsAnErrorAndWritesNothing(t *testing.T, d *sql.DB) {
	opts := fixture(t, 101)
	// candles import first, then the signals step fails on the missing table
	alterSource(t, opts, `DROP TABLE signals`)
	if r, err := legacy.Run(ctx, d, opts); err == nil {
		t.Fatalf("a failing step must return an error, not a quiet rollback: %+v", r)
	}
	if n := imported(t, d); n != 0 {
		t.Fatalf("a failed import must leave nothing behind, found %d rows", n)
	}
}

func TestAnUnreadableCandleTimeIsSkippedAndNoted(t *testing.T) {
	testAnUnreadableCandleTimeIsSkippedAndNoted(t, testutil.DB(t))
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

// newsRows renders the three news tables in key order, so two imports can be compared row by row.
func newsRows(t *testing.T, d *sql.DB) []string {
	t.Helper()
	var out []string
	for _, tbl := range []string{"news", "news_provider_observations", "news_provider_state"} {
		rows, err := d.QueryContext(ctx, `SELECT * FROM `+tbl+` ORDER BY 1, 2, 3`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, tbl+fmt.Sprint(vals...))
		}
		rows.Close()
	}
	return out
}

func newsOnly(t *testing.T) legacy.Options {
	t.Helper()
	o := fixture(t, 101)
	o.NewsOnly = true
	return o
}

func TestDryRunReconcilesHistoryAndBalances(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	o.DryRun = true
	alterSource(t, o,
		`INSERT INTO signal_snapshots VALUES ('WTICO/USD','M5','2026-07-22T07:40:00Z',1,'{}',NULL,NULL,NULL,'text',NULL)`,
		`INSERT INTO gate_prompts VALUES (8,'filter',1,'test','manual','2026-07-01T00:00:00Z',1)`,
		`INSERT INTO memories VALUES (1,'test',2,'chat','2026-07-01T00:00:00Z','2026-07-02T00:00:00Z',0)`,
		`INSERT INTO signal_rechecks VALUES (1,'2026-07-22T07:40:00Z','WTICO/USD','M5','2026-07-22T08:00:00Z','ok',NULL,NULL)`,
		`CREATE TABLE predictions (id INTEGER PRIMARY KEY, instrument, granularity, candle_time, forming, price,
			horizon_bars, asked_at, provider, model, action, probabilities, confidence, quality, trend_confirmed, latency_ms, state)`,
		`INSERT INTO predictions VALUES(1,'WTICO/USD','M5','2026-01-01T00:00:00.000000000Z',1,NULL,3,
			'2026-01-01T00:01:00.000Z','test',NULL,'long','{"long":1,"short":0,"no_trade":0}',NULL,NULL,NULL,NULL,'{}')`,
		// The only known column that no import statement reads.
		`UPDATE news_provider_state SET cursor_news='cursor-1'`)
	r := run(t, d, o)
	if !r.OK() || r.Committed || imported(t, d) != 0 || count(t, d, "SELECT count(*) FROM predictions") != 0 || len(r.Tables) != 16 {
		t.Fatal(r)
	}
	if !slices.Contains(r.Invariants, legacy.Check{Name: "source columns", OK: true, Detail: "0 source columns are not imported []"}) {
		t.Errorf("known columns must pass the source columns check: %+v", r.Invariants)
	}
	for name, tr := range r.Tables {
		if tr.Source == 0 || tr.Source != tr.Destination || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
			src, dst, found := strings.Cut(c.Detail, ", destination ")
			return c.Name == "content:"+name && found && strings.HasPrefix(src, "source sha256=") &&
				strings.Contains(src, "range=[2026-") && strings.HasPrefix(dst, strings.TrimPrefix(src, "source "))
		}) {
			t.Errorf("missing matching summaries for %s", name)
		}
	}
	if !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
		return c.Name == "balances" && strings.Count(c.Detail, "start 100, cash 101") == 2
	}) {
		t.Error("missing balances")
	}
	// Keep the fixture evidence free of paths, agent IDs and budget notes.
	r.Agents, r.Instruments = nil, nil
	r.Notes = slices.DeleteFunc(r.Notes, func(s string) bool { return !strings.HasPrefix(s, "correlation_windows") })
	report, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(string(report))

	// Both books still add up after this drift, and all row counts agree.
	if _, err := d.Exec(`CREATE TRIGGER drift AFTER INSERT ON news_provider_state BEGIN
		UPDATE portfolio_account SET starting_balance=101,cash=102;
		UPDATE candles SET volume=0 WHERE volume IS NULL;
		UPDATE chat_messages SET content='private-value';
		UPDATE news SET title='private-value';
	END`); err != nil {
		t.Fatal(err)
	}
	r = run(t, d, o)
	for _, name := range []string{"balances", "content:portfolio_account", "content:candles", "content:chat_messages", "content:news"} {
		if !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool { return c.Name == name && !c.OK }) {
			t.Errorf("drift missed for %s", name)
		}
	}
	if r.OK() || imported(t, d) != 0 || strings.Contains(fmt.Sprint(r), "private-value") {
		t.Fatal("drift must fail without persisting or exposing content")
	}
}

// storedReport returns the newest report of import_runs.
func storedReport(t *testing.T, d *sql.DB) string {
	t.Helper()
	var s string
	if err := d.QueryRow("SELECT report FROM import_runs ORDER BY id DESC LIMIT 1").Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func urlHash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:12] }

func TestDryRunNamesEachDifferentRow(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	sources := func() string {
		t.Helper()
		var all []byte
		for _, path := range []string{o.SQLitePath, o.SettingsPath} {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, b...)
		}
		files, err := filepath.Glob(filepath.Join(filepath.Dir(o.SQLitePath), "*"))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x %v", sha256.Sum256(all), files)
	}
	before := sources()
	if !run(t, d, o).Committed {
		t.Fatal("first import")
	}
	second := run(t, d, o)
	o.DryRun = true
	dry := run(t, d, o)
	for name, tr := range second.Tables {
		if tr.Inserted != 0 || dry.Tables[name].Inserted != 0 {
			t.Errorf("a repeated import inserted rows into %s", name)
		}
	}
	if !second.Committed || !dry.OK() || dry.Differences != nil || dry.DifferenceCounts != nil {
		t.Fatalf("unchanged files must show no difference: %+v", dry)
	}
	if sources() != before {
		t.Fatal("an import changed the source files")
	}

	alterSource(t, o,
		`UPDATE news SET title='private-headline', summary='private-summary' WHERE url='https://a/1'`,
		`UPDATE candles SET close=1.0625 WHERE instrument='WTICO/USD' AND time LIKE '%07:45%'`,
		`UPDATE strategies SET prompt='private-prompt'`)
	before = sources()
	r := run(t, d, o)
	want := map[string][]legacy.Difference{
		"news":       {{Key: "WTICO/USD|2026-07-22T07:40:00.000000Z|" + urlHash("https://a/1"), State: "different"}},
		"candles":    {{Key: "WTICO/USD|M5|2026-07-22T07:45:00.000000Z", State: "different"}},
		"strategies": {{Key: "wti-s|1", State: "different"}},
	}
	if r.OK() || !reflect.DeepEqual(r.Differences, want) {
		t.Fatalf("differences %+v, want %+v", r.Differences, want)
	}
	if sources() != before {
		t.Fatal("a dry run changed the source files")
	}
	printed, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	stored := storedReport(t, d)
	for _, secret := range []string{"private-", "Oil rises", "https://", "1.0625", "never-read"} {
		if strings.Contains(string(printed)+stored, secret) {
			t.Errorf("a report holds %q", secret)
		}
	}
	for _, key := range []string{urlHash("https://a/1"), "07:45:00.000000Z|", "M5|2026", "wti-s"} {
		if strings.Contains(stored, key) {
			t.Errorf("the stored report holds the key %q", key)
		}
	}
	var counts legacy.Report
	if err := json.Unmarshal([]byte(stored), &counts); err != nil ||
		!maps.Equal(counts.DifferenceCounts, map[string]int{"news": 1, "candles": 1, "strategies": 1}) {
		t.Fatalf("stored counts %v %v", counts.DifferenceCounts, err)
	}
}

func TestDryRunNamesMissingUnexpectedAndUnreadableRows(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	o.DryRun = true
	alterSource(t, o, `INSERT INTO candles VALUES ('WTICO/USD','M5','private-time',1,1,1,1,1)`,
		`UPDATE news SET time='2026-07-22T07:40:00.000Z' WHERE url='https://a/2'`)
	if _, err := d.Exec(`INSERT INTO news(instrument,source,title,url,fetched_at)
		VALUES('XAU/USD','local','test','local','2026-07-22T07:40:00.000000Z'),
		('WTICO/USD','gdelt','No time','https://a/2','2026-07-22T07:42:00.000000Z');
		INSERT INTO news(instrument,source,title,url,time,fetched_at)
		VALUES('XAU/USD','local','lost','broken','2026-99-99T00:00:00.000000Z','2026-07-22T07:40:00.000000Z'),
		('WTICO/USD','gdelt','kept','https://a/1','2026-99-99T00:00:00.000000Z','2026-07-22T07:42:00.000000Z');
		CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.provider='gnews' BEGIN
		DELETE FROM news WHERE url IN ('local','broken');
		DELETE FROM news_provider_observations WHERE provider='gdelt';
		UPDATE portfolio_account SET cash=102;
		INSERT INTO signals (instrument,granularity,time,kind,signal) VALUES ('XAU/USD','H1','2026-07-22T07:00:00.000000Z','impulse','buy');
		UPDATE news_provider_state SET provider='private-provider' WHERE rowid=NEW.rowid; END`); err != nil {
		t.Fatal(err)
	}
	r := run(t, d, o)
	badTime := "unreadable-" + urlHash("2026-99-99T00:00:00.000000Z")
	want := map[string][]legacy.Difference{
		"candles": {{Key: "WTICO/USD|M5|unreadable-" + urlHash("private-time"), State: "unreadable"}},
		"news": {{Key: "WTICO/USD|" + badTime + "|" + urlHash("https://a/1"), State: "unreadable"},
			{Key: "XAU/USD|" + badTime + "|" + urlHash("broken"), State: "unreadable"},
			{Key: "XAU/USD|none|" + urlHash("local"), State: "missing"},
			{Key: "WTICO/USD|2026-07-22T07:40:00.000000Z|" + urlHash("https://a/2"), State: "different"}},
		"news_provider_observations": {{Key: "WTICO/USD|gdelt|" + urlHash("https://a/2") + "|none", State: "missing"}},
		"news_provider_state": {{Key: urlHash("private-provider|WTICO/USD"), State: "unexpected"},
			{Key: "gnews|WTICO/USD", State: "missing"}},
		"portfolio_account": {{Key: "account", State: "different"}},
		"signals":           {{Key: "XAU/USD|H1|2026-07-22T07:00:00.000000Z|impulse", State: "unexpected"}},
	}
	if r.OK() {
		t.Fatal("the drift must fail")
	}
	for name := range want {
		if !reflect.DeepEqual(r.Differences[name], want[name]) {
			t.Errorf("%s: %+v, want %+v", name, r.Differences[name], want[name])
		}
	}
	if len(r.Differences) != len(want) || strings.Contains(fmt.Sprint(r)+storedReport(t, d), "private-") {
		t.Errorf("differences %+v", r.Differences)
	}
}

func TestDryRunNamesEachLostGoPredictionOfOneCandle(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	o.DryRun = true
	alterSource(t, o, `CREATE TABLE predictions (id INTEGER PRIMARY KEY, instrument, granularity, candle_time, forming, price,
		horizon_bars, asked_at, provider, model, action, probabilities, confidence, quality, trend_confirmed, latency_ms, state)`)
	for i := range 3 {
		if _, err := d.Exec(`INSERT INTO predictions VALUES(?,NULL,'WTICO/USD','M5','2026-01-01T00:00:00.000Z',1,0.5,3,
			?,'typesafe-jev',NULL,'short','{"short":1,"long":0,"no_trade":0}',0.5,3,1,1,'{}')`,
			i+1, fmt.Sprintf("2026-01-01T00:0%d:00.000Z", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.provider='gnews' BEGIN
		DELETE FROM predictions WHERE id<3; END`); err != nil {
		t.Fatal(err)
	}
	lost := legacy.Difference{Key: "none|WTICO/USD|M5|2026-01-01T00:00:00.000000Z", State: "missing"}
	if r := run(t, d, o); !reflect.DeepEqual(r.Differences["predictions"], []legacy.Difference{lost, lost}) {
		t.Fatalf("want two missing predictions, got %+v", r.Differences["predictions"])
	}
}

func TestDryRunReportsSourceSchemaGaps(t *testing.T) {
	d, o := testutil.DB(t), fixture(t, 101)
	o.DryRun = true
	r := run(t, d, o)
	if !r.OK() || !slices.Contains(r.Notes, "predictions not compared: the source has no such table") {
		t.Fatalf("the optional predictions table must be noted: %+v", r)
	}
	alterSource(t, o, `ALTER TABLE candles ADD COLUMN spread REAL`, `ALTER TABLE news ADD COLUMN lang TEXT`,
		`ALTER TABLE bot_state ADD COLUMN note TEXT`, `ALTER TABLE positions ADD COLUMN note TEXT`)
	for _, tc := range []struct {
		newsOnly bool
		want     string
	}{{false, "4 source columns are not imported [bot_state.note candles.spread news.lang positions.note]"}, {true, "1 source columns are not imported [news.lang]"}} {
		o.NewsOnly = tc.newsOnly
		r := run(t, d, o)
		if r.OK() || !slices.Contains(r.Invariants, legacy.Check{Name: "source columns", Detail: tc.want}) {
			t.Errorf("unknown columns missed (news only %t): %+v", tc.newsOnly, r.Invariants)
		}
	}
	o.NewsOnly = false
	alterSource(t, o, `DROP TABLE memories`)
	if _, err := legacy.Run(ctx, d, o); err == nil || !strings.Contains(err.Error(), "memories") {
		t.Fatalf("a missing table must fail the run and be named: %v", err)
	}
}

func TestImportErrorsHoldNoSourceValue(t *testing.T) {
	const at = "2026-07-22T07:40:00.000000Z"
	for change, step := range map[string]string{
		`UPDATE strategies SET version='private-value'`:                              "import strategies",
		`INSERT INTO memories VALUES (1,'x','private-value','chat','2026','2026',0)`: "import standing_rules",
		`UPDATE candles SET close='private-value' WHERE instrument='XAU/USD'`:        "import candles",
		// A time error also names the row.
		`UPDATE signals SET time='private-value'`: "import signals: WTICO/USD|M5|supertrend-flip: unrecognised time",
		`INSERT INTO signal_snapshots (instrument,granularity,time,schema_version,snapshot) VALUES ('WTICO/USD','M5','private-value',1,'{}')`: "import signal_snapshots: WTICO/USD|M5: unrecognised time",
		`UPDATE strategies SET created_at='private-value'`:                                                      "import strategies: strategy:1: unrecognised time",
		`UPDATE bot_trades SET entry_time='private-value'`:                                                      "import trades: trade:1: unrecognised time",
		`UPDATE bot_trades SET close_time='private-value'`:                                                      "import trades: trade:1: unrecognised time",
		`UPDATE bot_journal SET at='private-value' WHERE id=2`:                                                  "import bot_journal: journal:2: unrecognised time",
		`UPDATE chat_threads SET created_at='private-value'`:                                                    "import chat: thread:1: unrecognised time",
		`UPDATE chat_messages SET created_at='private-value' WHERE content <> 'orphan'`:                         "import chat: message:1: unrecognised time",
		`INSERT INTO memories VALUES (3,'x',1,'chat','private-value','` + at + `',0)`:                           "import standing_rules: memory:3: unrecognised time",
		`INSERT INTO memories VALUES (4,'x',1,'chat','` + at + `','private-value',0)`:                           "import standing_rules: memory:4: unrecognised time",
		`INSERT INTO gate_prompts VALUES (5,'filter',1,'x','manual','private-value',1)`:                         "import prompt_versions: prompt:5: unrecognised time",
		`INSERT INTO signal_rechecks VALUES (6,'private-value','WTICO/USD','M5','` + at + `','valid','x',NULL)`: "import rechecks: recheck:6: unrecognised time",
		`INSERT INTO signal_rechecks VALUES (7,'` + at + `','WTICO/USD','M5','private-value','valid','x',NULL)`: "import rechecks: recheck:7: unrecognised time",
		`UPDATE news SET fetched_at='private-value' WHERE url='https://a/1'`: "import news: WTICO/USD|" + at + "|" +
			urlHash("https://a/1") + ": fetched_at: unrecognised time",
		`UPDATE news_provider_observations SET first_seen_at='private-value' WHERE provider_item_id='item-1'`: "import news_provider_observations: WTICO/USD|newsapi-ai|" +
			urlHash("item-1") + "|" + at + ": first_seen_at: unrecognised time",
	} {
		d, o := testutil.DB(t), fixture(t, 101)
		alterSource(t, o, change)
		for _, dry := range []bool{true, false} {
			o.DryRun = dry
			if _, err := legacy.Run(ctx, d, o); err == nil || !strings.HasPrefix(err.Error(), step) || strings.Contains(err.Error(), "private-value") {
				t.Errorf("%s (dry=%t): %v", change, dry, err)
			}
		}
	}
}

func buildImport(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "import")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/import").CombinedOutput(); err != nil {
		t.Fatalf("build import: %v %s", err, out)
	}
	return bin
}

func dbFile(t *testing.T, d *sql.DB) string {
	t.Helper()
	var seq int
	var name, path string
	if err := d.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestImportCommandNamesAnUnknownColumn(t *testing.T) {
	bin, path, o := buildImport(t), dbFile(t, testutil.DB(t)), fixture(t, 101)
	dryRun := func() (string, int) {
		cmd := exec.Command(bin, "--sqlite", o.SQLitePath, "--settings", o.SettingsPath, "--db", path)
		out, _ := cmd.Output()
		return string(out), cmd.ProcessState.ExitCode()
	}
	if out, exit := dryRun(); exit != 0 || !strings.Contains(out, "ok   source columns: 0 ") {
		t.Fatalf("known columns: exit %d\n%s", exit, out)
	}
	alterSource(t, o, `ALTER TABLE candles ADD COLUMN spread REAL`)
	// One FAIL line: every content check still passes.
	if out, exit := dryRun(); exit != 3 || strings.Count(out, "FAIL") != 1 || !strings.Contains(out, "ok   content:candles") ||
		!strings.Contains(out, "FAIL source columns: 1 source columns are not imported [candles.spread]") {
		t.Fatalf("unknown column: exit %d\n%s", exit, out)
	}
}

func TestImportCommandListsDifferences(t *testing.T) {
	bin := buildImport(t)
	d, o := testutil.DB(t), fixture(t, 101)
	alterSource(t, o, `WITH RECURSIVE n(i) AS (SELECT 10 UNION ALL SELECT i+1 FROM n WHERE i<34)
		INSERT INTO candles SELECT 'BCO/USD','M1','2026-07-22T08:'||i||':00.000Z',1,1,1,1,1 FROM n`)
	if !run(t, d, o).Committed {
		t.Fatal("import")
	}
	alterSource(t, o, `UPDATE candles SET close=2 WHERE instrument='BCO/USD'`)
	// The import loses one Go candle, whose key sorts after all different rows.
	if _, err := d.Exec(`INSERT INTO candles VALUES ('XAU/USD','M1','2026-07-22T08:00:00.000000Z',1,1,1,1,1);
		DELETE FROM news_provider_state;
		CREATE TRIGGER drift AFTER INSERT ON news_provider_state BEGIN DELETE FROM candles WHERE instrument='XAU/USD' AND granularity='M1'; END`); err != nil {
		t.Fatal(err)
	}
	path := dbFile(t, d)
	for asJSON, keys := range map[bool]int{false: 19, true: 25} {
		out, err := exec.Command(bin, "--sqlite", o.SQLitePath, "--settings", o.SettingsPath, "--db", path, fmt.Sprintf("--json=%t", asJSON)).Output()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 3 || strings.Count(string(out), "BCO/USD|M1|") != keys {
			t.Errorf("json=%t: want exit 3 and %d different keys, got %v\n%s", asJSON, keys, err, out)
		}
		if !asJSON && !strings.Contains(string(out), "candles: 26 rows, first 20 shown\n    missing     XAU/USD|M1|2026-07-22T08:00:00.000000Z\n    different   BCO/USD|M1|2026-07-22T08:10:00.000000Z") {
			t.Errorf("text report: %s", out)
		}
	}
}

func TestDryRunRequiresBothAccounts(t *testing.T) {
	for _, missing := range []string{"source", "destination"} {
		d, o := testutil.DB(t), fixture(t, 101)
		o.DryRun = true
		if missing == "source" {
			alterSource(t, o, "DELETE FROM portfolio")
		} else if _, err := d.Exec(`CREATE TRIGGER drift AFTER INSERT ON portfolio_account BEGIN
			DELETE FROM portfolio_account;
		END`); err != nil {
			t.Fatal(err)
		}
		r := run(t, d, o)
		if r.OK() || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
			return c.Name == "balances" && !c.OK && strings.Contains(c.Detail, "missing "+missing)
		}) {
			t.Fatal(r)
		}
	}
}

func TestDryRunChecksRetainedHistory(t *testing.T) {
	d, o := testutil.DB(t), newsOnly(t)
	o.DryRun = true
	if _, err := d.Exec(`INSERT INTO news(instrument,source,title,url,fetched_at)
		VALUES('XAU/USD','local','test','local','2026-07-22T07:40:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	if r := run(t, d, o); !r.OK() || len(r.Tables) != 3 || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
		return c.Name == "content:news" && strings.Contains(c.Detail, "retained 1")
	}) {
		t.Fatal(r)
	}
	if _, err := d.Exec(`CREATE TRIGGER drift AFTER INSERT ON news BEGIN
		UPDATE news SET title='drift' WHERE source='local';
	END`); err != nil {
		t.Fatal(err)
	}
	if r := run(t, d, o); r.OK() || count(t, d, "SELECT count(*) FROM news WHERE title='test'") != 1 {
		t.Fatal(r)
	}
}

func TestChecksProviderAcrossAllWrites(t *testing.T) {
	for _, tc := range []struct {
		table, change string
		newsOnly      bool
	}{
		{"news", "requests_used=1", false},
		{"agents", "requests_used=1", false},
		{"news", "disabled_until='2099-01-01T00:00:00.000000Z'", true},
	} {
		d, o := testutil.DB(t), fixture(t, 101)
		o.NewsOnly = tc.newsOnly
		if _, err := d.Exec(`INSERT INTO news_provider_state(provider,instrument,requests_used,disabled_until)
			VALUES('gnews','WTICO/USD',10,'2099-02-01T00:00:00.000000Z');
			CREATE TRIGGER drift AFTER INSERT ON ` + tc.table + ` BEGIN
			UPDATE news_provider_state SET ` + tc.change + ` WHERE provider='gnews'; END`); err != nil {
			t.Fatal(err)
		}
		before := newsRows(t, d)
		for _, dryRun := range []bool{true, false} {
			o.DryRun = dryRun
			r := run(t, d, o)
			if r.OK() || r.Committed || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
				return c.Name == "content:news_provider_state" && !c.OK
			}) || !slices.Equal(before, newsRows(t, d)) {
				t.Errorf("expected rollback for %+v, dryRun=%t", tc, dryRun)
			}
		}
	}
}

func TestDryRunChecksProviderState(t *testing.T) {
	d := testutil.DB(t)
	o := newsOnly(t)
	o.DryRun = true
	check := func(wantOK bool, retained, extra int) string {
		t.Helper()
		r := run(t, d, o)
		if tr := r.Tables["news_provider_state"]; tr.Source == 0 || tr.Source+extra != tr.Destination {
			t.Fatalf("expected %d extra provider rows: %+v", extra, tr)
		}
		if r.OK() != wantOK || r.Committed {
			t.Fatalf("dry run: %+v", r)
		}
		for _, c := range r.Invariants {
			if c.Name == "content:news_provider_state" {
				if c.OK != wantOK || !strings.Contains(c.Detail, fmt.Sprintf("expected retained %d", retained)) {
					t.Fatalf("provider check: %+v", c)
				}
				return c.Detail
			}
		}
		t.Fatal("missing provider check")
		return ""
	}
	alterSource(t, o, `UPDATE news_provider_state SET requests_used=7 WHERE provider='gnews'`)
	fresh := check(true, 0, 0)
	source, dest, found := strings.Cut(fresh, ", destination ")
	if !found || !strings.HasPrefix(source, "source sha256=") || strings.TrimPrefix(source, "source ") != strings.TrimSuffix(dest, ", expected retained 0") {
		t.Fatalf("source and destination summaries differ: %s", fresh)
	}
	for _, instant := range []string{"2026-07-22T07:40:00.000000Z", "2099-01-01T00:00:00.000000Z"} {
		if strings.Count(fresh, instant) != 2 {
			t.Fatalf("expected both time ranges: %s", fresh)
		}
	}
	o.NewsOnly = false
	if got := check(true, 0, 0); got != fresh || imported(t, d) != 0 {
		t.Fatalf("full dry run: %s", got)
	}
	o.NewsOnly = true
	if _, err := d.Exec(`INSERT INTO news_provider_state (provider,instrument,requests_used,disabled_until)
		VALUES ('gnews','WTICO/USD',10,NULL),('newsapi-ai','*',0,'2099-02-01T00:00:00.000000Z'),('local','*',1,NULL),
		('newsapi-ai','WTICO/USD',1,'2099-01-30T00:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	before := newsRows(t, d)
	if got := check(true, 4, 1); !strings.Contains(got, "2099-02-01") || !slices.Equal(before, newsRows(t, d)) {
		t.Fatalf("retained state: %s", got)
	}
	if _, err := d.Exec(`CREATE TRIGGER drift AFTER UPDATE OF requests_used ON news_provider_state BEGIN
		UPDATE news_provider_state SET disabled_reason='private detail' WHERE provider=NEW.provider AND instrument=NEW.instrument;
	END`); err != nil {
		t.Fatal(err)
	}
	if got := check(false, 4, 1); strings.Contains(got, "private detail") {
		t.Fatalf("leaked provider state: %s", got)
	}
	if _, err := d.Exec(`DELETE FROM news_provider_state WHERE provider='local'`); err != nil {
		t.Fatal(err)
	}
	before = newsRows(t, d)
	if got := check(false, 3, 0); strings.Contains(got, "private detail") || !slices.Equal(before, newsRows(t, d)) {
		t.Fatal("equal-count drift must fail without leaking or persisting changes")
	}
}

func TestDryRunReportsInvalidProviderData(t *testing.T) {
	bin := buildImport(t)
	for _, tc := range []struct{ name, source, dest string }{
		{"source count", `UPDATE news_provider_state SET requests_used='private-value'`, ""},
		{"source time", `UPDATE news_provider_state SET disabled_until='private-value'`, ""},
		{"existing count", "", `INSERT INTO news_provider_state (provider,instrument,requests_used) VALUES ('local','*','private-value')`},
		{"staged count", "", `CREATE TRIGGER drift AFTER INSERT ON news_provider_state BEGIN
			UPDATE news_provider_state SET requests_used='private-value'; END`},
		{"staged renamed", "", `CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.provider='gnews' BEGIN
			UPDATE news_provider_state SET provider='private-value' WHERE rowid=NEW.rowid; END`},
		{"staged numeric blob", `UPDATE news_provider_state SET requests_used=7 WHERE provider='gnews'`,
			`CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.provider='gnews' BEGIN
			UPDATE news_provider_state SET requests_used=CAST(NEW.requests_used AS BLOB) WHERE rowid=NEW.rowid; END`},
		{"source literal blob", `UPDATE news_provider_state SET requests_used=X'37'`, ""},
		{"staged reason", "", `CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.disabled_reason IS NOT NULL BEGIN
			UPDATE news_provider_state SET disabled_reason=CAST(NEW.disabled_reason AS BLOB) WHERE rowid=NEW.rowid; END`},
		{"staged provider", "", `CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.provider='gnews' BEGIN
			UPDATE news_provider_state SET provider=CAST(NEW.provider AS BLOB) WHERE rowid=NEW.rowid; END`},
		{"staged instrument", "", `CREATE TRIGGER drift AFTER INSERT ON news_provider_state WHEN NEW.provider='gnews' BEGIN
			UPDATE news_provider_state SET instrument=CAST(NEW.instrument AS BLOB) WHERE rowid=NEW.rowid; END`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newsOnly(t)
			if tc.source != "" {
				alterSource(t, o, tc.source)
			}
			d := testutil.DB(t)
			if tc.dest != "" {
				if _, err := d.Exec(tc.dest); err != nil {
					t.Fatal(err)
				}
			}
			path := dbFile(t, d)
			before := newsRows(t, d)
			for _, asJSON := range []bool{false, true} {
				cmd := exec.Command(bin, "--news", "--sqlite", o.SQLitePath, "--db", path, fmt.Sprintf("--json=%t", asJSON))
				out, err := cmd.Output()
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 3 || strings.Contains(string(exit.Stderr), "private-value") || strings.Contains(string(out), "private-value") {
					t.Fatalf("expected sanitized exit 3 (json=%t), got %v", asJSON, err)
				}
				if !slices.Equal(before, newsRows(t, d)) {
					t.Fatal("provider failure must roll back")
				}
				if asJSON {
					var r legacy.Report
					if json.Unmarshal(out, &r) != nil || r.Committed || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
						return c.Name == "content:news_provider_state" && !c.OK
					}) {
						t.Fatal("missing failed provider check in JSON")
					}
					if strings.HasPrefix(tc.name, "staged") {
						tr := r.Tables["news_provider_state"]
						if tr.Source == 0 || tr.Source != tr.Destination || (tc.name != "staged renamed" && !strings.Contains(string(out), "invalid provider row")) {
							t.Fatalf("expected sanitized failure at equal counts: %+v", r)
						}
					}
				} else if !strings.Contains(string(out), "FAIL content:news_provider_state") {
					t.Fatal("missing failed provider check in text")
				}
			}
		})
	}
}

func TestDryRunReportsInvalidStagedProviderTime(t *testing.T) {
	d := testutil.DB(t)
	o := newsOnly(t)
	o.DryRun = true
	if _, err := d.Exec(`CREATE TRIGGER drift AFTER INSERT ON news_provider_state BEGIN
		UPDATE news_provider_state SET disabled_until='2099-99-01T00:00:00.000000Z';
	END`); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		before := newsRows(t, d)
		r := run(t, d, o)
		if r.OK() || r.Committed || !slices.Equal(before, newsRows(t, d)) {
			t.Fatalf("invalid timestamp must fail and roll back: %+v", r)
		}
		for _, c := range r.Invariants {
			if c.Name == "content:news_provider_state" && !c.OK && c.Detail == "invalid provider timestamp" {
				return
			}
		}
		t.Fatalf("missing sanitized failure: %+v", r.Invariants)
	}
	check()
	// Fire the trigger ahead of the import to exercise an already-invalid destination.
	if _, err := d.Exec(`INSERT INTO news_provider_state (provider,instrument) VALUES ('local','*')`); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestNewsImportIsIdempotentAndCarriesBudgetsAndWindows(t *testing.T) {
	d := testutil.DB(t)
	opts := newsOnly(t)
	first := run(t, d, opts)
	if !first.Committed {
		t.Fatalf("first news import: %+v", first)
	}
	want := newsRows(t, d)
	// Node keeps the first sighting; a changed source value must not move the stored one either
	alterSource(t, opts, `UPDATE news_provider_observations SET first_seen_at='2026-08-01T00:00:00.000Z'`)
	opts.DryRun = true
	if r := run(t, d, opts); !r.OK() || !slices.ContainsFunc(r.Invariants, func(c legacy.Check) bool {
		return c.Name == "content:news_provider_observations" && strings.Contains(c.Detail, "retained first_seen_at 2")
	}) {
		t.Fatal("expected retained first sightings")
	}
	alterSource(t, opts, "UPDATE news_provider_observations SET publisher='changed' WHERE provider_item_id='item-1'")
	if run(t, d, opts).OK() {
		t.Fatal("retained first sighting masked publisher drift")
	}
	alterSource(t, opts, "UPDATE news_provider_observations SET publisher='reuters' WHERE provider_item_id='item-1'")
	opts.DryRun = false
	second := run(t, d, opts)
	if !second.Committed {
		t.Fatalf("second news import: %+v", second)
	}
	for name, tr := range second.Tables {
		if tr.Inserted != 0 {
			t.Fatalf("re-run inserted %d rows into %s", tr.Inserted, name)
		}
	}
	if got := newsRows(t, d); !slices.Equal(got, want) {
		t.Fatalf("a second import changed the rows:\n got %v\nwant %v", got, want)
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_observations WHERE provider_item_id='item-1' AND first_seen_at='2026-07-22T07:41:00.000000Z'`); n != 1 {
		t.Fatal("first_seen_at must keep the first value")
	}

	if n := count(t, d, `SELECT count(*) FROM news WHERE source='poll-marker'`); n != 0 {
		t.Fatalf("poll markers must not arrive, found %d", n)
	}
	if n := count(t, d, `SELECT count(*) FROM news WHERE url='https://a/2' AND time IS NULL`); n != 1 {
		t.Fatal("a news row without a time must arrive with a NULL time")
	}
	for _, note := range []string{"news budget gnews: 5 requests used", "news budget newsapi-ai: 300 requests used"} {
		if !slices.Contains(first.Notes, note) {
			t.Fatalf("missing note %q in %v", note, first.Notes)
		}
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_state WHERE provider='newsapi-ai' AND instrument='*'
		AND disabled_reason='rate limited HTTP 429' AND disabled_until='2099-01-01T00:00:00.000000Z'`); n != 1 {
		t.Fatal("the key-wide disable window must arrive with the same instant and reason")
	}
}

func TestNewsReimportNeverLowersACountOrClosesAWindow(t *testing.T) {
	d := testutil.DB(t)
	opts := newsOnly(t)
	if r := run(t, d, opts); !r.Committed {
		t.Fatalf("first news import: %+v", r)
	}
	alterSource(t, opts,
		// a later window with a lower count: the window arrives, the stored count stays
		`UPDATE news_provider_state SET requests_used=2, disabled_reason='quota', disabled_until='2099-02-01T00:00:00.000Z' WHERE provider='gnews'`,
		`UPDATE news_provider_state SET disabled_reason=NULL, disabled_until=NULL WHERE instrument='*'`,
		`UPDATE news_provider_state SET requests_used=400, last_attempt_at='2026-07-23T00:00:00.000Z' WHERE provider='newsapi-ai' AND instrument='WTICO/USD'`)
	r := run(t, d, opts)
	if !r.Committed || r.Tables["news_provider_state"].Inserted != 2 {
		t.Fatalf("only the higher count and the later window may replace their rows: %+v", r)
	}
	var used int
	if err := d.QueryRowContext(ctx, `SELECT requests_used FROM news_provider_state WHERE provider='gnews'`).Scan(&used); err != nil || used != 5 {
		t.Fatalf("a lower source count must keep the stored 5, got %d %v", used, err)
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_state WHERE provider='gnews'
		AND disabled_reason='quota' AND disabled_until='2099-02-01T00:00:00.000000Z'`); n != 1 {
		t.Fatal("a later source window must replace the stored one")
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_state WHERE provider='newsapi-ai' AND instrument='WTICO/USD'
		AND requests_used=400 AND last_attempt_at='2026-07-23T00:00:00.000000Z'`); n != 1 {
		t.Fatal("a higher source count must replace the row")
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_state WHERE instrument='*'
		AND disabled_reason='rate limited HTTP 429' AND disabled_until='2099-01-01T00:00:00.000000Z'`); n != 1 {
		t.Fatal("a NULL source window with the same count must leave the stored window open")
	}
	if !slices.Contains(r.Notes, "news budget newsapi-ai: 400 requests used") {
		t.Fatalf("the budget note must follow the stored count: %v", r.Notes)
	}

	alterSource(t, opts,
		// a higher count with a NULL window, and a higher count with an earlier window: the count arrives, the stored window stays
		`UPDATE news_provider_state SET requests_used=10, disabled_reason=NULL, disabled_until=NULL WHERE provider='gnews'`,
		`UPDATE news_provider_state SET requests_used=3, disabled_reason='earlier', disabled_until='2098-01-01T00:00:00.000Z' WHERE instrument='*'`)
	if r := run(t, d, opts); !r.Committed || r.Tables["news_provider_state"].Inserted != 2 {
		t.Fatalf("both higher counts must replace their rows: %+v", r)
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_state WHERE provider='gnews' AND requests_used=10
		AND disabled_reason='quota' AND disabled_until='2099-02-01T00:00:00.000000Z'`); n != 1 {
		t.Fatal("a higher source count with a NULL source window must keep the stored window and reason")
	}
	if n := count(t, d, `SELECT count(*) FROM news_provider_state WHERE instrument='*' AND requests_used=3
		AND disabled_reason='rate limited HTTP 429' AND disabled_until='2099-01-01T00:00:00.000000Z'`); n != 1 {
		t.Fatal("a higher source count with an earlier source window must keep the stored window and reason")
	}
}

func TestNewsOnlyTouchesNothingElse(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.ExecContext(ctx, `INSERT INTO portfolio_account (id, starting_balance, cash, halted, peak_equity, created_at)
		VALUES (1, 500, 450, 0, NULL, '2026-07-01T00:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	opts := newsOnly(t)
	// an open Node position fails the full import's cash check; the news mode does not run it
	alterSource(t, opts, `INSERT INTO positions (id) VALUES (1)`)
	r := run(t, d, opts)
	if !r.Committed {
		t.Fatalf("news import: %+v", r.Invariants)
	}
	var cash float64
	if err := d.QueryRowContext(ctx, `SELECT cash FROM portfolio_account WHERE id=1`).Scan(&cash); err != nil || cash != 450 {
		t.Fatalf("portfolio_account must stay unchanged, cash %v %v", cash, err)
	}
	if n := count(t, d, `SELECT count(*) FROM agents`) + count(t, d, `SELECT count(*) FROM candles`); n != 0 {
		t.Fatalf("the news mode wrote %d agent or candle rows", n)
	}
	if n := count(t, d, `SELECT count(*) FROM news`); n != 2 {
		t.Fatalf("news rows %d, want 2", n)
	}
}

func TestAnUnreadableNewsTimeBlocksTheCommit(t *testing.T) {
	d := testutil.DB(t)
	opts := newsOnly(t)
	alterSource(t, opts, `INSERT INTO news VALUES ('WTICO/USD','x','bad','garbage',NULL,'https://a/3',NULL,NULL,0,'2026-07-22T07:44:00.000Z',NULL)`)
	if r, err := legacy.Run(ctx, d, opts); err == nil || !strings.Contains(err.Error(), "import news:") {
		t.Fatalf("an unreadable time must fail the news step: %v %+v", err, r)
	}
	if n := count(t, d, `SELECT count(*) FROM news`); n != 0 {
		t.Fatalf("a failed import must leave no news rows, found %d", n)
	}
}

func TestSnapshotHoldsTheCommittedStateWhileTheEngineWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	dir := filepath.Join(t.TempDir(), "snap ?#%")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", dir)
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
	snap, cleanup, err := legacy.OpenCopy(path)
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
