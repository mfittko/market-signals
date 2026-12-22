package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/prediction"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func toolEnv(t *testing.T) (*Engine, *queue.ToolContext, *[]string) {
	t.Helper()
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/portfolio", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"portfolio":{"equity":1000,"cash":900,"halted":false,"unrealized":5,"positions":[{"id":3,"instrument":"WTICO/USD","side":"long","secret":"drop me"}]}}`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path) // any other engine read
		http.NotFound(w, r)
	})
	mux.HandleFunc("/api/signals", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, "signals limit="+r.URL.Query().Get("limit"))
		w.Write([]byte(`{"signals":[{"time":"t1","signal":"buy"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	tc := &queue.ToolContext{}
	tc.Snapshot.Instrument, tc.Snapshot.Granularity = "WTICO/USD", "M5"
	return NewEngine(srv.URL), tc, &seen
}

func TestReadToolsAreScopedToTheSnapshotAndTrimTheirOutput(t *testing.T) {
	eng, tc, seen := toolEnv(t)
	ctx := context.Background()

	out, err := (&Gateway{Engine: eng}).Exec(ctx, 0, 0, tc, "get_portfolio", nil)
	if err != nil || strings.Contains(out, "drop me") || !strings.Contains(out, `"equity":1000`) {
		t.Fatalf("portfolio must keep only the allowed position fields: %v %s", err, out)
	}

	// the model asks for another instrument; the snapshot's scope wins
	st, cs := ownedStore(t, 1, 3)
	out, err = (&Gateway{Engine: eng, Store: st}).Exec(ctx, 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":1,"instrument":"XAU/USD"}`))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Candles []map[string]any `json:"candles"`
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil || len(c.Candles) != 1 || c.Candles[0]["close"] != cs[2].Close || !strings.Contains(out, `"instrument":"WTICO/USD"`) {
		t.Fatalf("only the newest stored WTICO/USD bar: %v %s", err, out)
	}

	if _, err := (&Gateway{Engine: eng}).Exec(ctx, 0, 0, tc, "get_recent_signals", json.RawMessage(`{"limit":500}`)); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0] != "signals limit=20" {
		t.Fatalf("the limit must be clamped to 20, got %v", *seen)
	}
}

func TestUnknownToolAndBadFollowupArgumentsAreErrors(t *testing.T) {
	eng, tc, _ := toolEnv(t)
	if _, err := (&Gateway{Engine: eng}).Exec(context.Background(), 0, 0, tc, "rm_rf", nil); err == nil {
		t.Fatal("an unknown tool must be an error")
	}
	if _, err := (&Gateway{Engine: eng}).Exec(context.Background(), 0, 0, tc, "schedule_followup", json.RawMessage(`{"seconds":"soon"}`)); err == nil {
		t.Fatal("bad arguments must be an error before any store call")
	}
}

func TestEngineFailureIsReturnedNotSwallowed(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) }))
	defer down.Close()
	tc := &queue.ToolContext{}
	if _, err := (&Gateway{Engine: NewEngine(down.URL)}).Exec(context.Background(), 0, 0, tc, "get_portfolio", nil); err == nil {
		t.Fatal("an engine error must reach the model as a tool error")
	}
	if _, err := (&Gateway{Engine: &Engine{}}).Exec(context.Background(), 0, 0, tc, "get_portfolio", nil); err == nil {
		t.Fatal("an unconfigured engine must be an error")
	}
}

func TestClampIntAndDefinitions(t *testing.T) {
	for _, c := range []struct {
		args string
		want int
	}{{`{"n":5}`, 5}, {`{"n":0}`, 1}, {`{"n":999}`, 20}, {`{}`, 10}, {`not json`, 10}} {
		if got := clampInt(json.RawMessage(c.args), "n", 10, 1, 20); got != c.want {
			t.Fatalf("%s: got %d want %d", c.args, got, c.want)
		}
	}
	names := map[string]bool{}
	for _, d := range Definitions() {
		names[d.Name] = true
		if d.Description == "" || d.InputSchema["type"] != "object" {
			t.Fatalf("incomplete definition: %+v", d)
		}
	}
	for _, want := range []string{"get_snapshot", "get_portfolio", "get_recent_candles", "get_recent_signals", "schedule_followup"} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}
}

