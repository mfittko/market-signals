package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mfittko/market-signals/platform/internal/tools"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/monitor"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// enginePriceCalls counts the requests any fake engine gets on /api/price.
var enginePriceCalls atomic.Int32

// engineNewsCalls counts the requests any fake engine gets on /api/news.
var engineNewsCalls atomic.Int32

func fakeEngine(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/portfolio", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"portfolio": map[string]any{"equity": 1000, "cash": 900, "halted": false, "positions": []any{}}})
	})
	mux.HandleFunc("/api/news", func(w http.ResponseWriter, r *http.Request) {
		engineNewsCalls.Add(1) // news reads the store, so nothing may reach this
		http.Error(w, "news is read from the store", http.StatusGone)
	})
	mux.HandleFunc("/api/price", func(w http.ResponseWriter, r *http.Request) {
		enginePriceCalls.Add(1) // the price route reads the provider, so nothing may reach this
		io.WriteString(w, `{"ok":true,"instrument":"WTICO/USD","time":"2026-01-01T10:05:01Z","bid":93.1,"ask":93.13,"mid":93.115,"spread":0.03}`)
	})
	mux.HandleFunc("/api/indicators", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"ok":true,"indicators":{"atr14":0.42,"extremes":{"high":99}}}`)
	})
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"method":"`+r.Method+`","origin":"`+r.Header.Get("Origin")+`"}`)
	})
	mux.HandleFunc("/api/portfolio-secret", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `leak`) })
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"ok":true,"feed":[{"instrument":"WTICO/USD","granularity":"M5","lastCandleTime":"2026-01-01T10:05:00.000000000Z"}]}`)
	})
	mux.HandleFunc("/api/signals", func(w http.ResponseWriter, r *http.Request) {
		// deliberately unordered: the Desk must pick the newest by time
		io.WriteString(w, `{"ok":true,"signals":[{"time":"2026-01-01T09:00:00Z","signal":"buy"},{"time":"2026-01-01T09:55:00Z","signal":"sell"}]}`)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

type setupFunc func(*testing.T) (*httptest.Server, *queue.Store)

// setup serves the api on a fresh SQLite store.
func setup(t *testing.T) (*httptest.Server, *queue.Store) {
	t.Helper()
	return serve(t, queue.NewDB(testutil.DB(t)))
}

func serve(t *testing.T, st *queue.Store) (*httptest.Server, *queue.Store) {
	t.Helper()
	eng := fakeEngine(t)
	// the providers point at the fake engine, which has no provider routes, so no test reads the network
	srv := New(Config{WorkerToken: "w", IngestToken: "i", EngineURL: eng.URL, PricingURL: eng.URL + "/no-pricing", CandlesURL: eng.URL + "/no-candles"},
		st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	ctx := context.Background()
	if err := st.UpsertAgent(ctx, queue.Agent{ID: "a1", Name: "a1", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock",
		AllowedTools: []string{"get_snapshot", "get_recent_candles", "get_portfolio"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return hs, st
}

func call(t *testing.T, method, url, token, body string, hdr map[string]string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestWorkerAndIngestEndpointsRequireTheirTokens(t *testing.T) {
	hs, _ := setup(t)
	for _, c := range []struct{ path, token string }{
		{"/api/v1/runtime/claim", ""}, {"/api/v1/runtime/claim", "i"}, {"/api/v1/runtime/claim", "wrong"},
		{"/api/v1/events", ""}, {"/api/v1/events", "w"},
	} {
		if code, _ := call(t, "POST", hs.URL+c.path, c.token, `{}`, nil); code != 401 {
			t.Errorf("%s with token %q: got %d, want 401", c.path, c.token, code)
		}
	}
}

func TestBrowserWritesFromForeignOriginsAreRefused(t *testing.T) {
	hs, _ := setup(t)
	code, _ := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, map[string]string{"Origin": "https://evil.example"})
	if code != 403 {
		t.Fatalf("got %d", code)
	}
	code, _ = call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
	if code != 202 {
		t.Fatalf("a request without an Origin header (curl, engine) must pass, got %d", code)
	}
}

func TestEngineIngestAndLegacyRoundTrip(t *testing.T) {
	hs, _ := setup(t)
	body := `{"idempotencyKey":"k1","instrument":"WTICO/USD","granularity":"M5","event":"flip","payload":{"close":1,"portfolio":{"halted":false,"positions":[]}}}`
	code, out := call(t, "POST", hs.URL+"/api/v1/events", "i", body, nil)
	if code != 202 || len(out["runs"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	code, out = call(t, "POST", hs.URL+"/api/v1/events/k1/legacy", "i", `{"decision":{"action":"hold"}}`, nil)
	if code != 200 || out["updated"].(float64) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ = call(t, "POST", hs.URL+"/api/v1/events/nope/legacy", "i", `{}`, nil); code != 404 {
		t.Fatalf("unknown key: %d", code)
	}
}

func claimViaAPI(t *testing.T, hs *httptest.Server) (attemptID, fence float64) {
	t.Helper()
	code, out := call(t, "POST", hs.URL+"/api/v1/runtime/claim", "w", `{"workerId":"w1","runtimes":["mock"]}`, nil)
	if code != 200 {
		t.Fatalf("claim: %d %v", code, out)
	}
	a := out["attempt"].(map[string]any)
	return a["id"].(float64), a["fence"].(float64)
}

func TestToolGatewayEnforcesScopeAndAllowlist(t *testing.T) {
	hs, st := setup(t)
	cs := storeBars(t, st, 3, time.Now().UTC().Truncate(5*time.Minute))
	call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
	id, fence := claimViaAPI(t, hs)
	tool := func(name, args string) (int, map[string]any) {
		return call(t, "POST", hs.URL+"/api/v1/runtime/tools/call", "w",
			`{"attemptId":`+jn(id)+`,"fence":`+jn(fence)+`,"name":"`+name+`","args":`+args+`}`, nil)
	}
	// a model asking for another instrument still reads its own scope, the only stored pair
	code, out := tool("get_recent_candles", `{"count":5,"instrument":"XAU/USD"}`)
	if code != 200 || out["isError"] == true {
		t.Fatalf("%d %v", code, out)
	}
	var res struct {
		Instrument string           `json:"instrument"`
		Candles    []map[string]any `json:"candles"`
	}
	if err := json.Unmarshal([]byte(out["output"].(string)), &res); err != nil {
		t.Fatal(err)
	}
	if res.Instrument != "WTICO/USD" || len(res.Candles) != len(cs) {
		t.Fatalf("the stored WTICO/USD bars: %+v", res)
	}
	// allowlist: get_recent_signals and a shell tool are not declared for this agent
	for _, n := range []string{"get_recent_signals", "bash", "run_sql"} {
		if code, _ := tool(n, `{}`); code != 403 {
			t.Errorf("%s must be forbidden, got %d", n, code)
		}
	}
	// wrong fence: a claim takes one more than the highest fence over all attempts, so derive a value that cannot match
	code, _ = call(t, "POST", hs.URL+"/api/v1/runtime/tools/call", "w", `{"attemptId":`+jn(id)+`,"fence":`+jn(fence+1)+`,"name":"get_snapshot","args":{}}`, nil)
	if code != 409 {
		t.Fatalf("wrong fence: %d", code)
	}
}

func jn(f float64) string { b, _ := json.Marshal(f); return string(b) }

// storeBars stores n fresh M5 bars of WTICO/USD, the newest opened at newest, and returns them.
func storeBars(t *testing.T, st *queue.Store, n int, newest time.Time) []marketdata.Candle {
	t.Helper()
	cs := make([]marketdata.Candle, n)
	for i := range cs {
		p := 70 + 2*math.Sin(float64(i)/7)
		cs[i] = marketdata.Candle{Time: newest.Add(-time.Duration(n-1-i) * 5 * time.Minute), Open: p, High: p + 0.3, Low: p - 0.3, Close: p + 0.1, Volume: 10, Complete: true}
	}
	if _, err := marketdata.Upsert(context.Background(), st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	return cs
}

// sameValue reports whether got and want encode to the same JSON value.
func sameValue(got, want any) bool {
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	return sameJSON(string(g), string(w))
}

func TestOperatorSnapshotReadsTheStore(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	// the newest bar opens in the current slot, so it stays under the 2-bar freshness limit for the whole test
	newest := time.Now().UTC().Truncate(5 * time.Minute)
	cs := storeBars(t, st, 300, newest)
	if _, _, err := settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5",
		"bot": map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "trend-rider"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES ('trend-rider',2,'p','test','2026-01-01T00:00:00.000000Z',true,false,false)`); err != nil {
		t.Fatal(err)
	}
	// an older stored flip; the engine's newer row wins
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO signals (instrument,granularity,time,kind,signal) VALUES ('WTICO/USD','M5',$1,'supertrend-flip','sell')`, cs[250].Time.Format("2006-01-02T15:04:05.000000Z")); err != nil {
		t.Fatal(err)
	}
	newsAt := time.Now()
	seedNews(t, st.DB, newsAt, []storedRow{{"WTICO/USD", "gdelt", "gdelt", "Tanker seized", time.Hour, "https://n.example/a", nil, 1}})
	var mu sync.Mutex
	var paths []string
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/portfolio":
			io.WriteString(w, `{"portfolio":{"equity":1000,"cash":900,"halted":false,"positions":[]}}`)
		case "/api/signals":
			fmt.Fprintf(w, `{"signals":[{"time":%q,"granularity":"M5","kind":"supertrend-flip","signal":"buy","price":70.5,"verdict":"allow","reason":"aligned"}]}`, cs[297].Time.Format(time.RFC3339))
		case "/api/decision-context":
			io.WriteString(w, `{"ok":true,"traderMemories":"keep stops wide","sentinel":{"escalation":false,"headlines":[],"asOf":"from the engine"}}`)
		default:
			io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(eng.Close)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"prices":[{"bids":[{"price":"71.10"}],"asks":[{"price":"71.14"}]}]}`)
	}))
	t.Cleanup(up.Close)
	s := New(Config{EngineURL: eng.URL, PricingURL: up.URL}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))

	started := time.Now().UTC().Truncate(time.Second)
	out, err := s.operatorSnapshot(ctx, queue.Agent{ID: "a1", Instrument: "WTICO/USD", Granularity: "M5"})
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	bars := indicatorBars(cs)
	last := bars[299]
	capture, _ := p["capturedAt"].(string)
	captured, err := time.Parse(time.RFC3339, capture)
	if err != nil || captured.Location() != time.UTC || captured.Before(started) || captured.After(time.Now()) ||
		p["event"] != "operator" || p["instrument"] != "WTICO/USD" || p["granularity"] != "M5" ||
		p["feed"] != nil || p["availableAt"] != nil || p["indicatorsObservedAt"] != nil {
		t.Errorf("unexpected operator identity or timing: %v", p)
	}
	if !sameValue(p["candles"], bars[270:]) || p["asOf"] != last.Time || p["close"] != last.Close {
		t.Errorf("candles, asOf and close must be the newest 30 store bars: asOf %v close %v", p["asOf"], p["close"])
	}
	fl, _ := p["flip"].(map[string]any)
	if fl["signal"] != "buy" || fl["verdict"] != "allow" || fl["reason"] != "aligned" || fl["price"] != 70.5 || fl["barsAgo"] != float64(2) || fl["fresh"] != true {
		t.Errorf("flip must be the engine row with its age in store bars: %v", fl)
	}
	stp := indicator.SupertrendSeries(bars[180:])
	if p["supertrend"] != stp[len(stp)-1].Value || p["trend"] != stp[len(stp)-1].Trend {
		t.Errorf("supertrend %v %v, want %v", p["supertrend"], p["trend"], stp[len(stp)-1])
	}
	if !sameValue(p["axisGate"], indicator.AxisSnapshot(bars[180:], "WTICO/USD", "M5", "")) {
		t.Errorf("axisGate must be the 120-bar AxisSnapshot with no flip: %v", p["axisGate"])
	}
	if q, _ := p["quote"].(map[string]any); q["last"] != 71.12 || q["provisional"] != true {
		t.Errorf("quote must be the live mid, provisional: %v", q)
	}
	if !sameValue(p["indicators"], indicator.Summary(bars)) || p["indicatorsSource"] != "store" || p["indicatorsAsOf"] != last.Time {
		t.Errorf("indicators must be the labelled store summary: %v %v", p["indicatorsSource"], p["indicatorsAsOf"])
	}
	es, _ := p["engineStrategy"].(map[string]any)
	resolvedAt, _ := es["resolvedAt"].(string)
	resolved, err := time.Parse(time.RFC3339, resolvedAt)
	if err != nil || resolved.Location() != time.UTC || resolved.Before(started) || resolved.After(time.Now()) {
		t.Errorf("strategy resolution time: %q", resolvedAt)
	}
	if !sameValue(es, map[string]any{"name": "trend-rider", "dbVersion": 2, "version": "148de9c5", "resolvedAt": resolvedAt}) {
		t.Errorf("engineStrategy: %v", es)
	}
	if pf, _ := p["portfolio"].(map[string]any); pf["equity"] != float64(1000) {
		t.Errorf("portfolio stays on the engine: %v", p["portfolio"])
	}
	if p["traderMemories"] != "keep stops wide" {
		t.Errorf("traderMemories stay on the engine: %v", p["traderMemories"])
	}
	at := newsAt.Add(-time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	if sn, _ := p["sentinel"].(map[string]any); sn["asOf"] != at || sn["escalation"] != true || len(sn["headlines"].([]any)) != 1 {
		t.Errorf("the sentinel must come from the store: %v", p["sentinel"])
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(paths, "/api/chart") || slices.Contains(paths, "/api/indicators") {
		t.Errorf("the store path reads no engine chart or indicators: %v", paths)
	}
}

// storeSnapshot stores 300 fresh M5 bars, runs the operator snapshot against engine and the pricing fake up, and
// returns the decoded snapshot and the stored bars.
func storeSnapshot(t *testing.T, engine, up http.Handler, seed func(st *queue.Store, cs []marketdata.Candle)) (map[string]any, []marketdata.Candle) {
	t.Helper()
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	cs := storeBars(t, st, 300, time.Now().UTC().Truncate(5*time.Minute))
	if seed != nil {
		seed(st, cs)
	}
	eng, pr := httptest.NewServer(engine), httptest.NewServer(up)
	t.Cleanup(eng.Close)
	t.Cleanup(pr.Close)
	s := New(Config{EngineURL: eng.URL, PricingURL: pr.URL}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	out, err := s.operatorSnapshot(ctx, queue.Agent{ID: "a1", Instrument: "WTICO/USD", Granularity: "M5"})
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p, cs
}

// A failed decision-context call omits only traderMemories; the sentinel still comes from the store.
func TestOperatorSnapshotKeepsTheStoreSentinelWhenTheEngineContextFails(t *testing.T) {
	inner := fakeEngine(t).Config.Handler
	eng := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/decision-context" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		inner.ServeHTTP(w, r)
	})
	down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	p, _ := storeSnapshot(t, eng, down, func(st *queue.Store, _ []marketdata.Candle) {
		seedNews(t, st.DB, time.Now(), []storedRow{{"WTICO/USD", "gdelt", "gdelt", "Tanker seized", time.Hour, "https://n.example/a", nil, 0}})
	})
	if _, ok := p["traderMemories"]; ok {
		t.Errorf("a failed engine call must omit traderMemories: %v", p["traderMemories"])
	}
	sn, _ := p["sentinel"].(map[string]any)
	if hs, _ := sn["headlines"].([]any); len(hs) != 1 || hs[0].(map[string]any)["title"] != "Tanker seized" {
		t.Errorf("the store sentinel must stay: %v", p["sentinel"])
	}
}

func TestOperatorSnapshotStorePathWithoutALivePrice(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	inner := fakeEngine(t).Config.Handler
	eng := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		inner.ServeHTTP(w, r)
	})
	down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	p, cs := storeSnapshot(t, eng, down, nil)
	if q, _ := p["quote"].(map[string]any); q["last"] != cs[299].Close || q["provisional"] != false {
		t.Errorf("without a live price the quote is the newest close, not provisional: %v", q)
	}
	if _, has := p["engineStrategy"]; has {
		t.Errorf("no bot gives no engineStrategy: %v", p["engineStrategy"])
	}
	// the fake engine's signal rows carry no kind, so none is a flip
	if _, has := p["flip"]; has {
		t.Errorf("no flip row gives no flip: %v", p["flip"])
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(paths, "/api/chart") {
		t.Errorf("the store path reads no engine chart: %v", paths)
	}
}

func TestOperatorSnapshotStoreFlip(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stored  int    // bar index of the stored flip row; 299 is the newest stored bar, 300 the bar after it
		verdict any    // the stored verdict; nil stores NULL
		engine  string // the engine's signal rows; %[1]s..%[4]s are the times of bars 297, 290, 299 and 300, RFC3339
		want    map[string]any
	}{
		{"stored row is the newest", 297, nil, `[{"time":%[2]q,"granularity":"M5","kind":"supertrend-flip","signal":"buy"}]`,
			map[string]any{"signal": "sell", "verdict": nil, "reason": nil, "barsAgo": float64(2), "fresh": true}},
		{"engine row wins on the same bar", 297, "block", `[{"time":%[1]q,"granularity":"M5","kind":"supertrend-flip","signal":"buy","verdict":"allow","reason":"aligned"}]`,
			map[string]any{"signal": "buy", "verdict": "allow", "reason": "aligned", "barsAgo": float64(2), "fresh": true}},
		{"age counts the engine chart window", 100, nil, `[]`,
			map[string]any{"signal": "sell", "verdict": nil, "barsAgo": float64(120), "fresh": false}},
		{"engine row on the newest bar counts", 297, nil, `[{"time":%[3]q,"granularity":"M5","kind":"supertrend-flip","signal":"buy"}]`,
			map[string]any{"signal": "buy", "barsAgo": float64(0), "fresh": true}},
		{"engine row after the newest bar is skipped", 297, nil, `[{"time":%[4]q,"granularity":"M5","kind":"supertrend-flip","signal":"buy"}]`,
			map[string]any{"signal": "sell", "barsAgo": float64(2), "fresh": true}},
		{"stored row on the newest bar counts", 299, nil, `[]`,
			map[string]any{"signal": "sell", "barsAgo": float64(0), "fresh": true}},
		{"stored row after the newest bar is skipped", 300, nil, `[{"time":%[2]q,"granularity":"M5","kind":"supertrend-flip","signal":"buy"}]`,
			map[string]any{"signal": "buy", "barsAgo": float64(9), "fresh": false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var times [4]string
			eng := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/portfolio":
					io.WriteString(w, `{"portfolio":{"equity":1000,"cash":900,"halted":false,"positions":[]}}`)
				case "/api/signals":
					rows := tc.engine
					if rows != "[]" {
						rows = fmt.Sprintf(rows, times[0], times[1], times[2], times[3])
					}
					fmt.Fprintf(w, `{"signals":%s}`, rows)
				default:
					io.WriteString(w, `{}`)
				}
			})
			down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
			p, _ := storeSnapshot(t, eng, down, func(st *queue.Store, cs []marketdata.Candle) {
				bar := func(i int) time.Time { return cs[0].Time.Add(time.Duration(i) * 5 * time.Minute) }
				times = [4]string{bar(297).Format(time.RFC3339), bar(290).Format(time.RFC3339), bar(299).Format(time.RFC3339), bar(300).Format(time.RFC3339)}
				if _, err := st.DB.ExecContext(context.Background(), `INSERT INTO signals (instrument,granularity,time,kind,signal,verdict) VALUES ('WTICO/USD','M5',$1,'supertrend-flip','sell',$2)`, db.TS(bar(tc.stored)), tc.verdict); err != nil {
					t.Fatal(err)
				}
			})
			fl, _ := p["flip"].(map[string]any)
			for k, v := range tc.want {
				if fl[k] != v {
					t.Errorf("flip %s = %v, want %v: %v", k, fl[k], v, fl)
				}
			}
		})
	}
}

