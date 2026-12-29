package chat

import (
	"context"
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
		`{"id":1,"name":"trend","version":1,"note":"draft saved — NOT active; the operator activates it in the card Versions of the Strategies page and assigns the strategy to a bot in the tab Bots of Settings"}`)
	for _, name := range []string{"save_strategy", "save_gate_prompt", "save_memory", "draft_alert_rule"} { // before any check of the arguments
		if out, failed, err := g.Call(t.Context(), name, []byte("{}")); err != nil || !failed || !strings.Contains(out, "ask for the next change in a new message") {
			t.Fatalf("a second draft with %s: %s %v", name, out, err)
		}
	}
	g.changed = false // the next answer
	checkTool(t, g, "save_gate_prompt", `{"gate":"filter","prompt":"Wait","active":true}`,
		`{"id":1,"gate":"filter","version":1,"note":"draft saved — NOT active; no page of the console shows or activates it"}`)
	g.changed = false
	out, failed, err := g.Call(t.Context(), "save_memory", []byte(`{"content":"Wait","confirmed":true}`))
	if err != nil || failed || out != toolOutput("memory proposed — NOT saved; requires operator confirmation") ||
		!reflect.DeepEqual(g.Proposals, []MemoryProposal{{"Wait", 3}}) {
		t.Fatalf("proposal: %s %+v %v", out, g.Proposals, err)
	}
	var n int
	if err := d.QueryRow(`SELECT (SELECT count(*) FROM strategies WHERE active) +
		(SELECT count(*) FROM prompt_versions WHERE active) + (SELECT count(*) FROM standing_rules)`).Scan(&n); err != nil || n != 0 {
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
	if out, failed, err := g.Call(t.Context(), "draft_alert_rule", []byte(`{"conditions":[{"kind":"volume_ratio","threshold":2}]}`)); err != nil || !failed || !strings.Contains(out, "instrument: ") {
		t.Errorf("draft_alert_rule: %s %v", out, err)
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
	if strings.Join(names, ",") != "fxempire_articles,sentinel_news,truthsocial_posts,live_rates,save_strategy,save_memory,save_gate_prompt,draft_alert_rule" {
		t.Fatal(names)
	}
	for _, name := range append(names, "market_prediction", "trade", "place_order", "save_bot_settings", "activate_strategy", "confirm_memory", "schedule_followup", "create_alert_rule") {
		if out, failed, err := g.Call(t.Context(), name, []byte("{}")); !failed || err != nil || !strings.Contains(out, runtime.UntrustedOpen) {
			t.Fatalf("%s: %s %v", name, out, err)
		}
	}
}

func TestToolRuleDraft(t *testing.T) {
	g := &ToolGateway{DB: testutil.DB(t), View: Thread{Instrument: new("WTICO/USD"), Granularity: new("M5")}}
	if _, err := g.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI','commodities'), ('EUR/USD','Euro','currencies')`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(t.Context(), g.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	const below = `{"kind":"close_beyond","dir":"below","level":91.69}`
	conditions := []domain.Condition{{Kind: "close_beyond", Dir: "below", Level: 91.69}, {Kind: "volume_ratio", Threshold: 1.5}}
	for i, tc := range []struct {
		args string
		want RuleDraft
	}{
		{"", RuleDraft{domain.Rule{Instrument: "WTICO/USD", Timeframe: "M5", CooldownBars: 5, Mode: "once"}, true}},
		{`,"timeframe":"H1"`, RuleDraft{domain.Rule{Instrument: "WTICO/USD", Timeframe: "H1", CooldownBars: 5, Mode: "once"}, false}},
		{`,"instrument":"EUR/USD","mode":"repeat","cooldownBars":0`, RuleDraft{domain.Rule{Instrument: "EUR/USD", Timeframe: "M5", Mode: "repeat"}, false}},
	} {
		before := time.Now()
		out, failed, err := g.Call(t.Context(), "draft_alert_rule", []byte(`{"conditions":[`+below+`,{"kind":"volume_ratio","threshold":1.5}]`+tc.args+`}`))
		if err != nil || failed || len(g.Rules) != i+1 {
			t.Fatalf("%s: %s %v %v", tc.args, out, g.Rules, err)
		}
		g.changed = false // the next answer
		got := g.Rules[i]
		if at := got.Rule.ExpiresAt.Add(-7 * 24 * time.Hour); at.Before(before) || at.After(time.Now()) {
			t.Errorf("%s: expiry %v", tc.args, got.Rule.ExpiresAt)
		}
		tc.want.Rule.Version, tc.want.Rule.Conditions, tc.want.Rule.ExpiresAt = 1, conditions, got.Rule.ExpiresAt
		draft, _ := json.Marshal(got)
		if !reflect.DeepEqual(got, tc.want) || !strings.Contains(out, strings.TrimSuffix(string(draft), "}")) || !strings.Contains(out, "NOT saved") {
			t.Errorf("%s: draft %+v, output %s", tc.args, got, out)
		}
	}

	call := func(args string) string {
		t.Helper()
		out, failed, err := g.Call(t.Context(), "draft_alert_rule", []byte(args))
		if err != nil || !failed || len(g.Rules) != 3 {
			t.Fatalf("%s: %s %v %v", args, out, g.Rules, err)
		}
		return out
	}
	for args, want := range map[string]string{
		`{"instrument":"GBP/USD","conditions":[` + below + `]}`:                             "instrument: unknown GBP/USD, expected one of: EUR/USD, WTICO/USD",
		`{"instrument":"WTICO_USD","conditions":[` + below + `]}`:                           "instrument: unknown WTICO_USD, expected one of: EUR/USD, WTICO/USD",
		`{"timeframe":"M05","conditions":[` + below + `]}`:                                  "timeframe: ",
		`{"conditions":[` + below + `,{"kind":"rsi","comparator":">="}]}`:                   "conditions[1].threshold: required",
		`{"conditions":[{"kind":"close_beyond","dir":"below","level":91.69,"side":"buy"}]}`: `conditions: json: unknown field "side"`,
		`{"conditions":["close"]}`:                                                          "conditions: ",
		`{"conditions":[]}`:                                                                 "conditions: expected 1 to 4",
		`{"conditions":[` + strings.Repeat(below+",", 4) + below + `]}`:                     "conditions: expected 1 to 4",
		`{"conditions":[` + below + `,{"kind":"news_escalation"}]}`:                         "conditions[1].kind: news_escalation is disabled",
		`{"conditions":[{"kind":"opposite_flip"}]}`:                                         "conditions[0].kind: ",
	} {
		if out := call(args); !strings.Contains(out, want) || !strings.Contains(out, runtime.UntrustedOpen) {
			t.Errorf("%s: %s, want %s", args, out, want)
		}
	}
	for _, table := range []string{"settings", "instruments"} {
		if _, err := g.DB.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
		if out := call(`{"conditions":[` + below + `]}`); out != toolOutput("tool unavailable or invalid arguments") {
			t.Errorf("without %s: %s", table, out)
		}
	}
	g.DB = nil
	if out := call(`{"conditions":[` + below + `]}`); out != toolOutput("draft storage unavailable") {
		t.Errorf("without a database: %s", out)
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
			return []byte("[]"), nil
		}}
		start := time.Now()
		_, _, err := g.Call(t.Context(), "truthsocial_posts", []byte("{}"))
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 45*time.Second {
			t.Fatalf("elapsed %v, %v", time.Since(start), err)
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