func TestRecentCandlesStayValidJSONWithTheNewestBarAtTheMaximumCount(t *testing.T) {
	eng, tc, _ := toolEnv(t)
	st, cs := ownedStore(t, 1, 200)
	out, err := (&Gateway{Engine: eng, Store: st}).Exec(context.Background(), 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":120}`))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Candles []map[string]any `json:"candles"`
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil || len(c.Candles) == 0 || len(c.Candles) >= 120 || len(out) > MaxOutputBytes {
		t.Fatalf("output must be valid JSON with fewer than 120 candles within the limit: %v %d %.80s", err, len(c.Candles), out)
	}
	if last := c.Candles[len(c.Candles)-1]["time"]; last != cs[199].Time.Format(marketdata.EngineTime) {
		t.Fatalf("newest candle must be kept, got %v", last)
	}
}

// ownedStore stores n M5 bars of WTICO/USD, the newest opened age bars ago.
func ownedStore(t *testing.T, age, n int) (*queue.Store, []marketdata.Candle) {
	t.Helper()
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	newest := time.Now().UTC().Truncate(time.Minute).Add(-time.Duration(age) * 5 * time.Minute)
	var cs []marketdata.Candle
	for i := n - 1; i >= 0; i-- {
		p := 70.123456 + float64(i)
		cs = append(cs, marketdata.Candle{Time: newest.Add(-time.Duration(i) * 5 * time.Minute), Open: p, High: p + 1, Low: p - 1, Close: p + 0.5, Volume: float64(123456 + i), Complete: true})
	}
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	return st, cs
}

func TestRecentCandlesReadTheStoreWhenItHoldsTheNewestBar(t *testing.T) {
	eng, tc, seen := toolEnv(t)
	st, cs := ownedStore(t, 1, 3)
	out, err := (&Gateway{Engine: eng, Store: st}).Exec(context.Background(), 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":2}`))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Candles []map[string]any `json:"candles"`
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil || len(c.Candles) != 2 || strings.Contains(out, "provisionalDropped") {
		t.Fatalf("the 2 newest store bars: %v %s", err, out)
	}
	for i, b := range cs[1:] {
		want := map[string]any{"time": b.Time.Format("2006-01-02T15:04:05.000000000Z"), "open": b.Open, "high": b.High, "low": b.Low, "close": b.Close, "volume": b.Volume}
		if fmt.Sprint(c.Candles[i]) != fmt.Sprint(want) {
			t.Fatalf("bar %d: %v, want %v", i, c.Candles[i], want)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a fresh store needs no engine read: %v", *seen)
	}
}

func TestRecentCandlesAnswerWhileTheKeeperStoresTheNewestClosedBar(t *testing.T) {
	eng, tc, _ := toolEnv(t)
	// the newest stored bar opened 2 to 3 bars ago: the keeper has not stored the bar that just closed
	st, cs := ownedStore(t, 2, 3)
	out, err := (&Gateway{Engine: eng, Store: st}).Exec(context.Background(), 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":2}`))
	if err != nil || !strings.Contains(out, cs[2].Time.Format(marketdata.EngineTime)) {
		t.Fatalf("a store one bar behind still answers: %v %s", err, out)
	}
}

func TestRecentCandlesAnswerStaleWithoutAFreshStore(t *testing.T) {
	eng, tc, seen := toolEnv(t)
	// the newest stored bar opened 3 bars ago: the store lacks more than the bar that just closed
	st, _ := ownedStore(t, 3, 3)
	for name, s := range map[string]*queue.Store{"lagging store": st, "no store": nil} {
		out, err := (&Gateway{Engine: eng, Store: s}).Exec(context.Background(), 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":2}`))
		if !errors.Is(err, marketdata.ErrStale) || err.Error() != "the candle store is stale for WTICO/USD M5" || out != "" {
			t.Fatalf("%s: %v %q", name, err, out)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a stale store reads no engine chart: %v", *seen)
	}
}

func TestGetPredictionReusesSnapshotPairWithCopilotFields(t *testing.T) {
	data, err := os.ReadFile("../prediction/testdata/tool.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ Tool map[string]any }
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	ctx, d := t.Context(), testutil.DB(t)
	state, _ := json.Marshal(fixture.Tool["inputs"])
	if _, err := d.Exec(`INSERT INTO predictions VALUES(1,9,'WTICO/USD','M5','2026-01-01T16:35:00.000Z',1,109.95,3,
		'2026-01-01T16:37:30.000Z','typesafe-jev',NULL,'long','{"long":0.7,"short":0.1,"no_trade":0.2}',NULL,2.5,0.9,10,?)`, string(state)); err != nil {
		t.Fatal(err)
	}
	tc := &queue.ToolContext{}
	tc.Snapshot.Instrument, tc.Snapshot.Granularity = "WTICO/USD", "M5"
	g := Gateway{Store: queue.NewDB(d)}
	g.Predictions.Now = func() time.Time { return time.Date(2026, 1, 1, 16, 40, 0, 0, time.UTC) }
	if _, err := g.Exec(ctx, 0, 0, tc, "get_prediction", nil); err != prediction.ErrDisabled {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(ctx, d, settings.FromImport, map[string]any{"predictionEnabled": true, "TYPESAFE_API_KEY": "fixture"}, nil); err != nil {
		t.Fatal(err)
	}
	out, err := g.Exec(ctx, 0, 0, tc, "get_prediction", json.RawMessage(`{"instrument":"XAU/USD"}`))
	var got map[string]any
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || !reflect.DeepEqual(got, fixture.Tool) {
		t.Fatal(out, err)
	}
}

// With jobOwner.bot = go get_portfolio answers the Go paper account and makes no engine call, also when the account or
// the flag cannot be read; with the flag unset or node it asks the engine.
func TestPortfolioFollowsTheBotOwner(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{"portfolio":{"equity":7,"cash":7,"halted":false,"unrealized":0,"positions":[]}}`))
	}))
	t.Cleanup(srv.Close)
	ctx := t.Context()
	st, _ := ownedStore(t, 0, 1)
	at := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string) {
		t.Helper()
		_, err := st.DB.Exec(q)
		check(err)
	}
	owner := func(v string) {
		t.Helper()
		_, _, err := settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): v}, nil)
		check(err)
	}
	get := func() (string, error) {
		return (&Gateway{Engine: NewEngine(srv.URL), Store: st}).Exec(ctx, 0, 0, &queue.ToolContext{}, "get_portfolio", nil)
	}
	answers := func(want string) {
		t.Helper()
		out, err := get()
		check(err)
		var got, expected any
		check(json.Unmarshal([]byte(out), &got))
		check(json.Unmarshal([]byte(want), &expected))
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("got %s\nwant %s", out, want)
		}
	}
	fails := func(want string) {
		t.Helper()
		if out, err := get(); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %s and error %v, want %q", out, err, want)
		}
	}
	const engine = `{"equity":7,"cash":7,"halted":false,"unrealized":0,"positions":[]}`

	answers(engine) // unset
	owner("go")
	fails("paper account not seeded")
	check(ledger.Seed(ctx, st.DB, 1000, at))
	answers(`{"equity":1000,"cash":1000,"halted":false,"unrealized":0,"positions":[]}`)
	m5, target := "M5", 40.0
	_, err := ledger.Open(ctx, st.DB, "long", ledger.OpenInput{Instrument: "WTI", Side: "long", Notional: 1000, Price: 100, Leverage: 10, Stop: 95, Granularity: &m5}, at)
	check(err)
	_, err = ledger.Open(ctx, st.DB, "short", ledger.OpenInput{Instrument: "ABC", Side: "short", Notional: 200, Price: 50, Leverage: 4, Stop: 55, Target: &target}, at)
	check(err)
	check(ledger.Mark(ctx, st.DB, "marks", map[string]float64{"WTI": 102, "ABC": 53}, at.Add(time.Minute)))
	exec("UPDATE ledger_account SET halted=1") // ledger.Halt would also close the positions
	const book = `{"equity":1008,"cash":850,"halted":true,"unrealized":8,"positions":[
		{"id":1,"instrument":"WTI","side":"long","notional":1000,"entry_price":100,"stop":95,"target":null,"last_mark":102,"unrealized":20,"granularity":"M5"},
		{"id":2,"instrument":"ABC","side":"short","notional":200,"entry_price":50,"stop":55,"target":40,"last_mark":53,"unrealized":-12,"granularity":null}]}`
	answers(book)
	for _, table := range []string{"ledger_account", "settings"} {
		exec("ALTER TABLE " + table + " RENAME TO away")
		fails(table)
		exec("ALTER TABLE away RENAME TO " + table)
		answers(book)
	}
	if calls != 1 {
		t.Fatalf("the engine got %d requests while Go owns the bot", calls-1)
	}
	owner("node")
	answers(engine)
}

// With jobOwner.alerts = go the tool answers the stored rows with their outcomes and makes no engine call; with
// the flag unset it asks the engine.
func TestRecentSignalsFollowTheAlertsOwner(t *testing.T) {
	eng, tc, seen := toolEnv(t)
	ctx := context.Background()
	st, cs := ownedStore(t, 0, 8)
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, notified) VALUES ('WTICO/USD','M5',$1,'supertrend-flip','buy',$2,1)`,
		db.TS(cs[1].Time), 100); err != nil {
		t.Fatal(err)
	}

	out, err := (&Gateway{Engine: eng, Store: st}).Exec(ctx, 0, 0, tc, "get_recent_signals", nil)
	if err != nil || len(*seen) != 1 || (*seen)[0] != "signals limit=10" || !strings.Contains(out, `"t1"`) {
		t.Fatalf("unset asks the engine: %v %v %s", err, *seen, out)
	}

	if _, _, err := settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): "go"}, nil); err != nil {
		t.Fatal(err)
	}
	out, err = (&Gateway{Engine: eng, Store: st}).Exec(ctx, 0, 0, tc, "get_recent_signals", nil)
	var got struct {
		Signals []map[string]any `json:"signals"`
	}
	if err != nil || len(*seen) != 1 || json.Unmarshal([]byte(out), &got) != nil || len(got.Signals) != 1 {
		t.Fatalf("go reads the store and makes no engine call: %v %v %s", err, *seen, out)
	}
	s := got.Signals[0]
	if s["time"] != cs[1].Time.UTC().Format(marketdata.EngineTime) || s["kind"] != "supertrend-flip" || s["notified"] != 1.0 || s["win_rate"] != nil ||
		s["outcomePct"] != -29.377 || s["adverseOpen"] != true || s["adverseOutcomePct"] != -29.377 || s["instrument"] != "WTICO/USD" {
		t.Fatalf("the stored row with its outcomes: %s", out)
	}
}