func TestStreamResumesFromLastEventID(t *testing.T) {
	hs, st := setup(t)
	call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
	call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/stream", nil)
	req.Header.Set("Last-Event-ID", "1") // the client saw event 1 before it dropped
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	var ids []string
	for sc.Scan() && len(ids) < 1 {
		if l := sc.Text(); strings.HasPrefix(l, "id: ") {
			ids = append(ids, strings.TrimPrefix(l, "id: "))
		}
	}
	if len(ids) != 1 || ids[0] != "2" {
		t.Fatalf("expected catch-up to start at event 2, got %v", ids)
	}
	_ = st
}

// Shutdown calls StopStreams; an open stream then ends while the client still holds it.
func TestStopStreamsEndsAnOpenStream(t *testing.T) {
	srv := New(Config{WorkerToken: "w", IngestToken: "i"}, queue.NewDB(testutil.DB(t)), slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	srv.StopStreams()
	srv.StopStreams() // a second call is harmless
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("the stream must end cleanly after StopStreams: %v", err)
	}
}

// insertEvent stores a run_events row with an explicit id. SQLite accepts an unused lower id after a higher one,
// which is how an event that commits late arrives below the stream cursor.
func insertEvent(t *testing.T, st *queue.Store, id, runID int64) {
	t.Helper()
	if _, err := st.DB.Exec(`INSERT INTO run_events (id, run_id, kind, payload) VALUES ($1, $2, 'test', '{}')`, id, runID); err != nil {
		t.Fatal(err)
	}
}

// A lower id stored after the stream sent a higher one must still be sent.
func TestStreamDeliversAnEventThatCommitsAfterAHigherID(t *testing.T) {
	hs, st := setup(t)
	_, out := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
	runID := int64(out["runs"].([]any)[0].(map[string]any)["runId"].(float64))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ids := make(chan int64, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if l := sc.Text(); strings.HasPrefix(l, "id: ") {
				n, _ := strconv.ParseInt(strings.TrimPrefix(l, "id: "), 10, 64)
				ids <- n
			}
		}
		close(ids)
	}()
	next := func() int64 {
		select {
		case n, ok := <-ids:
			if !ok {
				t.Fatal("stream closed")
			}
			return n
		case <-ctx.Done():
			t.Fatal("no event within the timeout")
		}
		return 0
	}
	// the run wrote a few events, so 999 and 1000 are unused and inside one lookback window
	low, high := int64(999), int64(1000)
	insertEvent(t, st, high, runID)
	if got := next(); got != high {
		t.Fatalf("first frame: want %d, got %d", high, got)
	}
	insertEvent(t, st, low, runID)
	if got := next(); got != low {
		t.Fatalf("the late commit must still stream: want %d, got %d", low, got)
	}
}

func TestOperatorRunKeepsALongStrategyPromptUnescapedAndRefusesAnOversizedOne(t *testing.T) {
	hs, st := setup(t)
	ctx := context.Background()
	storeBars(t, st, 300, time.Now().UTC().Truncate(5*time.Minute))
	put := func(name, prompt string) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES ($1,1,$2,'test','2026-01-01T00:00:00.000000Z',true,false,false)`, name, prompt); err != nil {
			t.Fatal(err)
		}
		if c, out := call(t, "PATCH", hs.URL+"/api/v1/agents/a1", "", `{"strategy":"`+name+`"}`, nil); c != 200 {
			t.Fatalf("assign: %d %v", c, out)
		}
	}
	// a full-size prompt full of <, > and & fits once the encoder leaves them alone
	rule := "close > EMA & ADX < 25. "
	put("Symbols", strings.Repeat(rule, maxPrompt/len(rule)))
	code, out := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"engine"}`, nil)
	if code != 202 {
		t.Fatalf("a full-size strategy prompt must fit the snapshot: %d %v", code, out)
	}
	c, err := st.Claim(ctx, "w", []string{"mock"})
	if err != nil || c == nil {
		t.Fatal("claim", err)
	}
	if !strings.Contains(string(c.Snapshot.Payload), rule) {
		t.Fatal("the claimed prompt must keep <, > and & as written")
	}
	// a prompt that escapes past the cap gets a clear 413
	put("Control", strings.Repeat("\x01", maxPrompt))
	code, out = call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"engine"}`, nil)
	if code != 413 || !strings.Contains(out["error"].(string), "size limit") {
		t.Fatalf("an oversized snapshot must be a 413 with a reason: %d %v", code, out)
	}
}

func TestWithIndicatorsKeepsSymbolsUnescaped(t *testing.T) {
	s := &Server{eng: tools.NewEngine(fakeEngine(t).URL)}
	out := s.withIndicators(context.Background(), "WTICO/USD", "M5", json.RawMessage(`{"strategy":{"prompt":"close > EMA & ADX < 25"}}`), false)
	if !strings.Contains(string(out), "close > EMA & ADX < 25") || !strings.Contains(string(out), `"atr14"`) {
		t.Fatalf("the indicator pass must add indicators and keep <, > and & as written: %s", out)
	}
}

func TestWithIndicatorsReadsTheStoreWhenItHoldsTheNewestBar(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	var calls atomic.Int32
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/indicators" {
			calls.Add(1)
		}
		w.Write([]byte(`{"indicators":{"atr14":9}}`))
	}))
	t.Cleanup(eng.Close)
	// 20 stored M5 bars, the newest opened 1 bar ago
	newest := time.Now().UTC().Truncate(time.Minute).Add(-5 * time.Minute)
	var cs []marketdata.Candle
	var bars []indicator.Candle
	for i := 19; i >= 0; i-- {
		at, p := newest.Add(-time.Duration(i)*5*time.Minute), 70+float64(i%7)/10
		cs = append(cs, marketdata.Candle{Time: at, Open: p, High: p + 0.3, Low: p - 0.2, Close: p + 0.1, Volume: float64(10 + i), Complete: true})
		bars = append(bars, indicator.Candle{Time: at.Format(marketdata.EngineTime), Open: p, High: p + 0.3, Low: p - 0.2, Close: p + 0.1, Volume: float64(10 + i)})
	}
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	s := &Server{st: st, eng: tools.NewEngine(eng.URL)}

	out := s.withIndicators(ctx, "WTICO/USD", "M5", json.RawMessage(`{"close":1}`), false)
	sum := indicator.Summary(bars)
	want, err := json.Marshal(sum)
	if sum == nil || err != nil {
		t.Fatal("the summary of 20 bars:", err)
	}
	var got struct {
		Indicators json.RawMessage `json:"indicators"`
	}
	if err := json.Unmarshal(out, &got); err != nil || string(got.Indicators) != string(want) {
		t.Fatalf("indicators must be the store summary:\n got %s\nwant %s", got.Indicators, want)
	}
	if calls.Load() != 0 {
		t.Fatalf("a fresh store needs no engine call: %d calls", calls.Load())
	}

	// fresh but below the summary's 15 completed bars: the engine answers
	if _, err := marketdata.Upsert(ctx, st.DB, "BCO/USD", "M5", cs[10:]); err != nil {
		t.Fatal(err)
	}
	out = s.withIndicators(ctx, "BCO/USD", "M5", json.RawMessage(`{"close":1}`), false)
	if calls.Load() != 1 || !strings.Contains(string(out), `"atr14":9`) {
		t.Fatalf("a short store falls back to the engine: %d calls, %s", calls.Load(), out)
	}
}

func TestRunChartPrefersFrozenCandlesThenTheStore(t *testing.T) {
	hs, st := setup(t)
	ctx := context.Background()
	storeBars(t, st, 70, time.Now().UTC().Truncate(5*time.Minute))
	frozen := `{"close":1,"candles":[` + strings.Repeat(`{"time":"t","open":1,"high":2,"low":1,"close":1.5,"volume":1},`, 5) + `{"time":"t","open":1,"high":2,"low":1,"close":1.5,"volume":1}]}`
	a, err := st.Ingest(ctx, queue.IngestInput{IdemKey: "c1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: json.RawMessage(frozen)})
	if err != nil {
		t.Fatal(err)
	}
	code, out := call(t, "GET", hs.URL+"/api/v1/runs/"+jn(float64(a.Runs[0].RunID))+"/chart", "", "", nil)
	if code != 200 || out["source"] != "snapshot" || len(out["candles"].([]any)) != 6 {
		t.Fatalf("%d %v", code, out)
	}
	b, err := st.Ingest(ctx, queue.IngestInput{IdemKey: "c2", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: json.RawMessage(`{"close":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	code, out = call(t, "GET", hs.URL+"/api/v1/runs/"+jn(float64(b.Runs[0].RunID))+"/chart", "", "", nil)
	if code != 200 || out["source"] != "store" || len(out["candles"].([]any)) != 60 {
		t.Fatalf("without frozen candles the newest 60 stored bars answer: %d %v", code, out)
	}
	// outside the stored window the chart is empty with a reason, and the request still succeeds
	c, err := st.Ingest(ctx, queue.IngestInput{IdemKey: "c3", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: json.RawMessage(`{"close":1,"asOf":"2020-01-01T00:00:00Z"}`)})
	if err != nil {
		t.Fatal(err)
	}
	code, out = call(t, "GET", hs.URL+"/api/v1/runs/"+jn(float64(c.Runs[0].RunID))+"/chart", "", "", nil)
	if code != 200 || len(out["candles"].([]any)) != 0 || out["reason"] == nil {
		t.Fatalf("an out-of-window snapshot must return 200 with no candles and a reason: %d %v", code, out)
	}
}

func TestChartCandlesPrefersSnapshotOverTheStore(t *testing.T) {
	ctx := context.Background()
	frozen := `{"asOf":"2020-01-01T00:00:00Z","candles":[` + strings.Repeat(`{"time":"2020-01-01T00:00:00Z","open":1,"high":2,"low":1,"close":1,"volume":1},`, 4) + `{"time":"2020-01-01T00:05:00Z","open":1,"high":2,"low":1,"close":1,"volume":1}]}`
	if c, src, _, err := chartCandles(ctx, nil, "WTICO/USD", "M5", json.RawMessage(frozen)); err != nil || src != "snapshot" || len(c) != 5 {
		t.Fatalf("frozen candles must win: %v %s %d", err, src, len(c))
	}
	// no frozen candles and no store: the stale-store error
	if _, _, _, err := chartCandles(ctx, nil, "WTICO/USD", "M5", json.RawMessage(`{"asOf":"2026-01-01T10:00:00Z"}`)); !errors.Is(err, marketdata.ErrStale) {
		t.Fatalf("no store answers stale: %v", err)
	}
}

// sameTime reports whether v is an RFC 3339 time equal to want, in any zone offset.
func sameTime(v any, want string) bool {
	s, _ := v.(string)
	got, err1 := time.Parse(time.RFC3339, s)
	w, err2 := time.Parse(time.RFC3339, want)
	return err1 == nil && err2 == nil && got.Equal(w)
}

func TestDeskSummarisesInstrumentsAndServesDetailBySlug(t *testing.T) {
	deskSummarisesInstrumentsAndServesDetailBySlug(t, setup)
}

func deskSummarisesInstrumentsAndServesDetailBySlug(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities'), ('XAU/USD','Gold','commodities'), ('XAG/USD','Silver','commodities')`,
		`INSERT INTO candles VALUES ('WTICO/USD','M5','2026-01-01T10:00:00.000000Z',1,2,1,1.5,10), ('WTICO/USD','M5','2026-01-01T10:05:00.000000Z',1.5,2,1,1.6,NULL),
		 ('XAU/USD','H1','2026-01-01T11:00:00.000000Z',1,2,1,1.5,10), ('XAU/USD','M5','2026-01-01T10:10:00.000000Z',1,2,1,1.5,10), ('XAU/USD','M5','2026-01-01T10:15:00.000000Z',1,2,1,1.5,10)`,
		`INSERT INTO signals (instrument,granularity,time,kind,signal) VALUES ('WTICO/USD','M5','2026-01-01T10:00:00.000000Z','supertrend-flip','sell'),
		 ('XAU/USD','M5','2026-01-01T09:00:00.000000Z','supertrend-flip','sell'), ('XAU/USD','M5','2026-01-01T10:15:00.000000Z','supertrend-flip','sell'),
		 ('XAU/USD','H1','2026-01-01T10:15:00.000000Z','supertrend-flip','sell'), ('XAU/USD','H1','2026-01-01T10:15:00.000000Z','a-flip','buy')`,
		`INSERT INTO trades (source_key,position_id,instrument,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason)
		 VALUES ('t1',1,'WTICO/USD','long',100,1,1,'2026-01-01T00:00:00.000000Z',2,'2026-01-01T01:00:00.000000Z',20,5,'target'),
		 ('t2',2,'WTICO/USD','long',100,1,1,'2026-01-01T00:00:00.000000Z',1,'2026-01-01T02:00:00.000000Z',20,-2,'stop')`,
	} {
		if _, err := st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	// The mock fixture agent "a1" is hidden from the desk; only real (llm) agents are shown.
	if err := st.UpsertAgent(ctx, queue.Agent{ID: "a2", Name: "a2", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "llm",
		AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	var lastRun int64
	for i, key := range []string{"desk1", "desk2"} {
		res, err := st.Ingest(ctx, queue.IngestInput{IdemKey: key, Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: json.RawMessage(`{"close":` + strconv.Itoa(i+1) + `}`)})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range res.Runs {
			if r.AgentID == "a2" {
				lastRun = r.RunID
			}
		}
	}
	code, body := call(t, "GET", hs.URL+"/api/v1/desk", "", "", nil)
	if code != 200 {
		t.Fatalf("desk: %d %v", code, body)
	}
	rows := body["instruments"].([]any)
	if len(rows) != 3 {
		t.Fatalf("three instruments, got %d", len(rows))
	}
	wti := rows[0].(map[string]any) // the one with an enabled agent sorts first
	if wti["symbol"] != "WTICO/USD" || wti["trades"].(float64) != 2 || wti["wins"].(float64) != 1 || wti["realized"].(float64) != 3 || wti["signals"].(float64) != 1 {
		t.Fatalf("wrong summary: %v", wti)
	}
	if len(wti["agents"].([]any)) != 1 {
		t.Fatalf("the agent must appear under its instrument: %v", wti["agents"])
	}
	// the agent row carries its newest run; the console hands lastAt to new Date(), so it must be RFC 3339
	ag := wti["agents"].([]any)[0].(map[string]any)
	lastAt, _ := ag["lastAt"].(string)
	if _, err := time.Parse(time.RFC3339, lastAt); err != nil || ag["lastRunId"] != float64(lastRun) || ag["lastStatus"] != "queued" {
		t.Fatalf("the agent must carry its newest run %d with an RFC 3339 lastAt: %v", lastRun, ag)
	}
	// a watched pair's freshness is its newest stored bar, and the newest engine signal wins whatever the order
	if wti["live"] != true || !sameTime(wti["dataThrough"], "2026-01-01T10:05:00Z") || wti["lastSignal"] != "sell" || wti["lastSignalAt"] != "2026-01-01T09:55:00Z" {
		t.Fatalf("wti freshness must come from the store: %v", wti)
	}
	// silver has no candles: no granularity and no data time
	if silver := rows[1].(map[string]any); silver["symbol"] != "XAG/USD" || len(silver["granularities"].([]any)) != 0 || silver["dataThrough"] != nil || silver["lastSignal"] != nil {
		t.Fatalf("silver has no history: %v", silver)
	}
	// gold is not watched, so its freshness comes from the imported store rows: every granularity, the newest bar over all of
	// them and the newest signal, where the granularity and then the kind break a tie in time. The newest bar is on H1, which sorts
	// before M5, so the bar time of a later granularity must not replace a newer one. Two kinds share H1 at 10:15, and
	// only the lower kind may join: a second joined signal would list each granularity twice. Only the winner (H1, a-flip)
	// is buy, so a reversed granularity order (M5) or a reversed kind order (supertrend-flip) yields sell and fails.
	gold := rows[2].(map[string]any)
	grans, _ := gold["granularities"].([]any)
	if gold["live"] == true || len(grans) != 2 || grans[0] != "H1" || grans[1] != "M5" || !sameTime(gold["dataThrough"], "2026-01-01T11:00:00Z") ||
		gold["signals"].(float64) != 4 || gold["lastSignal"] != "buy" || !sameTime(gold["lastSignalAt"], "2026-01-01T10:15:00Z") {
		t.Fatalf("gold freshness must come from the store: %v", gold)
	}
	code, d := call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd?granularity=M5", "", "", nil)
	if code != 200 || len(d["candles"].([]any)) != 2 || len(d["trades"].([]any)) != 2 {
		t.Fatalf("detail: %d %v", code, d)
	}
	// each granularity names its candle count and newest bar, the larger count first
	code, d = call(t, "GET", hs.URL+"/api/v1/instruments/xau-usd", "", "", nil)
	gs, _ := d["granularities"].([]any)
	if code != 200 || len(gs) != 2 {
		t.Fatalf("gold detail: %d %v", code, d)
	}
	m5, h1 := gs[0].(map[string]any), gs[1].(map[string]any)
	if m5["granularity"] != "M5" || m5["candles"] != float64(2) || !sameTime(m5["last"], "2026-01-01T10:15:00Z") ||
		h1["granularity"] != "H1" || h1["candles"] != float64(1) || !sameTime(h1["last"], "2026-01-01T11:00:00Z") {
		t.Fatalf("gold granularities: %v", gs)
	}
	// an alert link can name a granularity that was never imported; the response names the fallback so the page can follow it
	code, d = call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd?granularity=M15", "", "", nil)
	if code != 200 || d["granularity"] != "M5" || len(d["candles"].([]any)) != 2 {
		t.Fatalf("a granularity with no imported candles must fall back to M5 and say so: %d %v", code, d)
	}
	// an instrument with no candles still names a real timeframe, so the chart does not wait forever
	if code, d = call(t, "GET", hs.URL+"/api/v1/instruments/xag-usd?granularity=", "", "", nil); code != 200 || d["granularity"] != "M5" {
		t.Fatalf("an instrument without candles must default to M5: %d %v", code, d)
	}
	if code, _ := call(t, "GET", hs.URL+"/api/v1/instruments/nope", "", "", nil); code != 404 {
		t.Fatalf("unknown slug must be 404, got %d", code)
	}
}

// A timeframe watched after the import is listed before its first candle, and its seed by the keeper shows on the
// next read; a watched timeframe without candles never becomes the default tab.
func TestInstrumentListsAWatchedTimeframeBeforeItsFirstCandle(t *testing.T) {
	hs, st := setup(t)
	ctx := context.Background()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI','commodities'), ('XAU/USD','Gold','commodities'), ('BCO/USD','Brent','commodities')`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, s := range []struct{ inst, gran string }{{"WTICO/USD", "M5"}, {"XAU/USD", "H1"}} {
		if _, err := marketdata.Upsert(ctx, st.DB, s.inst, s.gran, []marketdata.Candle{{Time: at, Complete: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,WTICO/USD|H1,XAU/USD,BCO/USD|H1,BCO/USD|"}, nil); err != nil {
		t.Fatal(err)
	}
	grans := func(d map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, g := range d["granularities"].([]any) {
			out[g.(map[string]any)["granularity"].(string)] = g.(map[string]any)
		}
		return out
	}
	code, d := call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd", "", "", nil)
	if h1, ok := grans(d)["H1"]; code != 200 || d["granularity"] != "M5" || !ok || h1["candles"] != float64(0) || h1["last"] != nil {
		t.Fatalf("a watched H1 without candles must be listed with 0 candles and no last bar: %d %v", code, d)
	}
	if gs := d["granularities"].([]any); gs[0].(map[string]any)["granularity"] != "M5" {
		t.Fatalf("stored granularities come first: %v", gs)
	}
	if code, d = call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd?granularity=H1", "", "", nil); code != 200 || d["granularity"] != "H1" || len(d["candles"].([]any)) != 0 {
		t.Fatalf("the watched H1 opens on its empty state: %d %v", code, d)
	}
	if code, d = call(t, "GET", hs.URL+"/api/v1/instruments/xau-usd", "", "", nil); code != 200 || d["granularity"] != "H1" || grans(d)["M5"]["candles"] != float64(0) {
		t.Fatalf("a watched M5 without candles must not become the default tab: %d %v", code, d)
	}
	if code, d = call(t, "GET", hs.URL+"/api/v1/instruments/bco-usd", "", "", nil); code != 200 || d["granularity"] != "M5" || len(grans(d)) != 1 || grans(d)["H1"] == nil {
		t.Fatalf("with no stored timeframe the default stays M5, the watched H1 is listed, and an empty timeframe names no tab: %d %v", code, d)
	}

	// the keeper seeds the watched H1 on its first sweep
	now := time.Date(2026, 1, 1, 12, 30, 0, 0, time.UTC)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("granularity") != "H1" {
			io.WriteString(w, `{"candles":[]}`)
			return
		}
		io.WriteString(w, `{"candles":[{"time":"2026-01-01T10:00:00Z","mid":{"o":"1","h":"1","l":"1","c":"1"},"volume":1,"complete":true},`+
			`{"time":"2026-01-01T11:00:00Z","mid":{"o":"1","h":"1","l":"1","c":"1"},"volume":1,"complete":true}]}`)
	}))
	t.Cleanup(up.Close)
	k := &marketdata.Keeper{Store: marketdata.PGStore{DB: st.DB}, Client: up.Client(), BaseURL: up.URL, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now }, Pause: time.Nanosecond}
	if err := k.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	code, d = call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd?granularity=H1", "", "", nil)
	if h1 := grans(d)["H1"]; code != 200 || h1["candles"] != float64(2) || !sameTime(h1["last"], "2026-01-01T11:00:00Z") || len(d["candles"].([]any)) != 2 {
		t.Fatalf("the seeded H1 must list its candles: %d %v", code, d)
	}
}

