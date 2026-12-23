package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/evaluation"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/migrations"
)

func TestStrategyReviewsRoute(t *testing.T) {
	hs, st := setup(t)
	get := func(status int, want map[string]any) {
		t.Helper()
		code, got := call(t, "GET", hs.URL+"/api/v1/strategy-reviews", "", "", nil)
		if code != status || want != nil && !reflect.DeepEqual(got, want) {
			t.Fatalf("got %d %v, want %d %v", code, got, status, want)
		}
	}
	get(200, map[string]any{"ok": true, "reviews": []any{}})

	meanR, excessR := 0.25, 0.5
	stored, err := json.Marshal([]evaluation.ReviewEntry{{Name: "Trend", Version: 3, Pairs: []string{"XAU/USD|H1"}, Verdict: evaluation.Keep,
		Reason: "The excess is positive.", Trades: 90, Days: 65, MeanR: &meanR, ExcessR: &excessR,
		Decision: &evaluation.Decision{Checkpoint: 60, Days: 61, MeanR: 0.75, ExcessR: 1.5, ExcessRInterval: [2]float64{0.125, 2.5}}}})
	if err != nil {
		t.Fatal(err)
	}
	// The first row holds what the review job stores. Its expected names are those of reviewsSchema in web/lib/contract.ts.
	// The last row has a field that the api does not know, so it shows that the stored entries pass through.
	for _, row := range [][]any{
		{"2026-01-17T06:00:00.000000Z", "2026-01-17T06:20:00.000000Z", nil, string(stored)},
		{"2026-01-03T06:00:00.000000Z", "2026-01-05T09:30:00.000000Z", nil, `[]`},
		{"2026-01-10T06:00:00.000000Z", "2026-01-10T06:20:00.000000Z", "2026-01-04T12:00:00.000000Z", `[{"name":"Trend","later":null}]`},
	} {
		if _, err := st.DB.Exec("INSERT INTO strategy_reviews(due_at,reviewed_at,balance_reset_at,entries) VALUES(?,?,?,?)", row...); err != nil {
			t.Fatal(err)
		}
	}
	get(200, map[string]any{"ok": true, "reviews": []any{
		map[string]any{"dueAt": "2026-01-17T06:00:00Z", "reviewedAt": "2026-01-17T06:20:00Z", "balanceResetAt": nil,
			"entries": []any{map[string]any{"name": "Trend", "version": 3.0, "pairs": []any{"XAU/USD|H1"}, "verdict": "keep",
				"reason": "The excess is positive.", "trades": 90.0, "days": 65.0, "meanR": 0.25, "excessR": 0.5,
				"decision": map[string]any{"checkpoint": 60.0, "days": 61.0, "meanR": 0.75, "excessR": 1.5, "excessRInterval": []any{0.125, 2.5}}}}},
		map[string]any{"dueAt": "2026-01-10T06:00:00Z", "reviewedAt": "2026-01-10T06:20:00Z", "balanceResetAt": "2026-01-04T12:00:00Z",
			"entries": []any{map[string]any{"name": "Trend", "later": nil}}},
		map[string]any{"dueAt": "2026-01-03T06:00:00Z", "reviewedAt": "2026-01-05T09:30:00Z", "balanceResetAt": nil, "entries": []any{}},
	}})

	if _, err := st.DB.Exec("DROP TABLE strategy_reviews"); err != nil {
		t.Fatal(err)
	}
	get(500, nil)
}

