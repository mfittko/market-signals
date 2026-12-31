package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/prediction"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func checkTool(t *testing.T, g runtime.ToolCaller, name, args, want string) {
	t.Helper()
	out, failed, err := g.Call(t.Context(), name, json.RawMessage(args))
	prefix := strings.TrimSuffix(toolOutput(""), "\n"+runtime.UntrustedClose)
	raw := strings.TrimSuffix(strings.TrimPrefix(out, prefix), "\n"+runtime.UntrustedClose)
	var got, expected any
	if err != nil || failed || out != toolOutput(raw) || json.Unmarshal([]byte(raw), &got) != nil ||
		json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
		t.Fatalf("%s: %q, %v, want %s", name, out, err, want)
	}
}

func predictionGateway(t *testing.T) *ToolGateway {
	d := testutil.DB(t)
	g := &ToolGateway{DB: d, View: Thread{Instrument: new("WTICO/USD"), Granularity: new("M5")},
		Prediction: &prediction.Service{Now: func() time.Time { return time.Date(2026, 1, 1, 0, 3, 0, 0, time.UTC) }}}
	if _, _, err := settings.Write(t.Context(), d, settings.FromImport, map[string]any{"predictionEnabled": "1", "TYPESAFE_API_KEY": "fixture"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO predictions VALUES(1,NULL,'WTICO/USD','M5','2026-01-01T00:00:00.000Z',1,70,3,
		'2026-01-01T00:02:00.000Z','typesafe-jev',NULL,'short','{"short":1,"long":0,"no_trade":0}',0.5,3,1,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestToolPredictionAndDrafts(t *testing.T) {
	g := predictionGateway(t)
	d := g.DB
	const want = `{"advisory":"Advisory prediction only. It never places or changes a trade; confirm with price action before any entry.",
		"instrument":"WTICO/USD","granularity":"M5","action":"short","probabilities":{"short":1,"long":0,"no_trade":0},
		"confidence":0.5,"setupQuality":3,"setupQualityScale":"0-4","trendConfirmed":1,"horizon":"next 3 candles",
		"candleTime":"2026-01-01T00:00:00.000Z","candleForming":true,"price":70,"askedAt":"2026-01-01T00:02:00.000Z",
		"expiresAt":"2026-01-01T00:07:00.000Z","valid":true,"reused":true,"inputs":{}}`
	checkTool(t, g, "market_prediction", "{}", want)
	for _, args := range []string{`{"instrument":"bad!"}`, `{"granularity":"M2"}`, `{"instrument":1}`} {
		if _, failed, err := g.Call(t.Context(), "market_prediction", []byte(args)); err != nil || !failed {
			t.Fatalf("accepted %s: %v", args, err)
		}
	}
	g.View = Thread{}
	checkTool(t, g, "market_prediction", `{"instrument":"WTICO/USD","granularity":"M5"}`, want)
	checkTool(t, g, "save_strategy", `{"name":"trend","prompt":"Wait for a confirmed breakout","active":true}`,
		`{"id":1,"name":"trend","version":1,"note":"draft saved — NOT active; the operator activates it in the card Versions of the Strategies page, or on a card that you propose with activate_strategy in a new message, and assigns the strategy to a bot in the tab Bots of Settings"}`)
	for _, name := range []string{"save_strategy", "save_gate_prompt", "save_memory", "draft_alert_rule"} { // before any check of the arguments
		if out, failed, err := g.Call(t.Context(), name, []byte("{}")); err != nil || !failed || !strings.Contains(out, "ask for the next change in a new message") {
			t.Fatalf("a second draft with %s: %s %v", name, out, err)
		}
	}
	g.changed = false // the next answer
	checkTool(t, g, "save_gate_prompt", `{"gate":"filter","prompt":"Wait","active":true}`,
		`{"id":1,"gate":"filter","version":1,"note":"draft saved — NOT active; no page of the console shows or activates it"}`)
	var n int
	if err := d.QueryRow(`SELECT (SELECT count(*) FROM strategies WHERE active) +
		(SELECT count(*) FROM prompt_versions WHERE active)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("activated drafts: %d %v", n, err)
	}
}

func TestToolsWithoutChartNameTheMissingInstrument(t *testing.T) {
	g := predictionGateway(t)
	g.View = Thread{}
	g.Sentinel = func(context.Context, string, int, int) ([]byte, error) { t.Error("read the news"); return nil, nil }
	const chart = "name an instrument and a granularity"
	for _, tc := range [][3]string{
		{"sentinel_news", "{}", "name an instrument"},
		{"sentinel_news", `{"instrument":"-"}`, "name an instrument"},
		{"market_prediction", "{}", chart},
		{"market_prediction", `{"instrument":"WTICO/USD"}`, chart},
		{"save_strategy", `{"name":"trend","prompt":"Wait for a confirmed breakout","dedicated":true}`, chart},
		{"save_strategy", `{"name":"trend","prompt":"Wait for a confirmed breakout","instrument":"WTICO/USD"}`, chart},
	} {
		if out, failed, err := g.Call(t.Context(), tc[0], []byte(tc[1])); err != nil || !failed || out != toolOutput(tc[2]) {
			t.Errorf("%s %s: %s %v", tc[0], tc[1], out, err)
		}
	}
	var n int
	if err := g.DB.QueryRow("SELECT count(*) FROM strategies").Scan(&n); err != nil || n != 0 {
		t.Errorf("stored %d strategies, %v", n, err)
	}
}

func TestToolNewsAndRates(t *testing.T) {
	const articles = `{"articles":[{"title":"Test","fullUrl":"https://example.test/a"}],"meta":{"degraded":false}}`
	const sentinel = `{"items":[{"source":"gdelt","title":"Alert","timeIso":null,"summary":null,"url":null,"tone":-6,"themes":null,"escalation":true,"provider":"gdelt"}],"escalation":true,"asOf":"2026-01-01T00:00:00.000Z","meta":{"instrument":"WTICO/USD","hours":12,"yahooSymbol":null}}`
	const url = "https://www.fxempire.com/api/v1/en/commodities/rates?instruments=gold%2Csilver&includeFullData=true&includeSparkLines=false"
	g := &ToolGateway{
		View: Thread{Instrument: new("WTICO/USD")},
		Articles: func(ctx context.Context, hours, maxItems int) (string, error) {
			if hours != 72 || maxItems != 20 {
				t.Fatalf("articles: %d %d", hours, maxItems)
			}
			return articles, nil
		},
		Sentinel: func(ctx context.Context, instrument string, hours, maxItems int) ([]byte, error) {
			if instrument != "WTICO/USD" || hours != 12 || maxItems != 15 {
				t.Fatalf("sentinel: %s %d %d", instrument, hours, maxItems)
			}
			return []byte(strings.TrimSuffix(sentinel, "}") + `,"observed":[1],"shadowItems":[2],"gnewsShadowItems":[3]}`), nil
		},
		Rates: func(ctx context.Context, requestURL string) ([]byte, error) {
			if requestURL != url {
				t.Fatal(requestURL)
			}
			return []byte(`{"entities":{"gold":{"name":"Gold","symbol":"XAU","last":1,"change":2,"percentChange":3,"lastUpdate":"then","currency":"USD","vendor":"v"}},"prices":{"gold":{"last":0,"change":null,"lastUpdate":"now"}}}`), nil
		},
	}
	checkTool(t, g, "fxempire_articles", `{"hours":72,"maxItems":20}`, articles)
	checkTool(t, g, "sentinel_news", `{"instrument":"-","hours":73,"maxItems":0}`, sentinel)
	checkTool(t, g, "live_rates", `{"market":"commodities","slugs":"gold,,silver"}`,
		`{"ok":true,"mode":"rates","market":"commodities","slugs":["gold","silver"],"requestUrl":"`+url+`","count":2,"rates":[
		{"slug":"gold","name":"Gold","symbol":"XAU","last":0,"change":2,"percentChange":3,"lastUpdate":"now","currency":"USD","vendor":"v"},
		{"slug":"silver","name":"silver","symbol":null,"last":null,"change":null,"percentChange":null,"lastUpdate":null,"currency":null,"vendor":null}]}`)
	synctest.Test(t, func(t *testing.T) {
		g.Archive = func(context.Context) ([]byte, error) {
			return []byte(`[{"id":1,"created_at":"2000-01-01T00:00:00Z","content":"<b>Hello</b>"}]`), nil
		}
		checkTool(t, g, "truthsocial_posts", "{}", `[{"id":"1","createdAtISO":"2000-01-01T00:00:00.000Z","text":"Hello","url":null,"engagement":{"replies":0,"reblogs":0,"favourites":0}}]`)
	})
}

func TestToolAllowlist(t *testing.T) {
	g := &ToolGateway{}
	var names []string
	for _, def := range g.Defs() {
		names = append(names, def.Name)
		if def.InputSchema["additionalProperties"] != false || def.InputSchema["type"] != "object" || def.Description == "" {
			t.Fatal(def)
		}
	}
	if strings.Join(names, ",") != "fxempire_articles,sentinel_news,truthsocial_posts,live_rates,price_distance,save_strategy,save_memory,save_gate_prompt,draft_alert_rule" {
		t.Fatal(names)
	}
	for _, name := range append(names, "market_prediction", "trade", "place_order", "save_bot_settings", "activate_strategy", "confirm_memory", "schedule_followup", "create_alert_rule") {
		if out, failed, err := g.Call(t.Context(), name, []byte("{}")); !failed || err != nil || !strings.Contains(out, runtime.UntrustedOpen) {
			t.Fatalf("%s: %s %v", name, out, err)
		}
	}
}

func TestToolPriceDistance(t *testing.T) {
	for args, want := range map[string]string{
		`{"from":1.0626,"to":1.1000}`:   `{"distance":0.0374,"percent":3.52}`,
		`{"from":1.1,"to":1.0626}`:      `{"distance":-0.0374,"percent":-3.4}`,
		`{"from":70,"to":70}`:           `{"distance":0,"percent":0}`,
		`{"from":1.000001,"to":1}`:      `{"distance":0,"percent":0}`,
		`{"from":3,"to":4.000006}`:      `{"distance":1.00001,"percent":33.33}`,
		`{"from":1,"to":1000000000}`:    `{"distance":999999999,"percent":99999999900}`,
		`{"from":"24010.5","to":24000}`: `{"distance":-10.5,"percent":-0.04}`,
	} {
		if out, failed, err := (&ToolGateway{}).Call(t.Context(), priceDistance, []byte(args)); err != nil || failed || out != toolOutput(want) {
			t.Errorf("%s: %s %v, want %s", args, out, err, want)
		}
	}
}

func TestToolCallsAfterAnInterruptionDoNothing(t *testing.T) {
	stopped := false
	var did []string
	g := &ToolGateway{DB: new(sql.DB), Pages: Pages, Stopped: func() bool { return stopped }, // a card needs a DB, and nothing reads it
		Progress: func(name, state string) error { did = append(did, name+" "+state); return nil },
		Run: func(_ context.Context, action string, _ map[string]any) (json.RawMessage, error) {
			did = append(did, "run "+action)
			stopped = true // during the first call of a round
			return json.RawMessage("shown"), nil
		}}
	const memory, refused = `{"content":"Wait"}`, "the operator interrupted the answer, so nothing was done"
	if out, failed, err := g.Call(t.Context(), saveMemory, []byte(memory)); err != nil || failed || out != toolOutput("shown") {
		t.Fatalf("the interrupted call: %s %v", out, err)
	}
	g.changed = false // otherwise the limit of one change would refuse the next memory
	for _, name := range []string{saveMemory, priceDistance} {
		if out, failed, err := g.Call(t.Context(), name, []byte(memory)); err != nil || !failed || out != toolOutput(refused) {
			t.Errorf("%s: %s %v", name, out, err)
		}
	}
	if want := []string{"save_memory running", "run save_memory", "save_memory done"}; !reflect.DeepEqual(did, want) {
		t.Errorf("did %v, want %v", did, want)
	}
}

func TestCardToolsPassTheirArgumentsToTheServer(t *testing.T) {
	const conditions = `"conditions":[{"kind":"volume_ratio","threshold":1.5}]`
	var got string
	g := &ToolGateway{DB: new(sql.DB), Pages: Pages} // only a server with a database makes cards, and Run reads it
	call := func(name, args string) (string, bool) {
		t.Helper()
		got, g.changed = "", false
		out, failed, err := g.Call(t.Context(), name, []byte(args))
		if err != nil {
			t.Fatal(err)
		}
		return out, failed
	}
	if out, failed := call(saveMemory, `{"content":"Wait"}`); !failed || out != toolOutput("tool unavailable or invalid arguments") {
		t.Errorf("without a server: %s", out)
	}
	g.Run = func(_ context.Context, action string, args map[string]any) (json.RawMessage, error) {
		raw, err := json.Marshal(args)
		got = action + " " + string(raw)
		return json.RawMessage("shown"), err
	}
	chart := Thread{Instrument: new("WTICO/USD"), Granularity: new("M5")}
	for _, tc := range []struct {
		view             Thread
		name, args, want string
	}{
		{chart, draftRule, `{` + conditions + `}`, `draft_alert_rule {` + conditions + `,"instrument":"WTICO/USD","timeframe":"M5"}`},
		{chart, draftRule, `{` + conditions + `,"instrument":"EUR/USD","timeframe":"H1"}`, `draft_alert_rule {` + conditions + `,"instrument":"EUR/USD","timeframe":"H1"}`},
		{chart, draftRule, `{` + conditions + `,"rule":3}`, `draft_alert_rule {` + conditions + `,"rule":3}`}, // the rule has its own chart
		{Thread{}, draftRule, `{` + conditions + `}`, `draft_alert_rule {` + conditions + `}`},
		{chart, saveMemory, `{"content":"Wait","weight":4}`, `save_memory {"content":"Wait","weight":4}`},
		{chart, runAction, `{"action":"delete_alert_rule","rule":3}`, `delete_alert_rule {"action":"delete_alert_rule","rule":3}`},
		{chart, runAction, `{"action":"switch_bot","pair":"XAG/USD M5","on":false}`, `switch_bot {"action":"switch_bot","on":false,"pair":"XAG/USD M5"}`},
		{chart, runAction, `{"action":"activate_strategy","strategy":"trend","version":5}`, `activate_strategy {"action":"activate_strategy","strategy":"trend","version":5}`},
		{chart, runAction, `{"action":"start_check","agent":"a1"}`, `start_check {"action":"start_check","agent":"a1"}`},
	} {
		g.View = tc.view
		if out, failed := call(tc.name, tc.args); failed || out != toolOutput("shown") || got != tc.want {
			t.Errorf("%s %s: passed %s, want %s, result %s", tc.name, tc.args, got, tc.want, out)
		}
	}
	g.DB = nil
	for _, name := range []string{draftRule, saveMemory} {
		if out, failed := call(name, `{`+conditions+`}`); !failed || out != toolOutput("draft storage unavailable") || got != "" {
			t.Errorf("%s without a database: %s", name, out)
		}
	}
	for _, def := range g.Defs() {
		if len(def.Description) > 1024 { // the limit of some providers
			t.Errorf("the description of %s has %d bytes", def.Name, len(def.Description))
		}
	}
}

func TestRuleToolOffersOnlyKindsThatCanFire(t *testing.T) {
	item := ruleProperties()["conditions"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	kinds := item["kind"].(map[string]any)["enum"].([]string)
	for _, kind := range kinds {
		if info := domain.ConditionKind(kind); info.Scope != "market" || info.Disabled {
			t.Errorf("%s: %+v", kind, info)
		}
	}
	if len(kinds) != 10 {
		t.Error(kinds)
	}
}

func TestToolPredictionOptIn(t *testing.T) {
	g := predictionGateway(t)
	for _, tc := range []struct {
		enabled, key string
		want         bool
	}{{"0", "fixture", false}, {"1", "fixture", true}, {"1", "", false}, {"1", "fixture", true}, {"0", "fixture", false}} {
		if _, _, err := settings.Write(t.Context(), g.DB, settings.FromAPI, map[string]any{"predictionEnabled": tc.enabled, "TYPESAFE_API_KEY": tc.key}, nil); err != nil {
			t.Fatal(err)
		}
		// The call answers from the stored run, so only the consent check can refuse it.
		_, failed, err := g.Call(t.Context(), "market_prediction", []byte("{}"))
		if (g.Defs()[0].Name == "market_prediction") != tc.want || failed == tc.want || err != nil {
			t.Fatalf("%+v: failed=%v, err=%v", tc, failed, err)
		}
	}
}

func TestToolDuplicateDraftKey(t *testing.T) {
	g := &ToolGateway{DB: testutil.DB(t)}
	for _, args := range []string{
		`{"gate":"filter","prompt":"Wait","prompt":null}`,
		`{"gate":"filter","Prompt":"Wait","prompt":null}`,
		`{"Gate":"filter","prompt":"Wait"}`,
	} {
		_, failed, err := g.Call(t.Context(), "save_gate_prompt", []byte(args))
		var n int
		if e := g.DB.QueryRow("SELECT count(*) FROM prompt_versions").Scan(&n); e != nil || n != 0 || !failed || err != nil {
			t.Fatalf("%s: rows %d, failed %v, errors %v %v", args, n, failed, err, e)
		}
	}
}

func TestToolOutputLimit(t *testing.T) {
	want := strings.Repeat("😀", 4000)
	g := &ToolGateway{Articles: func(context.Context, int, int) (string, error) { return want + "extra", nil }}
	out, failed, err := g.Call(t.Context(), "fxempire_articles", []byte("{}"))
	if failed || err != nil || out != toolOutput(want) {
		t.Fatalf("got %d bytes, failed %v, error %v", len(out), failed, err)
	}
}

func TestToolSentinelNestedDiagnostics(t *testing.T) {
	const diagnostics = `"newsApiAi":{"mode":"shadow","requestMade":true,"ok":true,"status":200,"shadow":true,"itemsReturned":1,"authoritative":false},"providersAttempted":["newsapi-ai"]`
	const want = `{"items":[{"title":"Public","source":"Example","provider":"gnews","providerItemId":"123","sourceUri":null,"timeIso":null,
		"summary":null,"url":null,"eventUri":null,"sentiment":null,"concepts":null,"isDuplicate":false,"tone":null,"themes":null,"escalation":false}],
		"escalation":false,"asOf":"2026-01-01T00:00:00.000Z",` + diagnostics + `,"meta":{"yahooSymbol":null,"primaryProvider":"newsapi-ai",` + diagnostics + `}}`
	g := &ToolGateway{View: Thread{Instrument: new("WTICO/USD")}, Sentinel: func(context.Context, string, int, int) ([]byte, error) {
		return []byte(strings.NewReplacer(`"title":`, `"shadowItems":["private"],"title":`, `"mode":`, `"gnewsShadowItems":["private"],"mode":`,
			`"primaryProvider":`, `"observed":["private"],"primaryProvider":`).Replace(want)), nil
	}}
	checkTool(t, g, "sentinel_news", "{}", want)
}

func TestToolDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &ToolGateway{Archive: func(ctx context.Context) ([]byte, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		start := time.Now()
		out, failed, err := g.Call(t.Context(), "truthsocial_posts", []byte("{}"))
		if err != nil || !failed || !strings.Contains(out, "tool unavailable") || time.Since(start) != 45*time.Second {
			t.Fatalf("elapsed %v, %s, %v", time.Since(start), out, err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g := &ToolGateway{Archive: func(context.Context) ([]byte, error) { t.Fatal("late call"); return nil, nil }}
	if _, _, err := g.Call(ctx, "truthsocial_posts", []byte("{}")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestToolRejectsBadInputAndHidesProviderErrors(t *testing.T) {
	bad := errors.New("private upstream error")
	g := &ToolGateway{
		View: Thread{Instrument: new("EUR/USD")},
		Sentinel: func(ctx context.Context, instrument string, hours, maxItems int) ([]byte, error) {
			if instrument != "EUR/USD" || hours != 72 || maxItems != 30 {
				t.Fatal(instrument, hours, maxItems)
			}
			return nil, bad
		},
		Archive: func(context.Context) ([]byte, error) { return nil, bad },
		Rates: func(ctx context.Context, requestURL string) ([]byte, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 30*time.Second ||
				requestURL != "https://www.fxempire.com/api/v1/en/currencies/rates?category=&includeSparkLines=false&includeFullData=true&instruments=eur-usd" {
				t.Fatal(deadline, requestURL)
			}
			return nil, bad
		},
	}
	reject := func(name, args string) {
		t.Helper()
		out, failed, err := g.Call(t.Context(), name, []byte(args))
		if !failed || err != nil || strings.Contains(out, "private") || !strings.Contains(out, runtime.UntrustedOpen) {
			t.Fatalf("%s %s: %s %v", name, args, out, err)
		}
	}
	reject("truthsocial_posts", "null")
	reject("truthsocial_posts", "{")
	reject("truthsocial_posts", "{}")
	reject("sentinel_news", `{"hours":72,"maxItems":30}`)
	reject("live_rates", `{"market":"currencies","slugs":"eur-usd"}`)
	reject("live_rates", `{"market":"../","slugs":"eur-usd"}`)
	reject("live_rates", `{"market":"indices","slugs":"a&b"}`)
	reject("live_rates", `{"market":"indices","slugs":",,"}`)
	g.Archive = func(context.Context) ([]byte, error) { return []byte("{"), nil }
	g.Sentinel = func(context.Context, string, int, int) ([]byte, error) { return []byte("{}"), nil }
	g.Rates = func(context.Context, string) ([]byte, error) { return []byte("["), nil }
	reject("truthsocial_posts", "{}")
	reject("sentinel_news", "{}")
	reject("live_rates", `{"market":"indices","slugs":"spx"}`)
}