// The live route itself is covered on the store in live_store_test.go; this test needs no candle provider.
func TestNewsForOneInstrument(t *testing.T) {
	hs, st := setup(t)
	ctx := context.Background()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities')`); err != nil {
		t.Fatal(err)
	}
	// without the jobOwner.news setting the route reads the store; an empty store is 200 with no items
	before := engineNewsCalls.Load()
	code, news := call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd/news", "", "", nil)
	if items, ok := news["items"].([]any); code != 200 || !ok || len(items) != 0 {
		t.Fatalf("an empty store must answer 200 with no items: %d %v", code, news)
	}

	// dated rows only, in the engine shape, and no engine call
	now := time.Now()
	ms := func(ago time.Duration) string { return now.Add(-ago).UTC().Format("2006-01-02T15:04:05.000Z") }
	seedNews(t, st.DB, now, []storedRow{
		{"WTICO/USD", "gdelt", "gdelt", "Tanker seized", time.Hour, " https://n.example/a ", ptrF(-3.5), 1},
		{"WTICO/USD", "google-news", "", "Pipeline shut", 2 * time.Hour, "javascript:x", nil, 0},
		{"WTICO/USD", "gdelt", "gdelt", "Port closed", 3 * time.Hour, "https://n.example/a b", nil, 0},
		{"WTICO/USD", "oilprice", "oilprice", "Old story", 30 * time.Hour, "https://n.example/old", nil, 0},
		{"WTICO/USD", "poll-marker", "", "poll marker: WTICO/USD", -1, "local://news-poll-marker/WTICO/USD", nil, 0},
		{"XAU/USD", "gdelt", "gdelt", "Gold story", time.Hour, "https://n.example/gold", nil, 0},
	})
	want := []any{
		map[string]any{"title": "Tanker seized", "source": "gdelt", "provider": "gdelt", "time": ms(time.Hour), "tone": -3.5, "escalation": true, "url": "https://n.example/a"},
		map[string]any{"title": "Pipeline shut", "source": "google-news", "provider": nil, "time": ms(2 * time.Hour), "tone": nil, "escalation": false, "url": nil},
		map[string]any{"title": "Port closed", "source": "gdelt", "provider": "gdelt", "time": ms(3 * time.Hour), "tone": nil, "escalation": false, "url": nil},
	}
	code, news = call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd/news", "", "", nil)
	if code != 200 || !reflect.DeepEqual(news["items"], want) || news["hours"] != float64(24) {
		t.Fatalf("stored news: %d %v\nwant items %v", code, news, want)
	}
	if code, news = call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd/news?hours=48", "", "", nil); code != 200 || len(news["items"].([]any)) != 4 {
		t.Fatalf("48 hours of stored news must add the old story: %d %v", code, news)
	}
	if n := engineNewsCalls.Load() - before; n != 0 {
		t.Fatalf("the engine got %d news calls", n)
	}

	if code, _ := call(t, "GET", hs.URL+"/api/v1/instruments/nope/live", "", "", nil); code != 404 {
		t.Fatalf("unknown instrument must be 404, got %d", code)
	}

	// a failed store read is a 500, never the engine's copy or an empty list
	if _, err := st.DB.ExecContext(ctx, `DROP TABLE news`); err != nil {
		t.Fatal(err)
	}
	if code, news = call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd/news", "", "", nil); code != 500 {
		t.Fatalf("a failed store read must answer 500: %d %v", code, news)
	}
	if n := engineNewsCalls.Load() - before; n != 0 {
		t.Fatalf("a failed store read must not fall back to the engine, got %d news calls", n)
	}
}

func TestWebURLMatchesTheEngineURLTest(t *testing.T) {
	for raw, want := range map[string]string{
		"https://n.example/a":        "https://n.example/a",
		"  https://n.example/a  ":    "https://n.example/a",
		"HTTP://n.example/a":         "HTTP://n.example/a",
		"\ufeffhttps://n.example/a":  "https://n.example/a",
		"https://n.example/a\u0085b": "https://n.example/a\u0085b",
		"":                           "",
		"ftp://n.example/a":          "",
		"https://":                   "",
		"https://n.example/a b":      "",
		"https://n.example/a\u00a0b": "",
		"https://n.example/a\u2028b": "",
		"https://n.example/a\u000bb": "",
		"http\u017f://n.example/a":   "",
	} {
		got := webURL(raw)
		if (want == "") != (got == nil) || (got != nil && *got != want) {
			t.Errorf("webURL(%q) = %v, want %q", raw, got, want)
		}
	}
}

// storedRow is one news row; an empty provider stores NULL and a negative ago stores a NULL time.
type storedRow struct {
	instrument, source, provider, title string
	ago                                 time.Duration
	url                                 string
	tone                                *float64
	escalation                          int
}

func seedNews(t *testing.T, d *sql.DB, now time.Time, rows []storedRow) {
	t.Helper()
	for _, r := range rows {
		var provider, tm any
		if r.provider != "" {
			provider = r.provider
		}
		if r.ago >= 0 {
			tm = db.TS(now.Add(-r.ago))
		}
		if _, err := d.Exec(`INSERT INTO news (instrument, source, title, time, url, tone, escalation, fetched_at, provider)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.instrument, r.source, r.title, tm, r.url, r.tone, r.escalation, db.TS(now), provider); err != nil {
			t.Fatal(err)
		}
	}
}

func ptrF(v float64) *float64 { return &v }

// The digest reads the store without the jobOwner.news setting and without an engine.
func TestNewsDigestFollowsTheStore(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	ctx := context.Background()
	now := time.Now()
	srv := New(Config{WorkerToken: "w", IngestToken: "i"}, st, slog.New(slog.DiscardHandler))
	empty, ok := srv.newsDigest(ctx, "WTICO/USD")
	if !ok {
		t.Fatal("an empty store must give a digest")
	}
	seedNews(t, st.DB, now, []storedRow{
		{"WTICO/USD", "gdelt", "gdelt", "Tanker seized", time.Hour, "https://n.example/a", nil, 1},
		{"WTICO/USD", "google-news", "google-news", "Pipeline shut", 2 * time.Hour, "https://n.example/b", nil, 0},
	})
	fromStore, ok := srv.newsDigest(ctx, "WTICO/USD")
	if !ok || fromStore == empty {
		t.Fatalf("stored headlines must change the digest: %q (%t)", fromStore, ok)
	}
	if again, _ := srv.newsDigest(ctx, "WTICO/USD"); again != fromStore {
		t.Fatalf("the same rows must give the same digest: %q, %q", again, fromStore)
	}
	seedNews(t, st.DB, now, []storedRow{{"WTICO/USD", "oilprice", "oilprice", "Refinery fire", 10 * time.Minute, "https://n.example/c", nil, 0}})
	if newer, ok := srv.newsDigest(ctx, "WTICO/USD"); !ok || newer == fromStore {
		t.Fatalf("a new stored headline must change the digest: %q (%t)", newer, ok)
	}
	if _, err := st.DB.ExecContext(ctx, `DROP TABLE news`); err != nil {
		t.Fatal(err)
	}
	if digest, ok := srv.newsDigest(ctx, "WTICO/USD"); ok {
		t.Fatalf("a failed store read must report no digest, got %q", digest)
	}
}

// newsContext against the engine's newsContextFor on the same rows, in its millisecond time form.
func TestNewsContextMatchesTheEngine(t *testing.T) {
	now := time.Now()
	ms := func(ago time.Duration) string { return now.Add(-ago).UTC().Format("2006-01-02T15:04:05.000Z") }
	// seven dated rows inside 24 hours; Six, outside the newest 5, escalates, and Four escalates when four is 1
	rows := func(four int) []storedRow {
		return []storedRow{
			{"WTICO/USD", "gdelt", "gdelt", "One", time.Hour, " https://n.example/1 ", nil, 0},
			{"WTICO/USD", "google-news", "", "Two", 2 * time.Hour, "javascript:x", nil, 0},
			{"WTICO/USD", "oilprice", "oilprice", "Three", 3 * time.Hour, "https://n.example/3", nil, 0},
			{"WTICO/USD", "gdelt", "gdelt", "Four", 4 * time.Hour, "https://n.example/4", ptrF(-2), four},
			{"WTICO/USD", "yahoo", "yahoo", "Five", 5 * time.Hour, "https://n.example/5 x", nil, 0},
			{"WTICO/USD", "gdelt", "gdelt", "Six", 6 * time.Hour, "https://n.example/6", nil, 1},
			{"WTICO/USD", "gdelt", "gdelt", "Seven", 7 * time.Hour, "https://n.example/7", nil, 0},
			{"WTICO/USD", "gdelt", "gdelt", "Stale", 30 * time.Hour, "https://n.example/8", nil, 1},
			{"WTICO/USD", "poll-marker", "", "poll marker: WTICO/USD", -1, "local://news-poll-marker/WTICO/USD", nil, 0},
			{"XAU/USD", "gdelt", "gdelt", "Gold", time.Hour, "https://n.example/9", nil, 1},
		}
	}
	// the engine's block for rows, with or without the provider footnotes
	node := func(escalation, footnotes bool) string {
		p := func(provider string) string {
			if !footnotes {
				return ""
			}
			return `,"provider":"` + provider + `"`
		}
		return fmt.Sprintf(`{"escalation":%t,"headlines":[`+
			`{"title":"One","source":"gdelt","time":%q,"url":"https://n.example/1"%s},`+
			`{"title":"Two","source":"google-news","time":%q},`+
			`{"title":"Three","source":"oilprice","time":%q,"url":"https://n.example/3"%s},`+
			`{"title":"Four","source":"gdelt","time":%q,"url":"https://n.example/4"%s},`+
			`{"title":"Five","source":"yahoo","time":%q%s}],"asOf":%q}`,
			escalation, ms(time.Hour), p("gdelt"), ms(2*time.Hour), ms(3*time.Hour), p("oilprice"), ms(4*time.Hour), p("gdelt"),
			ms(5*time.Hour), p("yahoo"), ms(time.Hour))
	}
	for _, tc := range []struct {
		name      string
		rows      []storedRow
		footnotes any // nil leaves the setting unset
		want      string
		sql       string // runs after the seed when set
	}{
		{"no rows inside 24 hours", rows(1)[7:], nil, "null", ""},
		{"footnotes unset", rows(1), nil, node(true, true), ""},
		{"footnotes true", rows(1), true, node(true, true), ""},
		{`footnotes "1"`, rows(1), "1", node(true, true), ""},
		{`footnotes "0"`, rows(1), "0", node(true, false), ""},
		{"footnotes false", rows(1), false, node(true, false), ""},
		{"escalation outside the newest 5", rows(0), nil, node(false, true), ""},
		// Two keeps no provider key when its provider is stored empty instead of NULL
		{"empty provider", rows(1), nil, node(true, true), `UPDATE news SET provider = '' WHERE title = 'Two'`},
		{"settings do not read", rows(1), nil, "null", `DROP TABLE settings`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := queue.NewDB(testutil.DB(t))
			seedNews(t, st.DB, now, tc.rows)
			if tc.sql != "" {
				if _, err := st.DB.Exec(tc.sql); err != nil {
					t.Fatal(err)
				}
			}
			if tc.footnotes != nil {
				if _, _, err := settings.Write(context.Background(), st.DB, settings.FromAPI, map[string]any{"sentinelSourceFootnotes": tc.footnotes}, nil); err != nil {
					t.Fatal(err)
				}
			}
			srv := New(Config{WorkerToken: "w", IngestToken: "i"}, st, slog.New(slog.DiscardHandler))
			got := srv.newsContext(context.Background(), "WTICO/USD")
			if tc.want == "null" && got != nil {
				t.Fatalf("want a literal nil, got %#v", got)
			}
			if g, _ := json.Marshal(got); !sameJSON(string(g), tc.want) {
				t.Fatalf("newsContext = %s\nwant %s", g, tc.want)
			}
		})
	}
}

func TestPriceAnswersFromTheProviderWithoutTheEngine(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	if _, err := st.DB.ExecContext(context.Background(), `INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities')`); err != nil {
		t.Fatal(err)
	}
	// price serves the api against a fake provider that answers status and body, and returns the route's answer.
	price := func(slug string, status int, body string) (int, map[string]any) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("instruments") != "WTICO/USD" {
				http.Error(w, "wrong instrument", 400)
				return
			}
			w.WriteHeader(status)
			io.WriteString(w, body)
		}))
		t.Cleanup(up.Close)
		srv := New(Config{WorkerToken: "w", IngestToken: "i", EngineURL: fakeEngine(t).URL, PricingURL: up.URL}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		hs := httptest.NewServer(srv.Handler())
		t.Cleanup(hs.Close)
		return call(t, "GET", hs.URL+"/api/v1/instruments/"+slug+"/price", "", "", nil)
	}
	before := enginePriceCalls.Load()
	code, p := price("wtico-usd", 200, `{"prices":[{"time":"2026-01-01T10:05:01Z","bids":[{"price":"1.12"}],"asks":[{"price":"1.13"}]}]}`)
	want := map[string]any{"ok": true, "instrument": "WTICO/USD", "time": "2026-01-01T10:05:01Z", "bid": 1.12, "ask": 1.13, "mid": 1.13, "prevMid": nil, "spread": 0.01}
	if code != 200 || !reflect.DeepEqual(p, want) {
		t.Fatalf("price: %d %v, want %v", code, p, want)
	}
	if n := enginePriceCalls.Load() - before; n != 0 {
		t.Errorf("the price route must not call the engine, it made %d calls", n)
	}
	if code, p := price("wtico-usd", 200, `{"prices":[{"bids":[{"price":"2"}],"asks":[{"price":"2"}]}]}`); code != 200 || !reflect.DeepEqual(p,
		map[string]any{"ok": true, "instrument": "WTICO/USD", "time": nil, "bid": 2.0, "ask": 2.0, "mid": 2.0, "prevMid": nil, "spread": 0.0}) {
		t.Errorf("a quote without a time must answer time null: %d %v", code, p)
	}
	if code, _ := price("nope", 200, "{}"); code != 404 {
		t.Errorf("unknown instrument must be 404, got %d", code)
	}
	for _, c := range []struct {
		status    int
		body, err string
	}{
		{500, "", "pricing HTTP 500"},
		{200, `{"prices":[{"asks":[{"price":"1.13"}]}]}`, "pricing returned no bid/ask"},
		{200, `{"prices":[{"bids":[{"price":""}],"asks":[{"price":"1.13"}]}]}`, "pricing returned no bid/ask"},
		{200, `{"prices":[{"bids":[{"price":"1.12"}],"asks":[{"price":"Infinity"}]}]}`, "pricing returned no bid/ask"},
	} {
		if code, body := price("wtico-usd", c.status, c.body); code != 502 || !reflect.DeepEqual(body, map[string]any{"error": c.err}) {
			t.Errorf("%d %s: want 502 with %q, got %d %v", c.status, c.body, c.err, code, body)
		}
	}
}

