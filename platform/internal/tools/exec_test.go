package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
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

	out, err := Exec(ctx, eng, nil, 0, 0, tc, "get_portfolio", nil)
	if err != nil || strings.Contains(out, "drop me") || !strings.Contains(out, `"equity":1000`) {
		t.Fatalf("portfolio must keep only the allowed position fields: %v %s", err, out)
	}

	// the model asks for another instrument; the snapshot's scope wins
	st, cs := ownedStore(t, 1, 3)
	out, err = Exec(ctx, eng, st, 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":1,"instrument":"XAU/USD"}`))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Candles []map[string]any `json:"candles"`
	}
	if err := json.Unmarshal([]byte(out), &c); err != nil || len(c.Candles) != 1 || c.Candles[0]["close"] != cs[2].Close || !strings.Contains(out, `"instrument":"WTICO/USD"`) {
		t.Fatalf("only the newest stored WTICO/USD bar: %v %s", err, out)
	}

	if _, err := Exec(ctx, eng, nil, 0, 0, tc, "get_recent_signals", json.RawMessage(`{"limit":500}`)); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0] != "signals limit=20" {
		t.Fatalf("the limit must be clamped to 20, got %v", *seen)
	}
}

func TestUnknownToolAndBadFollowupArgumentsAreErrors(t *testing.T) {
	eng, tc, _ := toolEnv(t)
	if _, err := Exec(context.Background(), eng, nil, 0, 0, tc, "rm_rf", nil); err == nil {
		t.Fatal("an unknown tool must be an error")
	}
	if _, err := Exec(context.Background(), eng, nil, 0, 0, tc, "schedule_followup", json.RawMessage(`{"seconds":"soon"}`)); err == nil {
		t.Fatal("bad arguments must be an error before any store call")
	}
}

func TestEngineFailureIsReturnedNotSwallowed(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) }))
	defer down.Close()
	tc := &queue.ToolContext{}
	if _, err := Exec(context.Background(), NewEngine(down.URL), nil, 0, 0, tc, "get_portfolio", nil); err == nil {
		t.Fatal("an engine error must reach the model as a tool error")
	}
	if _, err := Exec(context.Background(), &Engine{}, nil, 0, 0, tc, "get_portfolio", nil); err == nil {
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
	out, err := Exec(context.Background(), eng, st, 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":120}`))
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
	out, err := Exec(context.Background(), eng, st, 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":2}`))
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
	out, err := Exec(context.Background(), eng, st, 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":2}`))
	if err != nil || !strings.Contains(out, cs[2].Time.Format(marketdata.EngineTime)) {
		t.Fatalf("a store one bar behind still answers: %v %s", err, out)
	}
}

func TestRecentCandlesAnswerStaleWithoutAFreshStore(t *testing.T) {
	eng, tc, seen := toolEnv(t)
	// the newest stored bar opened 3 bars ago: the store lacks more than the bar that just closed
	st, _ := ownedStore(t, 3, 3)
	for name, s := range map[string]*queue.Store{"lagging store": st, "no store": nil} {
		out, err := Exec(context.Background(), eng, s, 0, 0, tc, "get_recent_candles", json.RawMessage(`{"count":2}`))
		if !errors.Is(err, marketdata.ErrStale) || err.Error() != "the candle store is stale for WTICO/USD M5" || out != "" {
			t.Fatalf("%s: %v %q", name, err, out)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("a stale store reads no engine chart: %v", *seen)
	}
}

func TestGetPredictionPostsTheSnapshotPairWithReuseAndPassesEngineErrors(t *testing.T) {
	var got map[string]any
	off := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/predict" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		if off {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"ok":false,"error":"Predictions are off"}`))
			return
		}
		w.Write([]byte(`{"ok":true,"prediction":{"action":"short","probabilities":{"long":0.1,"short":0.8,"no_trade":0.1},"valid":true}}`))
	}))
	t.Cleanup(srv.Close)
	tc := &queue.ToolContext{}
	tc.Snapshot.Instrument, tc.Snapshot.Granularity = "WTICO/USD", "M5"

	// the model asks for another pair; the snapshot's scope wins
	out, err := Exec(context.Background(), NewEngine(srv.URL), nil, 0, 0, tc, "get_prediction", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(out, `"action":"short"`) || !strings.Contains(out, "Advisory prediction only") {
		t.Fatalf("prediction output: %v %s", err, out)
	}
	if got["instrument"] != "WTICO/USD" || got["granularity"] != "M5" || got["reuse"] != true {
		t.Fatalf("request body: %v", got)
	}
	off = true
	if _, err := Exec(context.Background(), NewEngine(srv.URL), nil, 0, 0, tc, "get_prediction", nil); err == nil || err.Error() != "Predictions are off" {
		t.Fatalf("engine refusal must pass through: %v", err)
	}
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

	out, err := Exec(ctx, eng, st, 0, 0, tc, "get_recent_signals", nil)
	if err != nil || len(*seen) != 1 || (*seen)[0] != "signals limit=10" || !strings.Contains(out, `"t1"`) {
		t.Fatalf("unset asks the engine: %v %v %s", err, *seen, out)
	}

	if _, _, err := settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): "go"}, nil); err != nil {
		t.Fatal(err)
	}
	out, err = Exec(ctx, eng, st, 0, 0, tc, "get_recent_signals", nil)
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