func TestEvaluationRoute(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "evaluation.db")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d, err := db.Open(ctx, path)
	check(err)
	defer d.Close()
	check(db.MigrateSQLite(ctx, d, migrations.SQLite))
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := d.Exec(query, args...)
		check(err)
	}
	ro, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	check(err)
	defer ro.Close()
	s := New(Config{}, queue.NewDB(ro), slog.Default())
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	s.tails.now = func() time.Time { return now }
	request := func(method, query string, status int) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(method, "http://localhost/api/v1/evaluation"+query, nil))
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, query, w.Code, w.Body)
		}
		var result map[string]any
		if status == 200 {
			check(json.Unmarshal(w.Body.Bytes(), &result))
		}
		return result
	}
	get := func(query string) map[string]any { return request("GET", query, 200) }
	// Fixed expectations from scripts/signal-server.mjs /api/evaluation plus Go's gate and freshness.
	empty := map[string]any{"ok": true, "scoreboard": []any{}, "audit": []any{}, "baselines": nil,
		"axisExpectancy": nil, "gateDisagreement": nil, "stale": nil}
	if got := get(""); !reflect.DeepEqual(got, empty) {
		t.Fatalf("empty response: %v", got)
	}
	request("POST", "", 405)
	candle := func(inst, gran string, at time.Time) {
		exec("INSERT INTO candles VALUES(?,?,?,100,101,99,100,0)", inst, gran, db.TS(at))
	}
	candle("OTHER", "M5", now)
	candle("WTICO/USD", "H1", now)
	candle("WTICO/USD", "unknown", now)
	for _, tc := range []struct {
		age   time.Duration
		stale bool
	}{{15*time.Minute + time.Microsecond, true}, {15 * time.Minute, false}, {14 * time.Minute, false}} {
		candle("WTICO/USD", "M5", now.Add(-tc.age))
		if got := get("")["stale"]; got != tc.stale {
			t.Fatalf("age %v: stale=%v", tc.age, got)
		}
	}
	if v, ok := get("?granularity=unknown")["stale"]; !ok || v != nil {
		t.Fatalf("unknown duration: %v, present=%v", v, ok)
	}

	_, _, err = settings.Write(ctx, d, settings.FromImport, map[string]any{"instrument": "XAU/USD", "granularity": "H1"}, nil)
	check(err)
	start := now.Add(-19 * time.Hour)
	for i := range 20 {
		candle("XAU/USD", "H1", start.Add(time.Duration(i)*time.Hour))
	}
	exec("INSERT INTO signals(instrument,granularity,time,kind,signal,price,verdict) VALUES('XAU/USD','H1',?,'supertrend-flip','buy',100,'alert')", db.TS(start))
	exec(`INSERT INTO signal_snapshots(instrument,granularity,time,schema_version,snapshot) VALUES('XAU/USD','H1',?,1,'{"axes":{"trend":{"verdict":"up"}}}')`, db.TS(start))
	decision := func(i int, inst, gran string, strategy int, outcome string) {
		key := fmt.Sprint(i)
		exec(`INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,?,?,'flip','engine',?,'test')`,
			key, inst, gran, fmt.Sprintf(`{"engineStrategy":{"id":%d},"asOf":%q}`, strategy, start.Format(marketdata.EngineTime)))
		exec(`INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?,'decision',?,?)`, db.TS(now),
			fmt.Sprintf(`{"snapshotId":%d,"proposal":{"action":"hold"},"outcome":%q}`, i, outcome), key)
	}
	for i := 1; i <= 50; i++ {
		outcome := "failed"
		if i <= 9 {
			outcome = "successful"
		}
		decision(2*i-1, "XAU/USD", "H1", 7, outcome)
		decision(2*i, "OTHER", "H1", 7, "successful")
	}
	if v, ok := get("")["gateDisagreement"]; !ok || v != nil {
		t.Fatalf("nine comparable: %v, present=%v", v, ok)
	}
	decision(101, "XAU/USD", "H1", 8, "successful")
	decision(102, "XAU/USD", "M5", 7, "successful")
	check(ledger.Seed(ctx, d, 500, now))
	id, err := ledger.Open(ctx, d, "open", ledger.OpenInput{Instrument: "OTHER", Side: "long", Notional: 100, Price: 100, Leverage: 1, Stop: 90}, now)
	check(err)
	check(ledger.Close(ctx, d, "close", id, 105, "test", now.Add(time.Hour)))
	var board, baselines, axes, filteredEntry any
	check(json.Unmarshal([]byte(`{"id":99,"at":"2026-01-01T10:00:00.000000000Z","action":"decision","reason":null,
		"instrument":"XAU/USD","granularity":"H1","event":"flip","decision":{"action":"hold"},
		"executed":null,"error":null,"execSizing":null,"strategyId":7,"strategyName":null,
		"strategyDbVersion":null,"toolTrace":[],"snapshot":null,"news":null}`), &filteredEntry))
	check(json.Unmarshal([]byte(`[{"strategyId":null,"strategyName":null,"strategyDbVersion":null,"strategyVersion":null,
		"trades":1,"wins":1,"losses":0,"winRatePct":100,"avgWin":5,"avgLoss":null,"profitFactor":"inf",
		"totalRealized":5,"maxDrawdownPct":0,"equityCurve":[500,505],"days":1,"meanR":0.5,"meanRInterval":null,"baseline":null,
		"firstTrade":"2026-01-01T10:00:00.000000000Z","lastTrade":"2026-01-01T11:00:00.000000000Z"}]`), &board))
	check(json.Unmarshal([]byte(`{"window":{"candles":20,"from":"2025-12-31T15:00:00.000000000Z","to":"2026-01-01T10:00:00.000000000Z"},
		"flipFollowing":{"trades":0,"totalReturnPct":0,"winRatePct":null},"buyAndHold":{"totalReturnPct":0}}`), &baselines))
	check(json.Unmarshal([]byte(`{"trend":{"up":{"signals":1,"expectancyPct":0}}}`), &axes))
	// Matching journal IDs alternate with OTHER. Only the newest match belongs to strategy 8.
	for query, first := range map[string]int{"": 101, "?strategy=0": 101, "?strategy=-1": 101, "?strategy=1.5": 101,
		"?strategy=bad": 101, "?strategy=9223372036854775808": 101, "?strategy=0_7": 101, "?strategy=0x7p0": 101,
		"?strategy=7": 99, "?strategy=7.0": 99, "?strategy=7e0": 99, "?strategy=%207%20": 99, "?strategy=0x7": 99,
		"?instrument=OTHER": 100, "?granularity=M5": 102} {
		got := get(query)
		audit := got["audit"].([]any)
		count := 50
		if query == "?granularity=M5" {
			count = 1
		}
		if len(audit) != count || !reflect.DeepEqual(got["scoreboard"], board) {
			t.Fatalf("%s: %d entries, board %v", query, len(audit), got["scoreboard"])
		}
		if query == "?strategy=7" && !reflect.DeepEqual(audit[0], filteredEntry) {
			t.Fatalf("filtered decision: %v", audit[0])
		}
		for i, entry := range audit {
			if entry.(map[string]any)["id"] != float64(first-2*i) {
				t.Fatalf("%s entry %d: %v", query, i, entry)
			}
		}
		if query == "" || query == "?strategy=7" {
			gate := map[string]any{"checked": float64(10), "disagreements": float64(10)}
			if !reflect.DeepEqual(got["gateDisagreement"], gate) || !reflect.DeepEqual(got["baselines"], baselines) || !reflect.DeepEqual(got["axisExpectancy"], axes) {
				t.Fatalf("%s: gate %v baselines %v axes %v", query, got["gateDisagreement"], got["baselines"], got["axisExpectancy"])
			}
		}
	}
	exec("DROP TABLE ledger_trades")
	request("GET", "", 500)
	check(ro.Close())
	request("GET", "", 500)
}