func TestEngineProxyAllowlist(t *testing.T) {
	ts, _ := setup(t)
	get := func(method, path string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader("{}"))
		req.Header.Set("Origin", ts.URL)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, body := get("POST", "/api/v1/engine/settings"); code != 200 || !strings.Contains(body, `"method":"POST"`) || strings.Contains(body, ts.URL) {
		t.Fatalf("settings not forwarded cleanly: %d %s", code, body)
	}
	for _, p := range []string{"/api/v1/engine/portfolio-secret", "/api/v1/engine/health", "/api/v1/engine/../x"} {
		if code, _ := get("GET", p); code != 404 {
			t.Fatalf("%s should be refused, got %d", p, code)
		}
	}
	// standing rules the bot reads are not a console surface
	for _, m := range []string{"GET", "POST"} {
		if code, _ := get(m, "/api/v1/engine/memories"); code != 404 {
			t.Fatalf("%s memories should be refused, got %d", m, code)
		}
	}
	if code, _ := get("DELETE", "/api/v1/engine/settings"); code != 405 {
		t.Fatalf("DELETE settings should be refused, got %d", code)
	}
	for _, route := range []string{"/api/v1/engine/predict", "/api/v1/engine/predictions"} {
		for _, method := range []string{"GET", "POST"} {
			if code, _ := get(method, route); code != 404 {
				t.Fatalf("%s %s should be refused, got %d", method, route, code)
			}
		}
	}
	// paper bot switches, allocation and executable paths never pass through the console
	post := func(body string) int {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/engine/settings", strings.NewReader(body))
		req.Header.Set("Origin", ts.URL)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for _, body := range []string{
		`{"bot":{"bots":{"WTICO/USD|M5":{"enabled":true}}}}`,
		`{"bot":{"bots":{"WTICO/USD|M5":{"allocationPct":50}}}}`,
		`{"claudeBin":"/tmp/x"}`, `{"provider":"pi","piBin":"/tmp/x"}`,
		`{"notesFile":"/etc/passwd"}`,
	} {
		if code := post(body); code != http.StatusForbidden {
			t.Fatalf("%s must be refused, got %d", body, code)
		}
	}
	// the refusal names every refused key in a stable order
	for i := 0; i < 5; i++ {
		_, out := call(t, "POST", ts.URL+"/api/v1/engine/settings", "", `{"piBin":"x","bot":{},"watchers":"","notesFile":"y"}`, map[string]string{"Origin": ts.URL})
		if out["error"] != "the console may not write the engine settings bot, notesFile, piBin" {
			t.Fatalf("refusal message: %v", out["error"])
		}
	}
	// every key the console Settings page writes still passes
	for _, body := range []string{
		`{"watchers":"WTICO/USD|M5"}`,
		`{"provider":"openai","models":{"openai":"m"},"OPENAI_BASE_URL":"u","OPENAI_API_KEY":"k","ANTHROPIC_API_KEY":"k","maxCompletionTokens":100}`,
		`{"PUSHOVER_ENABLED":"1","PUSHOVER_USER":"u","PUSHOVER_TOKEN":"t"}`,
		`{"TYPESAFE_API_KEY":"k","predictionEnabled":"1"}`,
		`{"ind":"ema","freshBars":3,"impulseVolMult":2,"impulseVolWindow":20,"impulseCooldownBars":5,"filterMaxCompletionTokens":200,"keepFresh":"1","sentinelSourceFootnotes":"0","NEWSAPI_AI_MODE":"auto","GNEWS_MODE":"off"}`,
	} {
		if code := post(body); code != 200 {
			t.Fatalf("%s must still pass, got %d", body, code)
		}
	}
}

func TestEngineEventsGainIndicatorLevels(t *testing.T) {
	hs, st := setup(t)
	send := func(key, payload string) string {
		body := `{"idempotencyKey":"` + key + `","instrument":"WTICO/USD","granularity":"M5","event":"flip","payload":` + payload + `}`
		if code, out := call(t, "POST", hs.URL+"/api/v1/events", "i", body, nil); code != 202 {
			t.Fatalf("ingest: %d %v", code, out)
		}
		var got string
		if err := st.DB.QueryRowContext(context.Background(), `SELECT payload->'indicators'->>'atr14' FROM snapshots WHERE idem_key=$1`, key).Scan(&got); err != nil {
			// a NULL means the key is absent
			return ""
		}
		return got
	}
	if got := send("ind-1", `{"asOf":"x"}`); got != "0.42" {
		t.Fatalf("the engine's indicator levels must be added to the snapshot, got %q", got)
	}
	// numbers the engine already supplied are never overwritten
	if got := send("ind-2", `{"indicators":{"atr14":7}}`); got != "7" {
		t.Fatalf("existing indicators must stay, got %q", got)
	}
}

// countingIndicators serves /api/indicators with a different atr14 on each call, or a 500 while fail is set.
func countingIndicators(t *testing.T) (string, *atomic.Int32, *atomic.Bool) {
	calls, fail := new(atomic.Int32), new(atomic.Bool)
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/indicators" {
			http.NotFound(w, r)
			return
		}
		n := calls.Add(1)
		if fail.Load() {
			http.Error(w, "down", 500)
			return
		}
		io.WriteString(w, `{"indicators":{"atr14":`+strconv.Itoa(int(n))+`}}`)
	}))
	t.Cleanup(eng.Close)
	return eng.URL, calls, fail
}

// m5Bars returns n M5 bars ending at last, oldest first, in the store's form and in the indicator form.
func m5Bars(last time.Time, n int, shift float64) ([]marketdata.Candle, []indicator.Candle) {
	var cs []marketdata.Candle
	var bars []indicator.Candle
	for i := n - 1; i >= 0; i-- {
		at, p := last.Add(-time.Duration(i)*5*time.Minute), shift+70+float64(i%7)/10+float64(i)/100
		cs = append(cs, marketdata.Candle{Time: at, Open: p, High: p + 0.3, Low: p - 0.2, Close: p + 0.1, Volume: float64(10 + i%5), Complete: true})
		bars = append(bars, indicator.Candle{Time: at.Format(marketdata.EngineTime), Open: p, High: p + 0.3, Low: p - 0.2, Close: p + 0.1, Volume: float64(10 + i%5)})
	}
	return cs, bars
}

// labelled is the indicator part of an enriched snapshot.
type labelled struct {
	Indicators json.RawMessage `json:"indicators"`
	Source     string          `json:"indicatorsSource"`
	AsOf       string          `json:"indicatorsAsOf"`
	ObservedAt string          `json:"indicatorsObservedAt"`
	Version    int             `json:"envelopeVersion"`
	Status     string          `json:"contextStatus"`
}

func readLabelled(t *testing.T, payload []byte) labelled {
	t.Helper()
	var l labelled
	if err := json.Unmarshal(payload, &l); err != nil {
		t.Fatalf("%v: %s", err, payload)
	}
	return l
}

func TestEngineEventIndicatorsArePointInTimeFromTheStore(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	engURL, calls, _ := countingIndicators(t)
	srv := New(Config{IngestToken: "i", EngineURL: engURL}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	if err := st.UpsertAgent(ctx, queue.Agent{ID: "a1", Name: "a1", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// jobOwner.candles stays unset: a full window ending at asOf is correct whoever stored it
	last := time.Date(2026, 3, 2, 14, 0, 0, 0, time.UTC)
	cs, bars := m5Bars(last, 300, 0)
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	asOf := last.Format(marketdata.EngineTime)
	payload := `{"asOf":"` + asOf + `","close":1}`
	deliver := func(key string) labelled {
		body := `{"idempotencyKey":"` + key + `","instrument":"WTICO/USD","granularity":"M5","event":"flip","payload":` + payload + `}`
		if code, out := call(t, "POST", hs.URL+"/api/v1/events", "i", body, nil); code != 202 {
			t.Fatalf("ingest: %d %v", code, out)
		}
		var raw string
		if err := st.DB.QueryRowContext(ctx, `SELECT payload FROM snapshots WHERE idem_key=$1`, key).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return readLabelled(t, []byte(raw))
	}
	a := deliver("pit-a")
	// the next 10 bars close before the replay arrives
	later, _ := m5Bars(last.Add(50*time.Minute), 10, 5)
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", later); err != nil {
		t.Fatal(err)
	}
	b := deliver("pit-b")

	want, err := json.Marshal(indicator.Summary(bars))
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []labelled{a, b} {
		if got.Source != "store" || got.AsOf != asOf || got.ObservedAt != "" {
			t.Fatalf("the store path must be labelled with the event's bar: %+v", got)
		}
		if string(got.Indicators) != string(want) {
			t.Fatalf("indicators must be the summary of the 300 bars up to asOf:\n got %s\nwant %s", got.Indicators, want)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("a full store window needs no engine call: %d calls", calls.Load())
	}
}

func TestEngineEventIndicatorsFallBackToTheEngineWithALabel(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	engURL, calls, fail := countingIndicators(t)
	s := &Server{st: st, eng: tools.NewEngine(engURL)}
	last := time.Date(2026, 3, 2, 14, 0, 0, 0, time.UTC)
	cs, _ := m5Bars(last, 300, 0)
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	if _, err := marketdata.Upsert(ctx, st.DB, "BCO/USD", "M5", cs[1:]); err != nil {
		t.Fatal(err)
	}
	event := func(instrument, asOf string) labelled {
		return readLabelled(t, s.withIndicators(ctx, instrument, "M5", json.RawMessage(`{"asOf":"`+asOf+`","close":1}`), true))
	}
	for name, got := range map[string]labelled{
		"299 bars up to asOf":        event("BCO/USD", last.Format(marketdata.EngineTime)),
		"no bar at asOf yet":         event("WTICO/USD", last.Add(5*time.Minute).Format(marketdata.EngineTime)),
		"asOf between two bar opens": event("WTICO/USD", last.Add(time.Minute).Format(marketdata.EngineTime)),
		"an asOf the parser refuses": event("WTICO/USD", "x"),
		"a null asOf":                readLabelled(t, s.withIndicators(ctx, "WTICO/USD", "M5", json.RawMessage(`{"asOf":null,"close":1}`), true)),
	} {
		observed, err := time.Parse(time.RFC3339, got.ObservedAt)
		if got.Source != "engine-current" || got.Status != "missing" || err != nil || observed.Location() != time.UTC || got.AsOf != "" || !strings.HasPrefix(string(got.Indicators), `{"atr14":`) {
			t.Errorf("%s: want the engine's indicators labelled engine-current with a read time: %+v", name, got)
		}
	}
	if calls.Load() != 5 {
		t.Fatalf("each fallback reads the engine once: %d calls", calls.Load())
	}

	fail.Store(true)
	if got := event("BCO/USD", last.Format(marketdata.EngineTime)); got.Source != "missing" || got.Status != "missing" || got.Indicators != nil || got.ObservedAt != "" {
		t.Fatalf("with neither source the snapshot says indicators are missing: %+v", got)
	}
}

func TestWakeIndicatorsAreLabelledByTheirSource(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	engURL, _, fail := countingIndicators(t)
	s := &Server{st: st, eng: tools.NewEngine(engURL)}
	enrich := s.WakeEnricher()
	wake := func(instrument string) labelled {
		out, err := enrich(ctx, queue.Agent{Instrument: instrument, Granularity: "M5"}, json.RawMessage(`{"event":"tripwire","close":1}`))
		if err != nil {
			t.Fatal(err)
		}
		return readLabelled(t, out)
	}
	// the newest stored bar opened 5 to 6 minutes ago, well inside the 2-bar window; BCO/USD has no stored bar
	newest := time.Now().UTC().Truncate(time.Minute).Add(-5 * time.Minute)
	cs, bars := m5Bars(newest, 20, 0)
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}

	want, _ := json.Marshal(indicator.Summary(bars))
	if got := wake("WTICO/USD"); got.Source != "store" || got.AsOf != newest.Format(marketdata.EngineTime) || got.ObservedAt != "" || string(got.Indicators) != string(want) {
		t.Fatalf("a fresh store gives the wake its summary, labelled with the newest bar: %+v", got)
	}
	if got := wake("BCO/USD"); got.Source != "engine-current" || got.ObservedAt == "" || got.AsOf != "" || got.Indicators == nil {
		t.Fatalf("without a fresh store a wake reads the engine, labelled engine-current: %+v", got)
	}
	fail.Store(true)
	if got := wake("BCO/USD"); got.Source != "missing" || got.Indicators != nil {
		t.Fatalf("with neither source a wake says indicators are missing: %+v", got)
	}
}

func TestExistingIndicatorsGainOnlyTheEnvelope(t *testing.T) {
	engURL, calls, _ := countingIndicators(t)
	s := &Server{st: queue.NewDB(testutil.DB(t)), eng: tools.NewEngine(engURL)}
	for in, status := range map[string]string{
		`{"z":1,"indicators":{"atr14":7},"asOf":"2026-03-02T14:00:00.000000000Z"}`: "complete",
		`{"z":1, "indicators": null}`: "missing",
	} {
		var got, want map[string]any
		if err := json.Unmarshal(s.withIndicators(context.Background(), "WTICO/USD", "M5", json.RawMessage(in), true), &got); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(in), &want)
		want["envelopeVersion"], want["contextStatus"] = float64(1), status
		if !reflect.DeepEqual(got, want) {
			t.Errorf("a payload with indicators gains only the envelope:\n got %v\nwant %v", got, want)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("existing indicators need no engine call: %d calls", calls.Load())
	}
}

func TestContextStatusPerEngineAndWakePath(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	engURL, _, fail := countingIndicators(t)
	s := &Server{st: st, eng: tools.NewEngine(engURL)}
	enrich := s.WakeEnricher()
	// WTICO/USD holds an old full window for engine events; BCO/USD holds a fresh store for wakes
	last := time.Date(2026, 3, 2, 14, 0, 0, 0, time.UTC)
	old, _ := m5Bars(last, 300, 0)
	fresh, _ := m5Bars(time.Now().UTC().Truncate(time.Minute).Add(-5*time.Minute), 20, 0)
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M5", old); err != nil {
		t.Fatal(err)
	}
	if _, err := marketdata.Upsert(ctx, st.DB, "BCO/USD", "M5", fresh); err != nil {
		t.Fatal(err)
	}
	asOf, after := last.Format(marketdata.EngineTime), last.Add(5*time.Minute).Format(marketdata.EngineTime)
	for _, tc := range []struct {
		name, instrument, payload string
		engine, fail              bool
		source, status            string
	}{
		{"engine store", "WTICO/USD", `{"asOf":"` + asOf + `"}`, true, false, "store", "complete"},
		{"engine engine-current", "WTICO/USD", `{"asOf":"` + after + `"}`, true, false, "engine-current", "missing"},
		{"engine missing", "WTICO/USD", `{"asOf":"` + after + `"}`, true, true, "missing", "missing"},
		{"engine null asOf", "WTICO/USD", `{"asOf":null}`, true, false, "engine-current", "missing"},
		{"engine without asOf reads no fresh store", "BCO/USD", `{"close":1}`, true, false, "engine-current", "missing"},
		{"engine producer label engine-current", "WTICO/USD", `{"indicators":{"atr14":1},"indicatorsSource":"engine-current"}`, true, false, "engine-current", "missing"},
		{"engine producer label other", "WTICO/USD", `{"indicators":{"atr14":1},"indicatorsSource":"producer"}`, true, false, "producer", "missing"},
		{"engine producer label store", "WTICO/USD", `{"indicators":{"atr14":1},"indicatorsSource":"store"}`, true, false, "store", "complete"},
		{"wake store", "BCO/USD", `{"event":"tripwire"}`, false, false, "store", "complete"},
		{"wake engine-current", "WTICO/USD", `{"event":"tripwire"}`, false, false, "engine-current", "complete"},
		{"wake missing", "WTICO/USD", `{"event":"tripwire"}`, false, true, "missing", "missing"},
	} {
		fail.Store(tc.fail)
		var out json.RawMessage
		if tc.engine {
			out = s.withIndicators(ctx, tc.instrument, "M5", json.RawMessage(tc.payload), true)
		} else {
			var err error
			if out, err = enrich(ctx, queue.Agent{Instrument: tc.instrument, Granularity: "M5"}, json.RawMessage(tc.payload)); err != nil {
				t.Fatal(err)
			}
		}
		if got := readLabelled(t, out); got.Source != tc.source || got.Status != tc.status || got.Version != 1 {
			t.Errorf("%s: want %s labelled %s with envelope 1: %+v", tc.name, tc.source, tc.status, got)
		}
	}
}

func TestUnencodableIndicatorsAreStoredAsMissing(t *testing.T) {
	m := map[string]any{"close": 1, "indicators": map[string]any{"atr14": math.Inf(1)}, "indicatorsSource": "store", "indicatorsAsOf": "t"}
	envelope(m, "complete")
	var got map[string]any
	if err := json.Unmarshal(encodeEnriched(m, json.RawMessage(`{"close":1}`)), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"close": float64(1), "indicatorsSource": "missing", "envelopeVersion": float64(1), "contextStatus": "missing"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("an unencodable summary is stored as missing without indicators or their time:\n got %v\nwant %v", got, want)
	}
}

func TestOperatorAndDemoSnapshotsCarryTheEnvelope(t *testing.T) {
	down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	p, _ := storeSnapshot(t, fakeEngine(t).Config.Handler, down, nil)
	if p["contextStatus"] != "complete" || p["envelopeVersion"] != float64(1) || p["indicators"] == nil {
		t.Errorf("an operator snapshot on the store is complete: %v %v", p["contextStatus"], p["envelopeVersion"])
	}
	out, err := demoSnapshot(queue.Agent{Instrument: "WTICO/USD", Granularity: "M5"})
	if err != nil {
		t.Fatal(err)
	}
	if got := readLabelled(t, out); got.Status != "missing" || got.Version != 1 {
		t.Errorf("a demo snapshot is missing: %+v", got)
	}
}

// TestSnapshotEnvelopeCountsQuery runs the counts query of the envelope document, so the documented SQL keeps working.
func TestSnapshotEnvelopeCountsQuery(t *testing.T) {
	ctx := context.Background()
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "snapshot-envelope.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "```sql\n")
	query, _, closed := strings.Cut(rest, "```")
	if !ok || !closed {
		t.Fatal("the document holds no sql block")
	}
	st := queue.NewDB(testutil.DB(t))
	// two agents give each on-time snapshot two runs, so the join multiplies its rows
	for _, id := range []string{"a1", "a2"} {
		if err := st.UpsertAgent(ctx, queue.Agent{ID: id, Name: id, Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: []string{"get_snapshot"}, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	ingest := func(key, payload string, noRuns bool) queue.IngestResult {
		res, err := st.Ingest(ctx, queue.IngestInput{IdemKey: key, Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: json.RawMessage(payload), NoRuns: noRuns})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	ingest("complete", `{"envelopeVersion":1,"contextStatus":"complete"}`, false)
	missing := ingest("missing", `{"envelopeVersion":1,"contextStatus":"missing"}`, false)
	ingest("late", `{"late":true,"envelopeVersion":1,"contextStatus":"complete"}`, true)
	if _, err := st.DB.ExecContext(ctx, `UPDATE runs SET status='failed' WHERE id=$1`, missing.Runs[0].RunID); err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		Instrument, Day                                string
		Snapshots, Complete, Missing, Late, FailedRuns int
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.Instrument, &r.Day, &r.Snapshots, &r.Complete, &r.Missing, &r.Late, &r.FailedRuns); err != nil {
			t.Fatal(err)
		}
		t.Logf("%+v", r)
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// the stored receipt day, so a run across UTC midnight still compares one day
	var day string
	if err := st.DB.QueryRowContext(ctx, `SELECT substr(min(taken_at), 1, 10) FROM snapshots`).Scan(&day); err != nil {
		t.Fatal(err)
	}
	want := []row{{"WTICO/USD", day, 3, 2, 1, 1, 1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("counts:\n got %+v\nwant %+v", got, want)
	}
}

func TestStrategyNamesAreUniqueIgnoringCaseAndHaveNoTrailingSpace(t *testing.T) {
	strategyNamesAreUniqueIgnoringCaseAndHaveNoTrailingSpace(t, setup)
}

func strategyNamesAreUniqueIgnoringCaseAndHaveNoTrailingSpace(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	save := func(name string) int {
		c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/"+url.PathEscape(name)+"/versions", "", `{"prompt":"rules"}`, nil)
		return c
	}
	if c := save("Trend"); c != 200 {
		t.Fatalf("create: %d", c)
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Trend/versions", "", `{"prompt":"rules","baseVersion":1}`, nil); c != 200 {
		t.Fatalf("a new version of the same name: %d", c)
	}
	if c := save("trend"); c != 409 {
		t.Fatalf("a name differing only in case must be refused, got %d", c)
	}
	for _, bad := range []string{"Trend ", " Trend", "A "} {
		if c := save(bad); c != 400 {
			t.Fatalf("%q must be refused, got %d", bad, c)
		}
	}
	if c := save("Trend 2"); c != 200 {
		t.Fatalf("an inner space is fine: %d", c)
	}
	var n int
	if err := st.DB.QueryRowContext(context.Background(), `SELECT count(DISTINCT name) FROM strategies`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("strategies %d %v", n, err)
	}
}

func TestStrategyEditIgnoresArchivedActiveVersion(t *testing.T) {
	hs, st := setup(t)
	if _, err := st.DB.Exec(`INSERT INTO strategies
		(name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES ('trend',1,'old','console','2026-01-01T00:00:00.000000Z',true,true,false),
		       ('trend',2,'new','import','2026-01-02T00:00:00.000000Z',false,false,false)`); err != nil {
		t.Fatal(err)
	}
	url := hs.URL + "/api/v1/strategies/trend"
	code, out := call(t, "GET", url, "", "", nil)
	versions, _ := out["versions"].([]any)
	if code != 200 || len(versions) != 2 || versions[0].(map[string]any)["version"] != float64(2) {
		t.Fatalf("detail: %d %v", code, out)
	}
	for _, v := range versions {
		if v.(map[string]any)["active"] != false {
			t.Fatalf("expected no active version: %v", versions)
		}
	}
	if code, out := call(t, "POST", url+"/versions", "", `{"baseVersion":2,"editedVersion":1,"prompt":"edit"}`, nil); code != 409 || out["code"] != "stale_base_version" {
		t.Fatalf("archived selection: %d %v", code, out)
	}
	if code, out := call(t, "POST", url+"/versions", "", `{"baseVersion":2,"editedVersion":2,"prompt":"edit"}`, nil); code != 200 || out["version"] != float64(3) {
		t.Fatalf("latest selection: %d %v", code, out)
	}
}

func TestStrategySaveChecksEditedVersion(t *testing.T) {
	for _, switched := range []bool{false, true} {
		t.Run(fmt.Sprintf("switched=%t", switched), func(t *testing.T) {
			hs, st := setup(t)
			if _, err := st.DB.Exec(`INSERT INTO strategies
				(name,version,prompt,created_by,created_at,active,archived,dedicated)
				VALUES ('trend',1,'old','console','2026-01-01T00:00:00.000000Z',0,0,0),
				       ('trend',2,'live','console','2026-01-02T00:00:00.000000Z',1,0,0),
				       ('trend',3,'draft','chat','2026-01-03T00:00:00.000000Z',0,0,0)`); err != nil {
				t.Fatal(err)
			}
			url := hs.URL + "/api/v1/strategies/trend/versions"
			if code, out := call(t, "POST", url, "", `{"baseVersion":3,"editedVersion":1,"prompt":"updated"}`, nil); code != 409 || out["code"] != "stale_base_version" {
				t.Fatalf("wrong selection: %d %v", code, out)
			}
			if switched {
				if code, out := call(t, "POST", url+"/1/activate", "", `{"baseVersion":3}`, nil); code != 200 {
					t.Fatalf("activate: %d %v", code, out)
				}
			}
			code, out := call(t, "POST", url, "", `{"baseVersion":3,"editedVersion":2,"prompt":"updated"}`, nil)
			if !switched {
				if code != 200 || out["version"] != float64(4) {
					t.Fatalf("unchanged selection: %d %v", code, out)
				}
				return
			}
			if code != 409 || out["code"] != "stale_base_version" || out["currentVersion"] != float64(3) {
				t.Fatalf("switched selection: %d %v", code, out)
			}
			var total, active int
			if err := st.DB.QueryRow(`SELECT count(*), max(version) FILTER (WHERE active) FROM strategies WHERE name='trend'`).Scan(&total, &active); err != nil || total != 3 || active != 1 {
				t.Fatalf("after conflict: total=%d active=%d err=%v", total, active, err)
			}
		})
	}
}

func TestStrategySavePreservesNullScope(t *testing.T) {
	hs, st := setup(t)
	url := hs.URL + "/api/v1/strategies/"
	if code, out := call(t, "POST", url+"new/versions", "", `{"prompt":"new","instrument":"XAG/USD","granularity":"H1"}`, nil); code != 200 {
		t.Fatalf("create: %d %v", code, out)
	}
	var count int
	if err := st.DB.QueryRow(`SELECT count(*) FROM strategies WHERE name='new' AND instrument='XAG/USD' AND granularity='H1' AND dedicated`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("new scope: count=%d err=%v", count, err)
	}
	if _, err := st.DB.Exec(`INSERT INTO strategies
		(name,version,prompt,created_by,created_at,active,archived,instrument,granularity,dedicated)
		VALUES ('trend',1,'live','console','2026-01-01T00:00:00.000000Z',1,0,NULL,NULL,0),
		       ('trend',2,'draft','chat','2026-01-02T00:00:00.000000Z',0,0,'EUR/USD','M5',1)`); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, "POST", url+"trend/versions", "", `{"prompt":"edit","baseVersion":2,"instrument":"XAG/USD","granularity":"H1"}`, nil); code != 200 {
		t.Fatalf("edit: %d %v", code, out)
	}
	if err := st.DB.QueryRow(`SELECT count(*) FROM strategies WHERE name='trend' AND version=3 AND active AND instrument IS NULL AND granularity IS NULL AND NOT dedicated`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("inherited scope: count=%d err=%v", count, err)
	}
}

func TestStrategySaveKeepsActiveMetadataAfterChatDraft(t *testing.T) {
	hs, st := setup(t)
	const spec = `{"schema_version":1,"exit":{"stopAtr":1.5}}`
	if _, err := st.DB.Exec(`INSERT INTO strategies
		(name,version,prompt,spec,instruments,created_by,created_at,active,archived,instrument,granularity,dedicated)
		VALUES ('trend',1,'live',?,'WTICO/USD|M5','console','2026-01-01T00:00:00.000000Z',1,0,'WTICO/USD','M5',1),
		       ('trend',2,'draft',NULL,'EUR/USD|H1','chat','2026-01-02T00:00:00.000000Z',0,0,'EUR/USD','H1',0)`, spec); err != nil {
		t.Fatal(err)
	}
	url := hs.URL + "/api/v1/strategies/trend/versions"
	if code, out := call(t, "POST", url, "", `{"prompt":"edit","baseVersion":1}`, nil); code != 409 || out["currentVersion"] != float64(2) {
		t.Fatalf("stale edit: %d %v", code, out)
	}
	if code, out := call(t, "POST", url, "", `{"prompt":"edit","baseVersion":2}`, nil); code != 200 || out["version"] != float64(3) {
		t.Fatalf("save: %d %v", code, out)
	}
	var count int
	err := st.DB.QueryRow(`SELECT count(*) FROM strategies WHERE name='trend' AND version=3 AND active AND prompt='edit'
		AND spec=? AND instruments='WTICO/USD|M5' AND instrument='WTICO/USD' AND granularity='M5' AND dedicated`, spec).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("expected v3 with v1 metadata: count=%d err=%v", count, err)
	}
	// With no active version the console opens the latest one.
	if _, err := st.DB.Exec(`UPDATE strategies SET active=0 WHERE name='trend'`); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, "POST", url, "", `{"prompt":"next","baseVersion":3}`, nil); code != 200 {
		t.Fatalf("save without active version: %d %v", code, out)
	}
	err = st.DB.QueryRow(`SELECT count(*) FROM strategies WHERE name='trend' AND version=4 AND active AND spec=?`, spec).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("expected v4 with latest spec: count=%d err=%v", count, err)
	}
}

func TestStrategyVersionsSaveActivateAndAssign(t *testing.T) {
	strategyVersionsSaveActivateAndAssign(t, setup)
}

func strategyVersionsSaveActivateAndAssign(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	ctx := context.Background()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,instrument,granularity,dedicated)
		VALUES ('Trend',1,'v1 rules','import','2026-01-01T00:00:00.000000Z',true,false,'WTICO/USD','M5',true)`); err != nil {
		t.Fatal(err)
	}
	// an edit adds version 2, makes it the only active one and keeps the scope of v1
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Trend/versions", "", `{"prompt":"  v2 rules  ","baseVersion":1}`, nil); c != 200 || out["version"] != float64(2) {
		t.Fatalf("save: %d %v", c, out)
	}
	var active int
	var inst string
	if err := st.DB.QueryRowContext(ctx, `SELECT version, instrument FROM strategies WHERE name='Trend' AND active`).Scan(&active, &inst); err != nil || active != 2 || inst != "WTICO/USD" {
		t.Fatalf("active=%d inst=%q err=%v", active, inst, err)
	}
	// rollback
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Trend/versions/1/activate", "", `{"baseVersion":2}`, nil); c != 200 {
		t.Fatal(c)
	}
	var n int
	_ = st.DB.QueryRowContext(ctx, `SELECT count(*) FROM strategies WHERE name='Trend' AND active`).Scan(&n)
	if n != 1 {
		t.Fatal("only one version may be active")
	}
	_ = st.DB.QueryRowContext(ctx, `SELECT count(*) FROM strategies WHERE name='Trend' AND active AND version=1`).Scan(&n)
	if n != 1 {
		t.Fatal("v1 should be active again")
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Trend/versions/9/activate", "", `{"baseVersion":2}`, nil); c != 404 {
		t.Fatalf("unknown version: %d", c)
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Trend/versions/abc/activate", "", `{"baseVersion":2}`, nil); c != 404 {
		t.Fatalf("a non-numeric version must be a 404, not a server error: %d", c)
	}
	// a new name starts at version 1; bad input is refused
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Fresh/versions", "", `{"prompt":"x"}`, nil); c != 200 || out["version"] != float64(1) {
		t.Fatalf("new: %d %v", c, out)
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Trend/versions", "", `{"prompt":"  ","baseVersion":2}`, nil); c != 400 {
		t.Fatal("empty prompt must be refused")
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/bad;name/versions", "", `{"prompt":"x"}`, nil); c != 400 {
		t.Fatal("bad name must be refused")
	}
	// history is newest first
	if c, out := call(t, "GET", hs.URL+"/api/v1/strategies/Trend", "", "", nil); c != 200 || len(out["versions"].([]any)) != 2 {
		t.Fatalf("history: %d %v", c, out)
	}
	// the list names the active version and the time of the newest version, the console save
	_, out := call(t, "GET", hs.URL+"/api/v1/strategies", "", "", nil)
	trend := out["strategies"].([]any)[1].(map[string]any)
	at, _ := trend["updatedAt"].(string)
	updated, err := time.Parse(time.RFC3339, at)
	if trend["name"] != "Trend" || trend["versions"] != float64(2) || trend["activeVersion"] != float64(1) || err != nil || !updated.After(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("list: %v", trend)
	}
	// assign, and refuse an unknown strategy
	if c, _ := call(t, "PATCH", hs.URL+"/api/v1/agents/a1", "", `{"strategy":"Fresh"}`, nil); c != 200 {
		t.Fatal(c)
	}
	if c, _ := call(t, "PATCH", hs.URL+"/api/v1/agents/a1", "", `{"strategy":"Nope"}`, nil); c != 404 {
		t.Fatal("unknown strategy must be refused")
	}
	var got string
	_ = st.DB.QueryRowContext(ctx, `SELECT strategy_name FROM agents WHERE id='a1'`).Scan(&got)
	if got != "Fresh" {
		t.Fatalf("agent strategy %q", got)
	}
}

func TestStrategyVersionKind(t *testing.T) {
	hs, st := setup(t)
	if _, err := st.DB.Exec(`INSERT INTO strategies (name,version,prompt,spec,created_by,created_at,active,archived,dedicated) VALUES
		('Trend',1,'p',NULL,'test','2026-01-01T00:00:00.000000Z',false,false,false),
		('Trend',2,'p','null','test','2026-01-01T00:00:00.000000Z',false,false,false),
		('Trend',3,'p','"text"','test','2026-01-01T00:00:00.000000Z',false,false,false),
		('Trend',4,'p','{}','test','2026-01-01T00:00:00.000000Z',true,false,false)`); err != nil {
		t.Fatal(err)
	}
	c, out := call(t, "GET", hs.URL+"/api/v1/strategies/Trend", "", "", nil)
	if c != 200 {
		t.Fatalf("%d %v", c, out)
	}
	for i, want := range []string{"spec", "prompt-only", "prompt-only", "prompt-only"} { // newest first
		if v := out["versions"].([]any)[i].(map[string]any); v["kind"] != want {
			t.Errorf("version %v: kind %v, want %s", v["version"], v["kind"], want)
		}
	}
}

func TestArchiveIsBlockedWhileAssignedAndReversible(t *testing.T) {
	archiveIsBlockedWhileAssignedAndReversible(t, setup)
}

func archiveIsBlockedWhileAssignedAndReversible(t *testing.T, setup setupFunc) {
	hs, _ := setup(t)
	for _, n := range []string{"Old", "Live"} {
		if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/"+n+"/versions", "", `{"prompt":"x"}`, nil); c != 200 {
			t.Fatal(c)
		}
	}
	if c, _ := call(t, "PATCH", hs.URL+"/api/v1/agents/a1", "", `{"strategy":"Live"}`, nil); c != 200 {
		t.Fatal(c)
	}
	// in use: refused, nothing changes
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Live/archive", "", `{"archived":true,"baseVersion":1}`, nil); c != 409 || out["agents"] != float64(1) {
		t.Fatalf("in use: %d %v", c, out)
	}
	// unused: archived hides it from snapshots, refuses edits and assignment, and shows in the list
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Old/archive", "", `{"archived":true,"baseVersion":1}`, nil); c != 200 {
		t.Fatal(c)
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Old/versions", "", `{"prompt":"y","baseVersion":1}`, nil); c != 409 {
		t.Fatalf("edit of a archived strategy: %d", c)
	}
	if c, _ := call(t, "PATCH", hs.URL+"/api/v1/agents/a1", "", `{"strategy":"Old"}`, nil); c != 404 {
		t.Fatalf("assigning a archived strategy: %d", c)
	}
	// creating an agent applies the same rule: an archived or unknown strategy is refused, a live one is taken
	create := func(strategy string) int {
		c, _ := call(t, "POST", hs.URL+"/api/v1/agents", "", `{"id":"a2","instrument":"WTICO/USD","granularity":"M5","runtime":"mock","strategyName":"`+strategy+`"}`, nil)
		return c
	}
	if c := create("Old"); c != 400 {
		t.Fatalf("creating an agent on a archived strategy: %d", c)
	}
	if c := create("Nope"); c != 400 {
		t.Fatalf("creating an agent on an unknown strategy: %d", c)
	}
	if c := create("Live"); c != 200 {
		t.Fatalf("creating an agent on a live strategy: %d", c)
	}
	_, out := call(t, "GET", hs.URL+"/api/v1/strategies", "", "", nil)
	list := map[string]map[string]any{}
	for _, s := range out["strategies"].([]any) {
		m := s.(map[string]any)
		list[m["name"].(string)] = m
	}
	old, live := list["Old"], list["Live"]
	if old["archived"] != true || old["activeVersion"] != nil || live["archived"] != false || live["activeVersion"] != float64(1) ||
		live["versions"] != float64(1) || live["agents"] != float64(2) {
		t.Fatalf("list: %v", out["strategies"])
	}
	at, _ := live["updatedAt"].(string)
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		t.Fatalf("updatedAt must be RFC 3339: %v", live)
	}
	// restore
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Old/archive", "", `{"archived":false,"baseVersion":1}`, nil); c != 200 {
		t.Fatal(c)
	}
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Old/versions", "", `{"prompt":"y","baseVersion":1}`, nil); c != 200 {
		t.Fatalf("edit after restore: %d", c)
	}
}

func TestAnEnabledBotKeepsItsStrategyInUse(t *testing.T) {
	hs, st := setup(t)
	for _, n := range []string{"traded", "single", "off", "free"} {
		if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/"+n+"/versions", "", `{"prompt":"x"}`, nil); c != 200 {
			t.Fatal(c)
		}
	}
	enable := func(on bool) {
		t.Helper()
		if _, _, err := settings.Write(t.Context(), st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,BCO/USD|M5,XAG/USD|M5,XAU/USD|M5", "bot": map[string]any{"bots": map[string]any{
			"WTICO/USD|M5": map[string]any{"enabled": on, "strategyName": "traded"},
			"BCO/USD|M5":   map[string]any{"enabled": on, "strategyName": "traded"},
			"XAG/USD|M5":   map[string]any{"enabled": on, "strategyName": "single"},
			"XAU/USD|M5":   map[string]any{"enabled": false, "strategyName": "off"}}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	rename := func(from, to string) {
		t.Helper()
		if _, err := st.DB.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	archive := func(name string, archived bool) (int, string) {
		c, out := call(t, "POST", hs.URL+"/api/v1/strategies/"+name+"/archive", "", fmt.Sprintf(`{"archived":%t,"baseVersion":1}`, archived), nil)
		msg, _ := out["error"].(string)
		return c, msg
	}
	expect := func(name string, bots float64, archived bool) {
		t.Helper()
		_, out := call(t, "GET", hs.URL+"/api/v1/strategies", "", "", nil)
		list, _ := out["strategies"].([]any)
		for _, s := range list {
			if m := s.(map[string]any); m["name"] == name {
				if m["bots"] != bots || m["agents"] != 0.0 || m["archived"] != archived {
					t.Errorf("%v, want bots %v, agents 0, archived %v", m, bots, archived)
				}
				return
			}
		}
		t.Errorf("no %s in %v", name, out)
	}

	enable(true)
	expect("traded", 2, false)
	expect("single", 1, false)
	expect("off", 0, false)
	expect("free", 0, false)
	c, msg := archive("traded", true)
	if c != 409 {
		t.Errorf("archive of a traded strategy: %d %s", c, msg)
	}
	for _, want := range []string{": BCO/USD M5, WTICO/USD M5;", "switch each bot off in the Paper bots card in Settings or with PATCH /api/v1/settings", "give it another strategy with PATCH /api/v1/settings"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q does not name %q", msg, want)
		}
	}
	expect("traded", 2, false)

	rename("settings", "away")
	if c, out := call(t, "GET", hs.URL+"/api/v1/strategies", "", "", nil); c != 500 || out["strategies"] != nil {
		t.Errorf("list without the settings: %d %v", c, out)
	}
	if c, msg := archive("free", true); c != 500 {
		t.Errorf("archive without the settings: %d %s", c, msg)
	}
	rename("away", "settings")
	expect("free", 0, false)

	enable(false)
	expect("traded", 0, false)
	if c, msg := archive("traded", true); c != 200 {
		t.Errorf("archive after the bot is off: %d %s", c, msg)
	}
	enable(true)
	expect("traded", 2, true)
	if c, msg := archive("traded", false); c != 200 {
		t.Errorf("restore while the bot is on: %d %s", c, msg)
	}
	expect("traded", 2, false)
}

func TestGrillGroundsTheModelInTheTradeRecordAndRefusesBadInput(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	ctx := context.Background()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO trades (source_key,position_id,instrument,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason,strategy_name)
		VALUES ('g1',1,'WTICO/USD','long',100,1,1,'2026-01-01T00:00:00.000000Z',2,'2026-01-01T01:00:00.000000Z',20,5,'target','Trend'),
		('g2',2,'WTICO/USD','long',100,1,1,'2026-01-01T00:00:00.000000Z',1,'2026-01-01T02:00:00.000000Z',20,-2.004,'stop','Trend')`); err != nil {
		t.Fatal(err)
	}
	var seen []map[string]any
	var site string
	srv := New(Config{WorkerToken: "w", IngestToken: "i", Complete: func(ctx context.Context, m []map[string]any) (string, error) {
		seen = m
		site, _ = runtime.CallFrom(ctx)
		return "Which timeframe confirms the flip?", nil
	}}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	c, out := call(t, "POST", hs.URL+"/api/v1/strategies/grill", "", `{"name":"Trend","mode":"refine","draft":"Enter on flips.","messages":[{"role":"user","content":"Start"}]}`, nil)
	if c != 200 || out["reply"] != "Which timeframe confirms the flip?" || site != "coach" {
		t.Fatalf("%d %v, call site %q", c, out, site)
	}
	// a model error answers 502 naming only the reason
	capped := httptest.NewServer(New(Config{WorkerToken: "w", IngestToken: "i", Complete: func(context.Context, []map[string]any) (string, error) {
		return "", &runtime.ModelError{Provider: "http://provider.test/v1/chat/completions", Reason: runtime.ReasonCapReached}
	}}, st, slog.New(slog.DiscardHandler)).Handler())
	c, out = call(t, "POST", capped.URL+"/api/v1/strategies/grill", "", `{"name":"Trend","messages":[{"role":"user","content":"x"}]}`, nil)
	capped.Close()
	if c != 502 || out["error"] != "the model call failed: cap_reached" {
		t.Fatalf("cap reached: %d %v", c, out)
	}
	ctxMsg := seen[1]["content"].(string)
	if !strings.Contains(ctxMsg, "2 closed trades, 1 wins, net 3.00") || !strings.Contains(ctxMsg, "Enter on flips.") ||
		!strings.Contains(ctxMsg, "- WTICO/USD long stop: 1 trades, -2.00\n") || !strings.Contains(ctxMsg, "- WTICO/USD long target: 1 trades, 5.00\n") {
		t.Fatalf("context lacks the record or the draft: %s", ctxMsg)
	}
	for _, bad := range []string{
		`{"name":"Trend","messages":[]}`,
		`{"name":"Trend","messages":[{"role":"assistant","content":"hi"}]}`,
		`{"name":"Trend","messages":[{"role":"system","content":"x"}]}`,
	} {
		if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/grill", "", bad, nil); c != 400 {
			t.Fatalf("%s: %d", bad, c)
		}
	}
	// a strategy without trades must not invite the model to cite results
	call(t, "POST", hs.URL+"/api/v1/strategies/grill", "", `{"name":"Fresh","mode":"create","messages":[{"role":"user","content":"Start"}]}`, nil)
	if !strings.Contains(seen[1]["content"].(string), "Do not cite results") {
		t.Fatal("no-record note missing")
	}
	// without a configured model the endpoint says so, for a nil Complete and an unconfigured gateway
	for _, complete := range []func(context.Context, []map[string]any) (string, error){nil, unconfigured()} {
		off := httptest.NewServer(New(Config{WorkerToken: "w", IngestToken: "i", Complete: complete}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		c, out := call(t, "POST", off.URL+"/api/v1/strategies/grill", "", `{"messages":[{"role":"user","content":"x"}]}`, nil)
		off.Close()
		if c != 503 || !strings.Contains(out["error"].(string), "no model is configured") {
			t.Fatalf("no model: %d %v", c, out)
		}
	}
	// a brand new strategy keeps the scope it was created with
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Scoped/versions", "", `{"prompt":"x","instrument":"XAG/USD","granularity":"H1"}`, nil); c != 200 {
		t.Fatal(c)
	}
	var in, gr string
	if err := st.DB.QueryRowContext(ctx, `SELECT instrument, granularity FROM strategies WHERE name='Scoped'`).Scan(&in, &gr); err != nil || in != "XAG/USD" || gr != "H1" {
		t.Fatalf("scope %q %q %v", in, gr, err)
	}
}

func TestAgentRuntimeMustBeKnown(t *testing.T) {
	hs, st := setup(t)
	for _, c := range []struct {
		rt   string
		want int
	}{{"mock", 200}, {"llm", 200}, {"pi", 400}, {"", 400}, {"claude-code", 200}} {
		body := `{"id":"r1","instrument":"WTICO/USD","granularity":"M5","runtime":"` + c.rt + `"}`
		if code, out := call(t, "POST", hs.URL+"/api/v1/agents", "", body, nil); code != c.want {
			t.Fatalf("runtime %q: %d %v, want %d", c.rt, code, out, c.want)
		}
	}
	var stored string
	if err := st.DB.QueryRowContext(context.Background(), `SELECT runtime FROM agents WHERE id='r1'`).Scan(&stored); err != nil || stored != "claude-code" {
		t.Fatalf("stored runtime %q %v", stored, err)
	}
}

func TestAgentBudgetsOutsideTheirBoundsAreRefused(t *testing.T) {
	hs, st := setup(t)
	agent := func(budgets string) string {
		return `{"id":"b1","instrument":"WTICO/USD","granularity":"M5","runtime":"mock","budgets":` + budgets + `}`
	}
	// a deadline past int4 would break the reaper's cast for every agent; an attempt count past it breaks ingest
	for _, b := range []string{`{"deadlineSeconds":3000000000}`, `{"maxAttempts":2147483648}`, `{"leaseSeconds":-1}`, `{"maxToolCalls":1000}`} {
		if c, out := call(t, "POST", hs.URL+"/api/v1/agents", "", agent(b), nil); c != 400 || !strings.Contains(out["error"].(string), "budget") {
			t.Fatalf("%s: %d %v", b, c, out)
		}
	}
	if c, out := call(t, "POST", hs.URL+"/api/v1/agents", "", agent(`{"deadlineSeconds":3600,"maxAttempts":2}`), nil); c != 200 {
		t.Fatalf("in-range budgets: %d %v", c, out)
	}
	var deadline int
	if err := st.DB.QueryRowContext(context.Background(), `SELECT budgets->>'deadlineSeconds' FROM agents WHERE id='b1'`).Scan(&deadline); err != nil || deadline != 3600 {
		t.Fatalf("stored deadline %d %v", deadline, err)
	}
}

func TestGrillAcceptsATrimmedWindowAndLongCoachRepliesAsHistory(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	var seen []map[string]any
	srv := New(Config{WorkerToken: "w", IngestToken: "i", Complete: func(_ context.Context, m []map[string]any) (string, error) {
		seen = m
		return "next", nil
	}}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	// a full revised prompt fits the coach reply, so the reply fed back as history is larger than it
	longReply := `{"prompt":"` + strings.Repeat("Enter on flips. ", maxPrompt/16) + `","summary":"rewritten","question":"Anything else?"}`
	// 30 messages cut from an alternating interview start on a coach turn
	var msgs []chatMsg
	for i := 0; i < 30; i++ {
		role, content := "assistant", "coach turn"
		if i%2 == 1 {
			role, content = "user", "answer"
		}
		if i == 2 {
			content = longReply
		}
		msgs = append(msgs, chatMsg{Role: role, Content: content})
	}
	body, _ := json.Marshal(map[string]any{"name": "Trend", "mode": "refine", "draft": "x", "messages": msgs})
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/grill", "", string(body), nil); c != 200 {
		t.Fatalf("%d %v", c, out)
	}
	if seen[2]["role"] != "user" || len(seen) != 2+29 {
		t.Fatalf("history must open on the user turn: %v, %d messages", seen[2]["role"], len(seen))
	}
}

func TestGrillTurnParsingKeepsOneRecommendationAndTolerantOfFences(t *testing.T) {
	raw := "Sure!\n```json\n" + `{"question":"How far should the stop sit?","why":"Losses average larger than wins.",
	 "options":[{"label":"1.0 ATR","recommended":true},{"label":"1.5 ATR","recommended":true},{"label":"","detail":"dropped"},{"label":"2 ATR"}],
	 "recommendation":"Take 1.0 ATR."}` + "\n```"
	tr := parseTurn(raw)
	if tr == nil || tr.Question != "How far should the stop sit?" {
		t.Fatalf("%+v", tr)
	}
	rec := 0
	for _, o := range tr.Options {
		if o.Label == "" {
			t.Fatal("an option without a label must be dropped")
		}
		if o.Recommended {
			rec++
		}
	}
	if len(tr.Options) != 3 || rec != 1 || !tr.Options[0].Recommended {
		t.Fatalf("options %+v", tr.Options)
	}
	for _, bad := range []string{"plain prose", "{not json}", `{"why":"only a why"}`} {
		if parseTurn(bad) != nil {
			t.Fatalf("%q should not parse", bad)
		}
	}
	if p := parseTurn(`{"prompt":"Enter on flips.","summary":"tightened"}`); p == nil || p.Prompt == "" {
		t.Fatal("a prompt-only turn is valid")
	}
}

func TestGrillTurnMarksTheOptionNamedInTheRecommendation(t *testing.T) {
	tr := parseTurn(`{"question":"q","options":[{"label":"A one"},{"label":"B two"}],"recommendation":"Take 'B two' because it is simpler."}`)
	if tr == nil || tr.Options[0].Recommended || !tr.Options[1].Recommended {
		t.Fatalf("%+v", tr)
	}
}

func TestAutoGrillBacktestsFlipsAndNeedsEnoughHistory(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	ctx := context.Background()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	bar := func(i int) string { return db.TS(start.Add(time.Duration(i) * 5 * time.Minute)) }
	// a noisy uptrend: 600 five-minute bars
	for i := 0; i < 600; i++ {
		f := float64(i)
		mid := 100 + f*0.05 + math.Sin(f)*0.5
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO candles VALUES ('T/USD','M5',$1,$2,$3,$4,$5,$6)`,
			bar(i), mid, mid+0.8, mid-0.8, 100+f*0.05+math.Sin(f+1)*0.5, float64(100+(i%7)*10)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 50; i <= 560; i += 6 {
		sig := "sell"
		if i%2 == 0 {
			sig = "buy"
		}
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO signals (instrument,granularity,time,kind,signal) VALUES ('T/USD','M5',$1,'supertrend-flip',$2)`, bar(i), sig); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(Config{WorkerToken: "w", IngestToken: "i", Complete: func(ctx context.Context, m []map[string]any) (string, error) {
		if !strings.Contains(m[1]["content"].(string), "Backtest evidence for T/USD M5") {
			t.Errorf("the coach must receive the evidence: %v", m[1]["content"])
		}
		if site, _ := runtime.CallFrom(ctx); site != "autogrill" {
			t.Errorf("call site %q, want autogrill", site)
		}
		return `{"recommendation":"Keep the baseline.","prompt":"Enter on flips.","summary":"none"}`, nil
	}}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	c, out := call(t, "POST", hs.URL+"/api/v1/strategies/autogrill", "", `{"name":"x","instrument":"T/USD","granularity":"M5","draft":"d"}`, nil)
	if c != 200 {
		t.Fatalf("%d %v", c, out)
	}
	bt := out["backtest"].(map[string]any)
	if bt["tried"] != float64(192) || bt["flips"] != float64(86) || len(bt["caveats"].([]any)) != 3 {
		t.Fatalf("backtest %v", bt)
	}
	if out["turn"].(map[string]any)["prompt"] != "Enter on flips." {
		t.Fatalf("turn %v", out["turn"])
	}
	// no history: refused with the reason, before any model call
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/autogrill", "", `{"instrument":"NOPE","granularity":"M5"}`, nil); c != 422 || !strings.Contains(out["error"].(string), "not enough history") {
		t.Fatalf("%d %v", c, out)
	}
	// without a model the backtest still runs, for a nil Complete and an unconfigured gateway
	for _, complete := range []func(context.Context, []map[string]any) (string, error){nil, unconfigured()} {
		off := httptest.NewServer(New(Config{WorkerToken: "w", IngestToken: "i", Complete: complete}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		c, out := call(t, "POST", off.URL+"/api/v1/strategies/autogrill", "", `{"instrument":"T/USD","granularity":"M5"}`, nil)
		off.Close()
		if c != 200 || out["turn"] != nil || out["coachError"] != nil || out["backtest"] == nil {
			t.Fatalf("no model: %d %v", c, out)
		}
	}
}

func TestPositionsEndpoints(t *testing.T) {
	ts, st := setup(t)
	_ = st
	for _, p := range []string{"/api/v1/positions", "/api/v1/positions?status=open"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %v", p, resp, err)
		}
		resp.Body.Close()
	}
	resp, _ := http.Get(ts.URL + "/api/v1/positions/999999")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown position: got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// A DNS-rebinding page controls its Origin and its Host, so the two matching proves nothing.
// The Host itself must be a name the server serves.
func TestRebindingHostIsRefusedEvenWhenOriginMatches(t *testing.T) {
	hs, _ := setup(t)
	for _, method := range []string{"GET", "POST"} {
		req, _ := http.NewRequest(method, hs.URL+"/api/v1/engine/settings", strings.NewReader(`{"OPENAI_BASE_URL":"https://attacker.example"}`))
		req.Host = "attacker.example:8080"
		req.Header.Set("Origin", "http://attacker.example:8080")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s with a foreign Host must be refused, got %d", method, resp.StatusCode)
		}
	}
	// the console proxy keeps Host on loopback and forwards the page host in X-Forwarded-Host
	for fwd, want := range map[string]int{"attacker.example:3000": http.StatusForbidden, "localhost:3000": 200} {
		req, _ := http.NewRequest("GET", hs.URL+"/api/v1/health", nil)
		req.Host = "127.0.0.1:8080"
		req.Header.Set("X-Forwarded-Host", fwd)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("forwarded host %q: got %d, want %d", fwd, resp.StatusCode, want)
		}
	}
	for _, host := range []string{"localhost:8080", "127.0.0.1:8080", "[::1]:8080"} {
		req, _ := http.NewRequest("GET", hs.URL+"/api/v1/health", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("loopback host %q must pass, got %d", host, resp.StatusCode)
		}
	}
}

func TestAgentScopeMustUseTheEngineShapes(t *testing.T) {
	hs, _ := setup(t)
	agent := func(inst, gran string) string {
		return `{"id":"s1","instrument":"` + inst + `","granularity":"` + gran + `","runtime":"mock"}`
	}
	for _, g := range []string{"M5", "H4", "M10"} {
		if c, out := call(t, "POST", hs.URL+"/api/v1/agents", "", agent("WTICO/USD", g), nil); c != 200 {
			t.Fatalf("%s: %d %v", g, c, out)
		}
	}
	for _, bad := range [][2]string{{"WTICO/USD", "5m"}, {"WTICO/USD", "M"}, {"WTICO/USD", "m5"}, {"WTICO/USD", "D1"}, {"WTICO/USD", "M100"}, {"WTICO/USD", ""}, {"WTI USD", "M5"}, {"W", "M5"}} {
		if c, _ := call(t, "POST", hs.URL+"/api/v1/agents", "", agent(bad[0], bad[1]), nil); c != 400 {
			t.Fatalf("%v must be refused, got %d", bad, c)
		}
	}
	// a new strategy's scope follows the same rules
	if c, _ := call(t, "POST", hs.URL+"/api/v1/strategies/Scoped2/versions", "", `{"prompt":"x","instrument":"XAG/USD","granularity":"5m"}`, nil); c != 400 {
		t.Fatalf("bad strategy scope: %d", c)
	}
}

func TestRunWithAnUnknownSourceIsRefused(t *testing.T) {
	hs, _ := setup(t)
	for _, src := range []string{"dem", "Demo", "live"} {
		if c, _ := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"`+src+`"}`, nil); c != 400 {
			t.Fatalf("%q must be refused, got %d", src, c)
		}
	}
}

func TestAnImportedStrategyWithOneArchivedOldVersionStaysEditable(t *testing.T) {
	anImportedStrategyWithOneArchivedOldVersionStaysEditable(t, setup)
}

func anImportedStrategyWithOneArchivedOldVersionStaysEditable(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	if _, err := st.DB.ExecContext(context.Background(), `INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated) VALUES
		  ('Mixed',1,'old','import','2026-01-01T00:00:00.000000Z',false,true,false), ('Mixed',2,'live','import','2026-01-01T00:00:00.000000Z',true,false,false)`); err != nil {
		t.Fatal(err)
	}
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Mixed/versions", "", `{"prompt":"v3","baseVersion":2}`, nil); c != 200 || out["version"] != float64(3) {
		t.Fatalf("save: %d %v", c, out)
	}
}

func TestAPromptAtTheLimitFitsTheBodyWhateverItsEscaping(t *testing.T) {
	hs, _ := setup(t)
	// control characters are the worst case: JSON writes each one as six bytes
	body := func(n int) string {
		b, _ := json.Marshal(map[string]string{"prompt": "a" + strings.Repeat("\x01", n-2) + "a"})
		return string(b)
	}
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Escaped/versions", "", body(maxPrompt), nil); c != 200 {
		t.Fatalf("at the limit: %d %v", c, out)
	}
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Escaped/versions", "", body(maxPrompt+1), nil); c != 413 {
		t.Fatalf("over the limit must be the prompt message: %d %v", c, out)
	}
	draft, _ := json.Marshal(map[string]string{"instrument": "WTICO/USD", "granularity": "M5", "draft": strings.Repeat("\x01", maxPrompt+1)})
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/autogrill", "", string(draft), nil); c != 400 || out["error"] == nil || !strings.Contains(out["error"].(string), "draft is over") {
		t.Fatalf("an escaped draft over the limit must get the draft message: %d %v", c, out)
	}
}

func TestGrillTurnMarksTheLongestOptionNamedInTheRecommendation(t *testing.T) {
	tr := parseTurn(`{"question":"q","options":[{"label":"2 ATR"},{"label":"1.2 ATR"}],"recommendation":"Take 1.2 ATR."}`)
	if tr == nil || tr.Options[0].Recommended || !tr.Options[1].Recommended {
		t.Fatalf("%+v", tr)
	}
	// two labels of the same length named in the text leave the pick to the trader
	tr = parseTurn(`{"question":"q","options":[{"label":"1 ATR"},{"label":"2 ATR"}],"recommendation":"Between 1 ATR and 2 ATR."}`)
	if tr == nil || tr.Options[0].Recommended || tr.Options[1].Recommended {
		t.Fatalf("%+v", tr)
	}
}

// The launchd console serves on 3737 and its proxy forwards the browser Origin unchanged,
// so a write from it passes only when that exact host:port is allowed.
func TestConsoleOriginOnOtherPortNeedsAnAllowlistEntry(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, c := range []struct {
		origins []string
		want    int
	}{
		{[]string{"localhost:3000", "127.0.0.1:3000"}, http.StatusForbidden},
		{[]string{"localhost:3000", "127.0.0.1:3000", "localhost:3737", "127.0.0.1:3737"}, http.StatusOK},
	} {
		s := &Server{cfg: Config{AllowedOrigins: c.origins}}
		req := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/v1/runs", strings.NewReader(`{}`))
		req.Header.Set("Origin", "http://127.0.0.1:3737")
		rec := httptest.NewRecorder()
		s.originGuard(ok).ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Fatalf("origins %q: got %d, want %d", c.origins, rec.Code, c.want)
		}
	}
}

// The Runs page shows each agent's newest run, so the agent list must carry it.
func TestAgentListCarriesTheNewestRun(t *testing.T) { agentListCarriesTheNewestRun(t, setup) }

func agentListCarriesTheNewestRun(t *testing.T, setup setupFunc) {
	hs, _ := setup(t)
	agents := func() []any {
		c, out := call(t, "GET", hs.URL+"/api/v1/agents", "", "", nil)
		if c != 200 {
			t.Fatalf("got %d", c)
		}
		return out["agents"].([]any)
	}
	if a := agents()[0].(map[string]any); a["lastRunId"] != nil || a["id"] != "a1" {
		t.Fatalf("an agent without runs has no last run: %v", a)
	}
	var newest float64
	for i := 0; i < 2; i++ {
		c, out := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
		if c != 202 {
			t.Fatalf("got %d", c)
		}
		newest = out["runs"].([]any)[0].(map[string]any)["runId"].(float64)
	}
	a := agents()[0].(map[string]any)
	if a["lastRunId"] != newest || a["lastStatus"] != "queued" || a["lastAt"] == nil || a["name"] != "a1" {
		t.Fatalf("newest run %v, agent %v", newest, a)
	}
}

// The imported signal history stops at the import, so the instrument page asks the engine for each timeframe.
func TestInstrumentSignalsKeepUpWithTheEngine(t *testing.T) {
	instrumentSignalsKeepUpWithTheEngine(t, setup)
}

func instrumentSignalsKeepUpWithTheEngine(t *testing.T, setup setupFunc) {
	_, st := setup(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities')`,
		`INSERT INTO candles VALUES ('WTICO/USD','M5','2026-01-01T10:00:00.000000Z',1,2,1,1.5,10), ('WTICO/USD','M1','2026-01-01T10:00:00.000000Z',1,2,1,1.5,10)`,
		`INSERT INTO signals (instrument,granularity,time,kind,signal,verdict) VALUES ('WTICO/USD','M5','2026-01-01T10:00:00.000000Z','supertrend-flip','sell','suppress')`,
	} {
		if _, err := st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	down := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/signals", func(w http.ResponseWriter, r *http.Request) {
		if down {
			http.Error(w, "down", 500)
			return
		}
		switch r.URL.Query().Get("granularity") {
		case "M5": // the first row is the imported one with a newer verdict; the second is new
			io.WriteString(w, `{"signals":[{"granularity":"M5","time":"2026-01-01T10:00:00Z","kind":"supertrend-flip","signal":"sell","verdict":"alert"},{"granularity":"M5","time":"2026-01-01T10:05:00Z","kind":"supertrend-flip","signal":"buy","verdict":"suppress"}]}`)
		case "M1":
			io.WriteString(w, `{"signals":[{"granularity":"M1","time":"2026-01-01T10:07:00Z","kind":"volume-impulse","signal":"sell","verdict":"alert"}]}`)
		default:
			io.WriteString(w, `{"signals":[]}`)
		}
	})
	eng := httptest.NewServer(mux)
	t.Cleanup(eng.Close)
	srv := New(Config{WorkerToken: "w", IngestToken: "i", EngineURL: eng.URL}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	rows := func() []any {
		code, d := call(t, "GET", hs.URL+"/api/v1/instruments/wtico-usd?granularity=M5", "", "", nil)
		if code != 200 {
			t.Fatalf("got %d", code)
		}
		return d["signals"].([]any)
	}
	got := rows()
	if len(got) != 3 {
		t.Fatalf("want the M1 impulse, the new M5 flip and the updated old one: %v", got)
	}
	first, second, third := got[0].(map[string]any), got[1].(map[string]any), got[2].(map[string]any)
	if first["granularity"] != "M1" || first["kind"] != "volume-impulse" || second["time"] != "2026-01-01T10:05:00Z" || third["verdict"] != "alert" {
		t.Fatalf("newest first, and the engine's verdict wins for the same bar: %v", got)
	}
	// with the engine down the imported row still shows, with its imported verdict
	down = true
	time.Sleep(5100 * time.Millisecond) // the engine client caches an answer for 5 seconds
	got = rows()
	if len(got) != 1 || got[0].(map[string]any)["verdict"] != "suppress" {
		t.Fatalf("imported history alone: %v", got)
	}
}

func TestParseTurnRejectsAnOverLongPromptInsteadOfClippingIt(t *testing.T) {
	long := `{"prompt":"` + strings.Repeat("a", maxPrompt+1) + `","summary":"rewritten"}`
	if parseTurn(long) != nil {
		t.Fatal("an over-long prompt must not parse into a clipped turn")
	}
	ok := `{"prompt":"` + strings.Repeat("a", maxPrompt) + `","summary":"rewritten"}`
	if p := parseTurn(ok); p == nil || len(p.Prompt) != maxPrompt {
		t.Fatal("a prompt at the limit must parse whole")
	}
}

// New engine signals reach the browser over the event stream, without the browser asking again.
func TestStreamPushesSignalChangesForTheWatchedInstrumentOnly(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities'), ('XAU/USD','Gold','commodities')`,
		`INSERT INTO candles VALUES ('WTICO/USD','M5','2026-01-01T10:00:00.000000Z',1,2,1,1.5,10), ('XAU/USD','M5','2026-01-01T10:00:00.000000Z',1,2,1,1.5,10)`,
	} {
		if _, err := st.DB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	seedNews(t, st.DB, now, []storedRow{{"WTICO/USD", "gdelt", "gdelt", "Tanker hit", time.Hour, "https://n.example/a", nil, 0}})
	var mu sync.Mutex
	verdict := "suppress"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/signals", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		v := verdict
		mu.Unlock()
		if r.URL.Query().Get("instrument") != "WTICO/USD" {
			io.WriteString(w, `{"signals":[]}`)
			return
		}
		io.WriteString(w, `{"signals":[{"granularity":"M5","time":"2026-01-01T10:00:00Z","kind":"supertrend-flip","signal":"sell","verdict":"`+v+`"}]}`)
	})
	eng := httptest.NewServer(mux)
	t.Cleanup(eng.Close)
	srv := New(Config{WorkerToken: "w", IngestToken: "i", EngineURL: eng.URL}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.hub.every = 100 * time.Millisecond
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	listen := func(instrument string) (<-chan string, context.CancelFunc) {
		c, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(c, "GET", hs.URL+"/api/v1/stream?instrument="+instrument, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		lines := make(chan string, 16)
		go func() {
			defer resp.Body.Close()
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				if strings.HasPrefix(sc.Text(), "event: ") {
					lines <- sc.Text()
				}
			}
		}()
		return lines, cancel
	}
	wti, stopWTI := listen("wtico-usd")
	defer stopWTI()
	gold, stopGold := listen("xau-usd")
	defer stopGold()

	time.Sleep(600 * time.Millisecond) // the first look sets the baseline, so nothing is announced yet
	select {
	case e := <-wti:
		t.Fatalf("no change yet, but got %s", e)
	default:
	}
	mu.Lock()
	verdict = "alert" // the engine's filter finished: the same row now has a new verdict
	mu.Unlock()
	select {
	case e := <-wti:
		if e != "event: signal" {
			t.Fatalf("got %s", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the watching browser was not told about the change")
	}
	// a new stored headline is announced as news, and only to the browser watching that instrument
	seedNews(t, st.DB, now, []storedRow{{"WTICO/USD", "gdelt", "gdelt", "Pipeline restart", time.Minute, "https://n.example/b", nil, 0}})
	select {
	case e := <-wti:
		if e != "event: news" {
			t.Fatalf("got %s", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the watching browser was not told about the new headline")
	}
	select {
	case e := <-gold:
		t.Fatalf("gold has no change, but got %s", e)
	case <-time.After(500 * time.Millisecond):
	}
	// once the last browser leaves, the shared watcher stops asking the engine
	stopWTI()
	stopGold()
	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.hub.mu.Lock()
		running := srv.hub.running
		srv.hub.mu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the watcher kept running with no browsers")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A stream that connects after a higher id starts its cursor above the lower one.
// A lower id stored after that must still be sent.
func TestStreamDeliversALowerIDThatCommitsAfterTheStreamStarted(t *testing.T) {
	hs, st := setup(t)
	_, out := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1","source":"demo"}`, nil)
	runID := int64(out["runs"].([]any)[0].(map[string]any)["runId"].(float64))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	low, high := int64(999), int64(1000)
	insertEvent(t, st, high, runID)
	req, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/stream", nil) // live only: the cursor starts at high
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	insertEvent(t, st, low, runID)
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if l := sc.Text(); strings.HasPrefix(l, "id: ") {
			if got := strings.TrimPrefix(l, "id: "); got != strconv.FormatInt(low, 10) {
				t.Fatalf("the late commit must be the first frame: want %d, got %s", low, got)
			}
			return
		}
	}
	t.Fatal("the late commit was never sent")
}

func TestHealthReportsTheNewestMarkedBackup(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	get := func(dir string) map[string]any {
		t.Helper()
		hs := httptest.NewServer(New(Config{BackupDir: dir}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		defer hs.Close()
		code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
		if code != 200 {
			t.Fatalf("health: %d", code)
		}
		return out["backup"].(map[string]any)
	}
	dir := t.TempDir()
	marked := time.Now().Add(-2 * time.Hour).Format("20060102-150405")
	for _, d := range []string{marked, time.Now().Add(-time.Hour).Format("20060102-150405"), "2099-taxes"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// only the older folder is marked; the newer one is a failed or foreign folder
	if err := os.WriteFile(filepath.Join(dir, marked, ".ms-backup"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b := get(dir)
	at, _ := time.Parse(time.RFC3339, b["newestAt"].(string))
	want, _ := time.ParseInLocation("20060102-150405", marked, time.Local)
	if b["configured"] != true || !at.Equal(want) {
		t.Fatalf("marked folder: %v", b)
	}
	// measured from the parsed folder time, so a DST change inside the last 2 hours does not move it
	if age, exp := b["ageSeconds"].(float64), time.Since(want).Seconds(); age < exp-5 || age > exp+1 {
		t.Fatalf("ageSeconds: %v, want about %v", age, exp)
	}
	empty := t.TempDir()
	if err := os.Mkdir(filepath.Join(empty, marked), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]string{"unmarked folder": empty, "missing target": filepath.Join(dir, "missing")} {
		if b := get(d); b["configured"] != true || b["newestAt"] != nil || b["ageSeconds"] != nil {
			t.Fatalf("%s: %v", name, b)
		}
	}
	if b := get(""); b["configured"] != false || b["newestAt"] != nil {
		t.Fatalf("no target: %v", b)
	}
}

// The counter is process-wide, so the test compares the counts before and after.
func TestHealthCountsEveryEngineRequest(t *testing.T) {
	ctx := t.Context()
	st := queue.NewDB(testutil.DB(t))
	// the newest bar opens in the current minute, so the monitor feed is fresh and holds nothing back
	bars := make([]marketdata.Candle, 130)
	newest := time.Now().UTC().Truncate(time.Minute)
	for i := range bars {
		bars[i] = marketdata.Candle{Time: newest.Add(-time.Duration(len(bars)-1-i) * time.Minute), Open: 70, High: 71, Low: 69, Close: 70, Volume: 10, Complete: true}
	}
	if _, err := marketdata.Upsert(ctx, st.DB, "WTICO/USD", "M1", bars); err != nil {
		t.Fatal(err)
	}
	eng := fakeEngine(t)
	const dead = "http://127.0.0.1:1" // refuses every connection
	start := func(engine string) string {
		hs := httptest.NewServer(New(Config{EngineURL: engine}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		t.Cleanup(hs.Close)
		return hs.URL
	}
	up, down, unset := start(eng.URL), start(dead), start("")
	read := func(base string) map[string]any {
		t.Helper()
		code, out := call(t, "GET", base+"/api/v1/health", "", "", nil)
		counts, ok := out["engine"].(map[string]any)["requests"].(map[string]any)
		if code != 200 || !ok {
			t.Fatalf("health: %d %v", code, out["engine"])
		}
		return counts
	}
	send := func(want int, method, target, body string) map[string]any {
		t.Helper()
		code, out := call(t, method, target, "", body, map[string]string{"X-Test": "secret-header"})
		if code != want {
			t.Fatalf("%s %s: got %d, want %d: %v", method, target, code, want, out)
		}
		return out
	}

	before := read(unset)
	var out any
	if err := tools.NewEngine(eng.URL).Get(ctx, "/api/indicators", url.Values{"instrument": {"secret-query"}}, &out); err != nil {
		t.Fatal(err)
	}
	if err := tools.NewEngine(dead).Get(ctx, "/api/decision-context", nil, &out); err == nil {
		t.Fatal("the dead engine answered")
	}
	send(200, "GET", up+"/api/v1/engine/signals?instrument=secret-query", "")
	send(502, "GET", down+"/api/v1/engine/signals", "")
	// the watcher guard reads the engine settings before the proxy forwards the save
	send(200, "POST", up+"/api/v1/engine/settings", `{"watchers":"SECRET/BODY|M5"}`)
	if got := send(409, "POST", down+"/api/v1/engine/settings", `{"watchers":""}`); got["error"] != "The alert list was not changed: the engine settings could not be read." {
		t.Fatalf("guard message: %v", got)
	}
	// refused before any request is sent
	send(404, "GET", up+"/api/v1/engine/health", "")
	send(403, "POST", up+"/api/v1/engine/settings", `{"bot":{}}`)
	send(502, "GET", unset+"/api/v1/engine/signals", "")
	if _, err := (monitor.EngineFeed{Eng: tools.NewEngine(eng.URL), DB: st.DB}).Market(ctx, "WTICO/USD", "M1"); err != nil {
		t.Fatal(err)
	}

	got := map[string]float64{}
	for route, n := range read(up) { // this read asks the engine for its health and counts that request
		was, _ := before[route].(float64)
		if d := n.(float64) - was; d != 0 {
			got[route] = d
		}
	}
	want := map[string]float64{"GET /api/indicators": 1, "GET /api/decision-context": 1, "GET /api/signals": 2,
		"GET /api/settings": 2, "POST /api/settings": 1, "GET /api/portfolio": 1, "GET /api/health": 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("engine requests:\n got %v\nwant %v", got, want)
	}
}

func TestHealthReportsTheBuild(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	// port 1 refuses the engine probe, so the health answer is degraded and must still be 200 and ok
	hs := httptest.NewServer(New(Config{EngineURL: "http://127.0.0.1:1"}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer hs.Close()
	code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
	if code != 200 || out["ok"] != true {
		t.Fatalf("health: %d %v", code, out["ok"])
	}
	if d, _ := out["degraded"].([]any); len(d) == 0 || d[0].(map[string]any)["name"] != "engine_unreachable" {
		t.Fatalf("degraded: %v", out["degraded"])
	}
	capReached := func(out map[string]any) bool {
		d, _ := out["degraded"].([]any)
		for _, c := range d {
			if c.(map[string]any)["name"] == "model_cap_reached" {
				return true
			}
		}
		return false
	}
	if capReached(out) {
		t.Fatalf("no spend yet: %v", out["degraded"])
	}
	// 1M output tokens of gpt-5.4-mini cost $4.50; a second call passes the $5 default cap
	for range 2 {
		if err := spend.Record(context.Background(), st.DB, spend.Call{CallSite: "agent", Model: "gpt-5.4-mini", CompletionTokens: 1_000_000}); err != nil {
			t.Fatal(err)
		}
	}
	if _, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil); !capReached(out) {
		t.Fatalf("at the cap: %v", out["degraded"])
	}
	// a test binary carries no VCS stamp
	b := out["build"].(map[string]any)
	if at, err := time.Parse(time.RFC3339, b["builtAt"].(string)); b["commit"] != "unknown" || b["dirty"] != false || err != nil || time.Since(at) < 0 {
		t.Fatalf("build: %v", b)
	}
}

func TestHealthReportsSpendAndMonitorLag(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	get := func(lp *monitor.LastPass) map[string]any {
		t.Helper()
		hs := httptest.NewServer(New(Config{MonitorLastPass: lp}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		defer hs.Close()
		code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
		if code != 200 {
			t.Fatalf("health: %d", code)
		}
		return out
	}
	// 1M output tokens of gpt-5.4-mini cost $4.50 each; the default cap is $5
	for range 2 {
		if err := spend.Record(context.Background(), st.DB, spend.Call{CallSite: "agent", Model: "gpt-5.4-mini", CompletionTokens: 1_000_000}); err != nil {
			t.Fatal(err)
		}
	}
	out := get(nil)
	if s := out["spend"].(map[string]any); s["todayUsd"].(float64) < 8.999 || s["todayUsd"].(float64) > 9.001 || s["capUsd"] != 5.0 {
		t.Fatalf("spend: %v", s)
	}
	stats := out["stats"].(map[string]any)
	leases, _ := stats["leases"].(map[string]any)
	for _, k := range []string{"running", "expiringSoon", "expired"} {
		if _, ok := leases[k]; !ok {
			t.Fatalf("stats.leases.%s missing: %v", k, stats)
		}
	}
	for _, k := range []string{"oldestQueuedSeconds", "cancelRequested", "lateEvents24h"} {
		if _, ok := stats[k]; !ok {
			t.Fatalf("stats.%s missing: %v", k, stats)
		}
	}
	if m := out["monitor"].(map[string]any); m["intervalSeconds"] != 15.0 || m["lastPassAgeSeconds"] != nil {
		t.Fatalf("no monitor: %v", m)
	}
	lp := &monitor.LastPass{}
	lp.Mark(time.Now().Add(-40 * time.Second))
	if age := get(lp)["monitor"].(map[string]any)["lastPassAgeSeconds"].(float64); age < 40 || age > 45 {
		t.Fatalf("a missed pass must show its age: %v", age)
	}
}

func TestHealthReportsAnOverdueMonitor(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	overdue := []any{map[string]any{"name": "monitor_overdue", "detail": "the position monitor has not judged every open position for over 2 minutes; stops and targets may be missed"}}
	check := func(name string, lp *monitor.LastPass, up time.Duration, wantAge bool, want []any) {
		t.Helper()
		srv := New(Config{MonitorLastPass: lp}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		srv.boot = time.Now().Add(-up)
		hs := httptest.NewServer(srv.Handler())
		defer hs.Close()
		code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
		if code != 200 || !reflect.DeepEqual(out["degraded"], want) {
			t.Fatalf("%s: health %d degraded %v, want %v", name, code, out["degraded"], want)
		}
		if age := out["monitor"].(map[string]any)["lastPassAgeSeconds"]; (age != nil) != wantAge {
			t.Fatalf("%s: lastPassAgeSeconds %v", name, age)
		}
	}
	check("no monitor", nil, time.Hour, false, []any{})
	lp := &monitor.LastPass{}
	check("no clean pass right after the start", lp, 0, false, []any{})
	check("no clean pass long after the start", lp, 3*time.Minute, false, overdue)
	lp.Mark(time.Now().Add(-3 * time.Minute))
	check("old clean pass", lp, time.Hour, true, overdue)
	lp.Mark(time.Now())
	check("fresh clean pass", lp, time.Hour, true, []any{})
}

func TestHealthReportsAFailingCandleKeeper(t *testing.T) {
	feed := &marketdata.FeedHealth{}
	feed.Store(marketdata.FeedSnapshot{At: time.Now(), Failing: []string{"WTICO_USD|M5"}})
	hs := httptest.NewServer(New(Config{FeedHealth: feed}, queue.NewDB(testutil.DB(t)), slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer hs.Close()
	code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
	want := []any{map[string]any{"name": "feed_unreachable", "detail": "the candle keeper could not fetch or store WTICO_USD|M5"}}
	if code != 200 || !reflect.DeepEqual(out["degraded"], want) {
		t.Fatalf("health %d degraded %v, want %v", code, out["degraded"], want)
	}
}

func TestHealthReportsAFailingAlertFilterOnlyWhileGoOwnsAlerts(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	hs := httptest.NewServer(New(Config{}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer hs.Close()
	owner := func(v string) {
		t.Helper()
		if _, _, err := settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): v}, nil); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now().Add(-time.Hour)
	flip := func(bar int, verdict, reason string) {
		t.Helper()
		if _, err := st.DB.ExecContext(ctx, `INSERT INTO signals (instrument,granularity,time,kind,signal,verdict,reason) VALUES ('WTICO/USD','M5',$1,'supertrend-flip','sell',$2,$3)`,
			db.TS(start.Add(time.Duration(bar)*5*time.Minute)), verdict, reason); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, want []any) {
		t.Helper()
		code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
		if code != 200 || out["ok"] != true || out["stats"] == nil || out["spend"] == nil || !reflect.DeepEqual(out["degraded"], want) {
			t.Fatalf("%s: health %d %v, want degraded %v", name, code, out, want)
		}
	}
	failing := []any{map[string]any{"name": "filter_failing", "detail": "the alert filter got no usable model answer for the newest flips; alerts go out unfiltered"}}
	owner("go")
	flip(0, "alert", "filter error: openai HTTP 401")
	flip(1, "alert", "filter error: openai HTTP 401")
	check("two failed close times", []any{})
	flip(2, "alert", "filter error: openai HTTP 401")
	check("three failed close times", failing)
	owner("node")
	check("node owns the alerts", []any{})
	owner("go")
	check("go owns the alerts again", failing)
	flip(3, "suppress", "chop")
	check("a newer verdict", []any{})
	if _, err := st.DB.ExecContext(ctx, `ALTER TABLE signals RENAME COLUMN reason TO gone`); err != nil {
		t.Fatal(err)
	}
	if _, err := alert.FilterFailing(ctx, st.DB, time.Now()); err == nil {
		t.Fatal("the signals read must fail")
	}
	check("a failed signals read", []any{})
}

func TestHealthReportsAFailingCycleHookOnlyWhileCyclesRun(t *testing.T) {
	ctx := context.Background()
	st := queue.NewDB(testutil.DB(t))
	if _, _, err := settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO_USD|M1"}, nil); err != nil {
		t.Fatal(err)
	}
	fail := scheduler.Hook{Name: "fail", Run: func(context.Context, scheduler.Cycle) error { return errors.New("boom") }}
	r := &scheduler.Runner{DB: st.DB, Hooks: []scheduler.Hook{fail}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := r.Tick(ctx, time.Now()); err != nil { // every minute is in phase for a 1 minute cadence
		t.Fatal(err)
	}
	r.Wait()
	cycleNames := func(cycles bool) []string {
		t.Helper()
		hs := httptest.NewServer(New(Config{Cycles: cycles}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
		defer hs.Close()
		code, out := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
		if code != 200 {
			t.Fatalf("health: %d", code)
		}
		var names []string
		for _, c := range out["degraded"].([]any) {
			if c := c.(map[string]any); strings.HasPrefix(c["name"].(string), "cycle_") {
				names = append(names, c["name"].(string)+": "+c["detail"].(string))
			}
		}
		return names
	}
	if got, want := cycleNames(true), []string{"cycle_hook_error: M1: a cycle hook failed (fail)"}; !slices.Equal(got, want) {
		t.Fatalf("cycles run: %v, want %v", got, want)
	}
	if got := cycleNames(false); len(got) != 0 {
		t.Fatalf("no cycles run: %v, want no cycle condition", got)
	}
}

func TestBuildFieldsReadTheVCSStamp(t *testing.T) {
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	got := buildFields(&debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "true"}}}, &at)
	if got["commit"] != "abc123" || got["dirty"] != true || got["builtAt"] != &at {
		t.Fatalf("stamped: %v", got)
	}
	if got := buildFields(nil, nil); got["commit"] != "unknown" || got["builtAt"] != (*time.Time)(nil) {
		t.Fatalf("no build info: %v", got)
	}
}

func TestStrategyWritesCheckTheBaseVersion(t *testing.T) {
	strategyWritesCheckTheBaseVersion(t, setup)
}

func strategyWritesCheckTheBaseVersion(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	ctx := context.Background()
	u := hs.URL + "/api/v1/strategies/Trend"
	rows := func() int {
		var n int
		if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM strategies WHERE name='Trend'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// a new strategy needs no base version
	if c, out := call(t, "POST", u+"/versions", "", `{"prompt":"v1"}`, nil); c != 200 || out["version"] != float64(1) {
		t.Fatalf("create: %d %v", c, out)
	}
	// two tabs loaded v1: the first save wins, the second conflicts and stores nothing
	if c, out := call(t, "POST", u+"/versions", "", `{"prompt":"tab a","baseVersion":1}`, nil); c != 200 || out["version"] != float64(2) {
		t.Fatalf("fresh save: %d %v", c, out)
	}
	if c, out := call(t, "POST", u+"/versions", "", `{"prompt":"tab b","baseVersion":1}`, nil); c != 409 || out["code"] != "stale_base_version" || out["currentVersion"] != float64(2) || out["hint"] == nil {
		t.Fatalf("stale save: %d %v", c, out)
	}
	if n := rows(); n != 2 {
		t.Fatalf("a stale save stored a row: %d", n)
	}
	// baseVersion 0 is the current base only while the name has no rows
	if c, out := call(t, "POST", u+"/versions", "", `{"prompt":"x","baseVersion":0}`, nil); c != 409 || out["code"] != "stale_base_version" {
		t.Fatalf("base 0 on an existing name: %d %v", c, out)
	}
	// a missing base on an existing strategy is refused on every write route, an empty body included
	for _, w := range [][2]string{{"/versions", `{"prompt":"x"}`}, {"/versions/1/activate", `{}`}, {"/archive", `{"archived":true}`}, {"/versions/1/activate", ``}, {"/archive", ``}} {
		if c, out := call(t, "POST", u+w[0], "", w[1], nil); c != 400 || out["code"] != "base_version_required" {
			t.Fatalf("%s without base: %d %v", w[0], c, out)
		}
	}
	// activate and archive conflict on a stale base and change nothing
	if c, out := call(t, "POST", u+"/versions/1/activate", "", `{"baseVersion":1}`, nil); c != 409 || out["currentVersion"] != float64(2) {
		t.Fatalf("stale activate: %d %v", c, out)
	}
	if c, out := call(t, "POST", u+"/archive", "", `{"archived":true,"baseVersion":1}`, nil); c != 409 || out["code"] != "stale_base_version" {
		t.Fatalf("stale archive: %d %v", c, out)
	}
	var active, archived int
	if err := st.DB.QueryRowContext(ctx, `SELECT max(version) FILTER (WHERE active), count(*) FILTER (WHERE archived) FROM strategies WHERE name='Trend'`).Scan(&active, &archived); err != nil || active != 2 || archived != 0 {
		t.Fatalf("a stale write changed state: active=%d archived=%v err=%v", active, archived, err)
	}
	// on the current base they succeed and return the current version
	if c, out := call(t, "POST", u+"/versions/1/activate", "", `{"baseVersion":2}`, nil); c != 200 || out["version"] != float64(2) {
		t.Fatalf("activate: %d %v", c, out)
	}
	if c, out := call(t, "POST", u+"/archive", "", `{"archived":true,"baseVersion":2}`, nil); c != 200 || out["version"] != float64(2) {
		t.Fatalf("archive: %d %v", c, out)
	}
	if c, out := call(t, "POST", u+"/archive", "", `{"archived":false,"baseVersion":2}`, nil); c != 200 {
		t.Fatalf("restore: %d %v", c, out)
	}
	// baseVersion 0 on a name with no rows creates it
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Zero/versions", "", `{"prompt":"x","baseVersion":0}`, nil); c != 200 || out["version"] != float64(1) {
		t.Fatalf("base 0 on a new name: %d %v", c, out)
	}
	// a base on a name with no rows conflicts instead of creating it
	if c, out := call(t, "POST", hs.URL+"/api/v1/strategies/Ghost/versions", "", `{"prompt":"x","baseVersion":3}`, nil); c != 409 || out["currentVersion"] != float64(0) {
		t.Fatalf("base on a new name: %d %v", c, out)
	}
}

// sameJSON reports whether a and b hold the same JSON value, whatever their key order and spacing.
func sameJSON(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

func TestStrategySaveValidatesTheSpec(t *testing.T) { strategySaveValidatesTheSpec(t, setup) }

func strategySaveValidatesTheSpec(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	ctx := context.Background()
	// specs lists the stored spec of every Trend version, oldest first
	specs := func() []string {
		t.Helper()
		rows, err := st.DB.QueryContext(ctx, `SELECT spec FROM strategies WHERE name='Trend' ORDER BY version`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	u := hs.URL + "/api/v1/strategies/Trend/versions"
	spec := `{"schema_version":1,"entry":{"minAxesAligned":2},"exit":{"stopAtr":1.5}}`
	// an unknown field is refused with its path and nothing is stored
	if c, out := call(t, "POST", u, "", `{"prompt":"v1","spec":{"schema_version":1,"entry":{"minAxesAligned":2},"exit":{"stopAtr":1,"stopATR":2}}}`, nil); c != 400 || !strings.Contains(out["error"].(string), "spec.exit.stopATR: unknown field") {
		t.Fatalf("unknown field: %d %v", c, out)
	}
	if n := len(specs()); n != 0 {
		t.Fatalf("a refused spec stored a row: %d", n)
	}
	// a valid spec is stored, and a save without a spec carries the previous one over
	if c, out := call(t, "POST", u, "", `{"prompt":"v1","spec":`+spec+`}`, nil); c != 200 {
		t.Fatalf("valid spec: %d %v", c, out)
	}
	if c, out := call(t, "POST", u, "", `{"prompt":"v2","baseVersion":1}`, nil); c != 200 {
		t.Fatalf("save without spec: %d %v", c, out)
	}
	// an explicit "spec": null is an absent spec: the previous spec carries over
	if c, out := call(t, "POST", u, "", `{"prompt":"v3","baseVersion":2,"spec":null}`, nil); c != 200 {
		t.Fatalf("save with spec null: %d %v", c, out)
	}
	if got := specs(); len(got) != 3 || !sameJSON(got[0], spec) || !sameJSON(got[1], spec) || !sameJSON(got[2], spec) {
		t.Fatalf("stored specs: %v", got)
	}
	// a NUL in a spec string answers 400 naming the field, not a 500 from the jsonb cast
	if c, out := call(t, "POST", u, "", `{"prompt":"v4","baseVersion":3,"spec":{"schema_version":1,"entry":{"minAxesAligned":1,"require":{"impulse":"\u0000"}},"exit":{"stopAtr":1}}}`, nil); c != 400 || !strings.Contains(out["error"].(string), "spec.entry.require.impulse: a NUL character") {
		t.Fatalf("NUL in spec: %d %v", c, out)
	}
	// a duplicate key whose first value is a lone surrogate validates on the last value; the route
	// stores the validated value, so the jsonb cast never sees the surrogate and the save is no 500
	dup := `{"schema_version":1,"entry":{"minAxesAligned":1},"exit":{"stopAtr":"\ud800","stopAtr":1}}`
	if c, out := call(t, "POST", u, "", `{"prompt":"v4","baseVersion":3,"spec":`+dup+`}`, nil); c != 200 {
		t.Fatalf("duplicate key with a lone surrogate: %d %v", c, out)
	}
	if got := specs(); len(got) != 4 || !sameJSON(got[3], `{"schema_version":1,"entry":{"minAxesAligned":1},"exit":{"stopAtr":1}}`) {
		t.Fatalf("stored spec is not the validated value: %v", got)
	}
}

func TestSimultaneousSavesOnOneBaseGiveOneSuccessAndOneConflict(t *testing.T) {
	simultaneousSavesOnOneBaseGiveOneSuccessAndOneConflict(t, setup)
}

func simultaneousSavesOnOneBaseGiveOneSuccessAndOneConflict(t *testing.T, setup setupFunc) {
	hs, st := setup(t)
	u := hs.URL + "/api/v1/strategies/Race/versions"
	if c, _ := call(t, "POST", u, "", `{"prompt":"v1"}`, nil); c != 200 {
		t.Fatal(c)
	}
	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for _, p := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// plain http.Post: t.Fatal inside call must not run off the test goroutine
			resp, err := http.Post(u, "application/json", strings.NewReader(`{"prompt":"`+p+`","baseVersion":1}`))
			if err != nil {
				codes <- 0
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[200] != 1 || got[409] != 1 {
		t.Fatalf("want one 200 and one 409, got %v", got)
	}
	var n int
	if err := st.DB.QueryRowContext(context.Background(), `SELECT count(*) FROM strategies WHERE name='Race'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows %d %v", n, err)
	}
}

func TestAgentLeaseOutsideFiveToSixHundredIsRefused(t *testing.T) {
	hs, _ := setup(t)
	for _, lease := range []string{"4", "601"} {
		body := `{"id":"l1","instrument":"WTICO/USD","granularity":"M5","runtime":"mock","budgets":{"leaseSeconds":` + lease + `}}`
		if c, out := call(t, "POST", hs.URL+"/api/v1/agents", "", body, nil); c != 400 || !strings.Contains(out["error"].(string), "between 5 and 600") {
			t.Fatalf("leaseSeconds %s: %d %v", lease, c, out)
		}
	}
}

// postEvent sends one WTICO/USD M5 flip with the given producer payload to the engine ingest route.
func postEvent(t *testing.T, hs *httptest.Server, key, payload string) (int, map[string]any) {
	t.Helper()
	return call(t, "POST", hs.URL+"/api/v1/events", "i", `{"idempotencyKey":"`+key+`","instrument":"WTICO/USD","granularity":"M5","event":"flip","payload":`+payload+`}`, nil)
}

// storedPayload is the stored snapshot payload of key, as text.
func storedPayload(t *testing.T, st *queue.Store, key string) string {
	t.Helper()
	var raw string
	if err := st.DB.QueryRowContext(context.Background(), `SELECT payload FROM snapshots WHERE idem_key=$1`, key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodedPayload(t *testing.T, st *queue.Store, key string) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(storedPayload(t, st, key)), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// firstRunID is the run id of the only run in an ingest answer, or 0.
func firstRunID(out map[string]any) float64 {
	runs, _ := out["runs"].([]any)
	if len(runs) != 1 {
		return 0
	}
	id, _ := runs[0].(map[string]any)["runId"].(float64)
	return id
}

func TestEngineIngestRejectsUndecodableObjectsOnly(t *testing.T) {
	hs, st := setup(t)
	code, _ := postEvent(t, hs, "overflow", `  {"asOf":"2020-01-01T00:00:00Z","late":false,"lagMs":7,"close":1e999}`)
	var writes int
	err := st.DB.QueryRow(`SELECT (SELECT count(*) FROM snapshots) + (SELECT count(*) FROM runs)`).Scan(&writes)
	if code != 400 || err != nil || writes != 0 {
		t.Fatalf("overflow: status %d, writes %d, error %v", code, writes, err)
	}
	for _, raw := range []string{"null", "[1]", "42"} {
		if code, _ := postEvent(t, hs, raw, raw); code != 202 || storedPayload(t, st, raw) != raw {
			t.Fatalf("non-object %s changed or rejected: %d", raw, code)
		}
	}
}

func TestLateEngineEventIsStoredWithoutRuns(t *testing.T) {
	hs, st := setup(t)
	start := time.Now().UTC()
	asOf := start.Add(-16 * time.Minute).Format(marketdata.EngineTime)
	payload := `{"asOf":"` + asOf + `","close":1}`
	code, out := postEvent(t, hs, "late", payload)
	if code != 202 || out["newSnapshot"] != true || out["runs"] != nil {
		t.Fatalf("a late event answers 202 with no runs: %d %v", code, out)
	}
	before := storedPayload(t, st, "late")
	p := decodedPayload(t, st, "late")
	lag, ok := p["lagMs"].(float64)
	if p["late"] != true || !ok || lag < 660000 || lag > float64((11*time.Minute+time.Since(start)).Milliseconds()) {
		t.Fatalf("want lag from M5 close to receipt: %v", p)
	}
	spoof := strings.TrimSuffix(payload, "}") + `,"late":false,"lagMs":7}`
	if code, replay := postEvent(t, hs, "late", spoof); code != 202 || replay["newSnapshot"] != false || storedPayload(t, st, "late") != before {
		t.Fatalf("retry changed the first receipt: %d %v", code, replay)
	}
	var dg string
	if err := st.DB.QueryRowContext(context.Background(), `SELECT digest FROM snapshots WHERE idem_key='late'`).Scan(&dg); err != nil {
		t.Fatal(err)
	}
	if want := queue.Digest(engineEventSnapshot("WTICO/USD", "M5", "flip", json.RawMessage(payload))); dg != want {
		t.Fatalf("the stored digest must hash the producer payload without the late label: %s, want %s", dg, want)
	}
	var runs int
	if err := st.DB.QueryRowContext(context.Background(), `SELECT count(*) FROM runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("runs table: %v %d, want empty", err, runs)
	}
	if stats, err := st.Stats(t.Context()); err != nil || stats.LateEvents24h != 1 {
		t.Fatalf("want one late event in health: %+v %v", stats, err)
	}
}

func TestOnTimeEngineEventRunsAsToday(t *testing.T) {
	hs, st := setup(t)
	asOf := time.Now().UTC().Add(-6 * time.Minute).Format(marketdata.EngineTime)
	for key, payload := range map[string]string{
		"on-time":       `{"asOf":"` + asOf + `","close":1}`,
		"null-asof":     `{"asOf":null,"close":1}`,
		"producer-late": `{"asOf":"` + asOf + `","close":1,"late":true,"lagMs":999999}`,
	} {
		if code, out := postEvent(t, hs, key, payload); code != 202 || firstRunID(out) == 0 {
			t.Fatalf("%s: the agent's run must be enqueued: %d %v", key, code, out)
		}
		if p := decodedPayload(t, st, key); p["late"] != nil || p["lagMs"] != nil {
			t.Fatalf("%s: an on-time snapshot has no late key: %v", key, p)
		}
	}
}

func TestLateEventLagWholeMilliseconds(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for asOf, want := range map[string]int64{
		"0001-01-01T00:00:00Z":           63_902_822_100_000,
		"2025-12-31T23:40:00.000000001Z": 899_999,
	} {
		if got := lateEventLag(asOf, "M5", now); got != want {
			t.Errorf("%s: lagMs = %d, want %d", asOf, got, want)
		}
	}
}

func TestLateEventBoundaryIsThreeBars(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(marketdata.EngineTime) }
	for _, c := range []struct {
		name string
		asOf any
		gran string
		late bool
	}{
		{"M1 exactly 3 bars", at(3 * time.Minute), "M1", false},
		{"M1 3 bars plus 1 s", at(3*time.Minute + time.Second), "M1", true},
		{"M5 exactly 3 bars", at(15 * time.Minute), "M5", false},
		{"M5 just over", at(15*time.Minute + time.Nanosecond), "M5", true},
		{"M5 3 bars plus 1 s", at(15*time.Minute + time.Second), "M5", true},
		{"H1 exactly 3 bars", at(3 * time.Hour), "H1", false},
		{"H1 3 bars plus 1 s", at(3*time.Hour + time.Second), "H1", true},
		{"RFC 3339 form", now.Add(-time.Hour).Format(time.RFC3339), "M5", true},
		{"null asOf", nil, "M5", false},
		{"unparsable asOf", "yesterday", "M5", false},
		{"non-string asOf", 1.7e9, "M5", false},
		{"refused granularity", at(72 * time.Hour), "D", false},
	} {
		if got := lateEventLag(c.asOf, c.gran, now) > 0; got != c.late {
			t.Errorf("%s: late = %v, want %v", c.name, got, c.late)
		}
	}
}

func TestChangedEnginePayloadAnswers409(t *testing.T) {
	hs, st := setup(t)
	if code, out := postEvent(t, hs, "k1", `{"close":1}`); code != 202 {
		t.Fatalf("first delivery: %d %v", code, out)
	}
	before := storedPayload(t, st, "k1")
	code, out := postEvent(t, hs, "k1", `{"close":2}`)
	if code != 409 || out["error"] != queue.ErrDigestConflict.Error() {
		t.Fatalf("a changed producer payload under a known key: %d %v, want 409", code, out)
	}
	if after := storedPayload(t, st, "k1"); after != before {
		t.Fatalf("the stored row must stay: %s", after)
	}
}

func TestEngineReplayWithNewStoreBarsKeepsTheFirstRuns(t *testing.T) {
	hs, st := setup(t)
	last := time.Now().UTC().Truncate(5 * time.Minute).Add(-5 * time.Minute)
	body := `{"asOf":"` + last.Format(marketdata.EngineTime) + `","close":1}`
	code, first := postEvent(t, hs, "k1", body)
	if code != 202 || firstRunID(first) == 0 {
		t.Fatalf("first delivery: %d %v", code, first)
	}
	before := storedPayload(t, st, "k1")
	if l := readLabelled(t, []byte(before)); l.Source != "engine-current" {
		t.Fatalf("an empty store labels the first delivery engine-current: %+v", l)
	}
	// with 300 bars through asOf a replay enriches from the store, so only the producer digest can match
	cs, _ := m5Bars(last, 300, 0)
	if _, err := marketdata.Upsert(context.Background(), st.DB, "WTICO/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	code, again := postEvent(t, hs, "k1", body)
	if code != 202 || again["newSnapshot"] != false || firstRunID(again) != firstRunID(first) {
		t.Fatalf("the replay must answer 202 with the first runs: %d %v", code, again)
	}
	if after := storedPayload(t, st, "k1"); after != before {
		t.Fatalf("the stored row must stay: %s", after)
	}
}
