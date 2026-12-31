package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func settingsServer(t *testing.T) string {
	t.Helper()
	srv := New(Config{WorkerToken: "w", IngestToken: "i", OperatorToken: "op"}, queue.NewDB(testutil.DB(t)), slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs.URL + "/api/v1"
}

func TestSettingsRouteMasksSecretsAndRefusesPaths(t *testing.T) {
	api := settingsServer(t)
	code, out := call(t, "PATCH", api+"/settings", "", `{"OPENAI_API_KEY":"sk-fake","GNEWS_KEY":"g-fake","port":8787}`, nil)
	if code != http.StatusOK || out["revision"] != float64(1) {
		t.Fatal(code, out)
	}
	code, out = call(t, "GET", api+"/settings", "", "", nil)
	s, _ := out["settings"].(map[string]any)
	if code != http.StatusOK || s["OPENAI_API_KEY"] != settings.Mask || s["GNEWS_KEY"] != settings.Mask || s["port"] != float64(8787) {
		t.Fatal(code, out)
	}
	for _, body := range []string{`{"claudeBin":"claude"}`, `{"model":"/bin/sh"}`, `{"port":"80"}`, `{"nope":1}`} {
		if code, out = call(t, "PATCH", api+"/settings", "", body, nil); code != http.StatusBadRequest || out["code"] != "invalid_setting" {
			t.Fatal(body, code, out)
		}
	}
	code, out = call(t, "PATCH", api+"/settings", "", `{"baseRevision":1,"bot":{"bots":{"XAU/USD|H1":{"enabled":true}}}}`, nil)
	if code != http.StatusConflict || out["code"] != "bot_needs_pair" {
		t.Fatal(code, out)
	}
}

func TestSettingsRouteKeepsThePairOfAnOpenPosition(t *testing.T) {
	d, gran, at := testutil.DB(t), "H1", time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	hs := httptest.NewServer(New(Config{}, queue.NewDB(d), slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(hs.Close)
	url := hs.URL + "/api/v1/settings"
	if code, out := call(t, "PATCH", url, "", `{"watchers":"WTICO/USD|M5,XAU/USD|H1"}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	if err := ledger.Seed(t.Context(), d, 1000, at); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Open(t.Context(), d, "open", ledger.OpenInput{Instrument: "XAU/USD", Side: "long", Notional: 10, Price: 100,
		Leverage: 1, Stop: 90, Granularity: &gran}, at); err != nil {
		t.Fatal(err)
	}
	_, before := call(t, "GET", url, "", "", nil)
	code, out := call(t, "PATCH", url, "", `{"baseRevision":1,"port":9000,"watchers":"WTICO/USD|M5"}`, nil)
	if code != http.StatusConflict || out["code"] != "position_needs_pair" || !reflect.DeepEqual(out["pairs"], []any{"XAU/USD|H1"}) {
		t.Fatal(code, out)
	}
	if _, after := call(t, "GET", url, "", "", nil); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused save changed the settings: %v, was %v", after, before)
	}
}

func TestSettingsRouteRefusesAnInvalidFieldAndStoresNothing(t *testing.T) {
	api := settingsServer(t)
	if code, out := call(t, "PATCH", api+"/settings", "", `{"port":8787,"model":"m1"}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	_, before := call(t, "GET", api+"/settings", "", "", nil)
	for _, field := range []string{
		`"model":"a\u0000b"`,
		`"models":{"openai":"a\u0000"}`,
		`"llmModelPrices":{"a\u0000":{"inputPerMTok":1,"outputPerMTok":2}}`,
		`"jobOwner.bot":"go"`, // an old owner flag refuses the whole patch too
	} {
		code, out := call(t, "PATCH", api+"/settings", "", `{"baseRevision":1,"port":9000,`+field+`}`, nil)
		if code != http.StatusBadRequest || out["code"] != "invalid_setting" {
			t.Fatal(field, code, out)
		}
		if _, after := call(t, "GET", api+"/settings", "", "", nil); !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed the settings: %v, want %v", field, after, before)
		}
	}
}

func TestSettingsRouteChecksTheDetectionOfSpeech(t *testing.T) {
	url := settingsServer(t) + "/settings"
	if code, out := call(t, "PATCH", url, "", `{"INWORLD_API_KEY":"i-marked","voiceSensitivity":40,"voiceSilenceMs":480,"voiceInterrupt":false}`, nil); code != http.StatusOK || strings.Contains(fmt.Sprint(out), "i-marked") {
		t.Fatal(code, out)
	}
	_, before := call(t, "GET", url, "", "", nil)
	if want := map[string]any{"INWORLD_API_KEY": settings.Mask, "voiceSensitivity": 40.0, "voiceSilenceMs": 480.0, "voiceInterrupt": false}; !reflect.DeepEqual(before["settings"], want) {
		t.Fatalf("stored %v, want %v", before["settings"], want)
	}
	const percent, silence, onOff = "voiceSensitivity: must be an integer from 10 to 90", "voiceSilenceMs: must be an integer from 96 to 2880", "voiceInterrupt: must be true or false"
	for field, want := range map[string]string{
		`"voiceSensitivity":9`: percent, `"voiceSensitivity":91`: percent, `"voiceSensitivity":25.5`: percent, `"voiceSensitivity":"25"`: percent, `"voiceSensitivity":true`: percent,
		`"voiceSilenceMs":95`: silence, `"voiceSilenceMs":2881`: silence, `"voiceSilenceMs":192.5`: silence, `"voiceSilenceMs":"192"`: silence, `"voiceSilenceMs":[192]`: silence,
		`"voiceInterrupt":1`: onOff, `"voiceInterrupt":"1"`: onOff,
	} {
		code, out := call(t, "PATCH", url, "", `{"baseRevision":1,"port":9000,`+field+`}`, nil)
		if text, _ := out["error"].(string); code != http.StatusBadRequest || out["code"] != "invalid_setting" || !strings.Contains(text, want) {
			t.Error(field, code, out)
		}
	}
	if _, after := call(t, "GET", url, "", "", nil); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused value changed the settings: %v, want %v", after, before)
	}
	if code, out := call(t, "PATCH", url, "", `{"baseRevision":1,"voiceSensitivity":null,"voiceSilenceMs":null,"voiceInterrupt":null}`, nil); code != http.StatusOK || !reflect.DeepEqual(out["settings"], map[string]any{"INWORLD_API_KEY": settings.Mask}) {
		t.Fatal(code, out)
	}
}

// filterStore returns the settings route of a store, for each program that an api start can find.
func filterStore(t *testing.T) (*sql.DB, func(claude string) string) {
	t.Helper()
	d := testutil.DB(t)
	return d, func(claude string) string {
		hs := httptest.NewServer(New(Config{ClaudeBin: claude}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler())
		t.Cleanup(hs.Close)
		return hs.URL + "/api/v1/settings"
	}
}

func TestSettingsRouteStoresAndRemovesTheModelOfTheAlertFilter(t *testing.T) {
	_, start := filterStore(t)
	url := start("/opt/claude")
	if code, out := call(t, "PATCH", url, "", `{"OPENAI_API_KEY":"sk-marked"}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	for i, own := range []any{map[string]any{"provider": "openai", "model": "own"}, map[string]any{"provider": "claude-code", "model": "sonnet"}, nil} {
		body, err := json.Marshal(map[string]any{"baseRevision": i + 1, "filterModel": own})
		if err != nil {
			t.Fatal(err)
		}
		if code, out := call(t, "PATCH", url, "", string(body), nil); code != http.StatusOK || strings.Contains(fmt.Sprint(out), "sk-marked") {
			t.Fatal(own, code, out)
		}
		_, out := call(t, "GET", url, "", "", nil)
		if s := out["settings"].(map[string]any); !reflect.DeepEqual(s["filterModel"], own) || s["OPENAI_API_KEY"] != settings.Mask {
			t.Fatalf("stored %v, want %v", s, own)
		}
	}
}

func TestSettingsRouteRefusesAnInvalidModelOfTheAlertFilter(t *testing.T) {
	_, start := filterStore(t)
	url := start("/opt/claude")
	call(t, "PATCH", url, "", `{"OPENAI_API_KEY":"sk-marked"}`, nil)
	_, before := call(t, "GET", url, "", "", nil)
	for _, own := range []string{`{}`, `{"provider":"openai"}`, `{"model":"m"}`, `{"provider":"openai","model":null}`, `{"provider":null,"model":"m"}`,
		`{"provider":"openai","model":""}`, `{"provider":"openai","model":"  "}`, `{"provider":"","model":"m"}`, `{"provider":"openai-compatible","model":"m"}`,
		`{"provider":"none","model":"m"}`, `{"provider":"anthropic","model":"m"}`, `{"provider":"openai","model":"m","OPENAI_BASE_URL":"https://x.example"}`,
		`{"provider":"openai","model":7}`, `"m"`, `[]`} {
		code, out := call(t, "PATCH", url, "", `{"baseRevision":1,"port":9000,"filterModel":`+own+`}`, nil)
		if code != http.StatusBadRequest || out["code"] != "invalid_setting" {
			t.Error(own, code, out)
		}
	}
	if _, after := call(t, "GET", url, "", "", nil); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused choice changed the settings: %v, want %v", after, before)
	}
}

func TestSettingsRouteRefusesAnUnusableModelOfTheAlertFilterUntilItsRecovery(t *testing.T) {
	const openai, claude = `"filterModel":{"provider":"openai","model":"own"}`, `"filterModel":{"provider":"claude-code","model":"own"}`
	for _, tc := range []struct {
		name, stored, program, patch string
		want                         settings.FilterModelError
		recovery, restarted          string // a patch, and the program that the next start finds
	}{
		{"openai without a key", `"port":1`, "", openai, settings.FilterNeedsKey, `"provider":"openai","OPENAI_API_KEY":"sk-marked"`, ""},
		{"openai with a write that removes the key", `"OPENAI_API_KEY":"sk-old"`, "", openai + `,"OPENAI_API_KEY":null`, settings.FilterNeedsKey, "", ""},
		{"the key of the choice removed", `"OPENAI_API_KEY":"sk-marked",` + openai, "", `"OPENAI_API_KEY":null`, settings.FilterUsesKey, `"filterModel":null`, ""},
		{"the key of the choice blank", `"OPENAI_API_KEY":"sk-marked",` + openai, "", `"OPENAI_API_KEY":" "`, settings.FilterUsesKey, `"filterModel":null`, ""},
		{"claude-code without a program", `"port":1`, "", claude, settings.FilterNeedsProgram, "", "/opt/claude"},
		{"claude-code with another program", `"claudeBin":"/other/claude"`, "/opt/claude", claude, settings.FilterNeedsProgram, "", "/other/claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, start := filterStore(t)
			var stored map[string]any
			if err := json.Unmarshal([]byte("{"+tc.stored+"}"), &stored); err != nil {
				t.Fatal(err)
			}
			if _, _, err := settings.Write(t.Context(), d, settings.FromImport, stored, nil); err != nil {
				t.Fatal(err)
			}
			url := start(tc.program)
			_, before := call(t, "GET", url, "", "", nil)
			code, out := call(t, "PATCH", url, "", `{"baseRevision":1,"model":"m",`+tc.patch+`}`, nil)
			if code != http.StatusConflict || out["code"] != "filter_model_unusable" || out["error"] != string(tc.want) || strings.Contains(fmt.Sprint(out), "sk-marked") {
				t.Fatalf("got %d %v, want %q", code, out, tc.want)
			}
			if _, after := call(t, "GET", url, "", "", nil); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused write changed the settings: %v, was %v", after, before)
			}
			base := 1
			switch {
			case tc.recovery != "":
				if code, out := call(t, "PATCH", url, "", `{"baseRevision":1,`+tc.recovery+`}`, nil); code != http.StatusOK {
					t.Fatal("recovery", code, out)
				}
				base = 2
			case tc.restarted != "":
				url = start(tc.restarted)
			default:
				return // the same write can never work; the first row has the recovery of this text
			}
			if code, out := call(t, "PATCH", url, "", fmt.Sprintf(`{"baseRevision":%d,"model":"m",%s}`, base, tc.patch), nil); code != http.StatusOK {
				t.Fatal("repeated write", code, out)
			}
		})
	}
}

func TestSettingsRouteChecksTheValueAndTheBaseBeforeTheProgramOfTheFilter(t *testing.T) {
	_, start := filterStore(t)
	url := start("")
	call(t, "PATCH", url, "", `{"port":1}`, nil)
	const claude = `"filterModel":{"provider":"claude-code","model":"own"}`
	for _, tc := range []struct{ body, code string }{
		{`{"baseRevision":1,` + claude + `}`, "filter_model_unusable"},
		{`{"baseRevision":0,` + claude + `}`, "stale_base_revision"},
		{`{` + claude + `}`, "base_revision_required"},
		{`{"baseRevision":1,"port":"x",` + claude + `}`, "invalid_setting"},
		{`{"baseRevision":0,"port":"x",` + claude + `}`, "invalid_setting"},
	} {
		if code, out := call(t, "PATCH", url, "", tc.body, nil); out["code"] != tc.code {
			t.Errorf("%s: got %d %v, want %s", tc.body, code, out, tc.code)
		}
	}
}

// The card "Chat and model" moves the connection that the filter shares, and is never refused for it.
func TestSettingsRouteChangesTheConnectionBesideTheModelOfTheAlertFilter(t *testing.T) {
	_, start := filterStore(t)
	url := start("")
	if code, out := call(t, "PATCH", url, "", `{"OPENAI_API_KEY":"sk-marked","filterModel":{"provider":"openai","model":"own"}}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	for i, patch := range []string{`"provider":"openai-compatible"`, `"OPENAI_BASE_URL":"https://compat.example"`, `"OPENAI_BASE_URL":""`, `"provider":"none"`, `"provider":"claude-code"`} {
		if code, out := call(t, "PATCH", url, "", fmt.Sprintf(`{"baseRevision":%d,%s}`, i+1, patch), nil); code != http.StatusOK {
			t.Fatal(patch, code, out)
		}
	}
}

// An older store can hold the four job owner flags. No route returns, writes or clears them.
func TestOldOwnerFlagsAreIgnoredAndHidden(t *testing.T) {
	for _, owner := range []string{"go", "node"} {
		t.Run(owner, func(t *testing.T) {
			d := testutil.DB(t)
			testutil.StoreOldOwnerFlags(t, d, owner)
			hs := httptest.NewServer(New(Config{OperatorToken: "op"}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler())
			t.Cleanup(hs.Close)
			api := hs.URL + "/api/v1"
			want := map[string]any{"revision": float64(1), "settings": map[string]any{}}
			if code, out := call(t, "GET", api+"/settings", "", "", nil); code != http.StatusOK || !reflect.DeepEqual(out, want) {
				t.Fatalf("got %d %v, want %v", code, out, want)
			}
			code, out := call(t, "PATCH", api+"/settings", "", `{"baseRevision":1,"port":8787}`, nil)
			if code != http.StatusOK || !reflect.DeepEqual(out["settings"], map[string]any{"port": float64(8787)}) {
				t.Fatal(code, out)
			}
			for _, kind := range []string{"candles", "alerts", "bot", "news"} {
				for _, value := range []string{`"go"`, `"node"`, `null`} {
					body := `{"baseRevision":2,"jobOwner.` + kind + `":` + value + `}`
					if code, out := call(t, "PATCH", api+"/settings", "", body, nil); code != http.StatusBadRequest || out["code"] != "invalid_setting" {
						t.Fatal(body, code, out)
					}
				}
			}
			for _, method := range []string{"GET", "PUT"} {
				if code, _ := call(t, method, api+"/operator/job-owners", "op", `{"bot":"go"}`, nil); code != http.StatusNotFound {
					t.Fatalf("%s of the old owner route: %d, want 404", method, code)
				}
			}
			// The health route shows the bots, whatever the flag says.
			if code, out := call(t, "GET", api+"/health", "", "", nil); code != http.StatusOK || out["bots"] == nil || out["botModelCalls"] != false {
				t.Fatal(code, out)
			}
		})
	}
}

func TestBotModelCallsOnlyThroughTheOperatorRoute(t *testing.T) {
	pool := testutil.DB(t)
	srv := New(Config{OperatorToken: "op"}, queue.NewDB(pool), slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	url := hs.URL + "/api/v1/operator/bot-model-calls"
	stored := func() settings.Snapshot {
		t.Helper()
		snap, err := settings.Load(t.Context(), pool)
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	if code, out := call(t, "PATCH", hs.URL+"/api/v1/settings", "", `{"botModelCalls":true}`, nil); code != http.StatusBadRequest || out["code"] != "invalid_setting" {
		t.Fatal("settings route wrote botModelCalls:", code, out)
	}
	for _, token := range []string{"", "wrong"} {
		if code, _ := call(t, "PUT", url, token, `{"botModelCalls":true}`, nil); code != http.StatusUnauthorized {
			t.Fatalf("token %q: got %d, want 401", token, code)
		}
	}
	for _, body := range []string{`{}`, `null`, `{"botModelCalls":null}`, `{"botModelCalls":"1"}`, `{"botModelCalls":1}`, `{"botModelCalls":true,"jobOwner.bot":"go"}`, `{`} {
		if code, out := call(t, "PUT", url, "op", body, nil); code != http.StatusBadRequest {
			t.Fatal(body, code, out)
		}
	}
	if snap := stored(); snap.Revision != 0 || len(snap.Values) != 0 {
		t.Fatal("a refused request stored a value:", snap)
	}
	for _, on := range []bool{true, false} {
		body := `{"botModelCalls":false}`
		if on {
			body = `{"botModelCalls":true}`
		}
		code, out := call(t, "PUT", url, "op", body, nil)
		if code != http.StatusOK || out["botModelCalls"] != on || stored().Values["botModelCalls"] != on {
			t.Fatal(body, code, out, stored())
		}
	}
	if _, out := call(t, "GET", hs.URL+"/api/v1/settings", "", "", nil); len(out["settings"].(map[string]any)) != 0 {
		t.Fatal("botModelCalls visible on the settings route:", out)
	}
}

func TestSettingsRouteReturnsOnlyRevisionAndSettings(t *testing.T) {
	api := settingsServer(t)
	call(t, "PUT", api+"/operator/bot-model-calls", "op", `{"botModelCalls":true}`, nil)
	want := map[string]any{"revision": float64(1), "settings": map[string]any{}}
	if code, out := call(t, "GET", api+"/settings", "", "", nil); code != http.StatusOK || !reflect.DeepEqual(out, want) {
		t.Fatalf("got %d %v, want %v", code, out, want)
	}
}

func TestModelPriceRouteGivesThePriceOfTheLedger(t *testing.T) {
	d, start := filterStore(t)
	api := strings.TrimSuffix(start(""), "/settings")
	// the second own price has the name of a source
	if code, out := call(t, "PATCH", api+"/settings", "", `{"llmModelPrices":{"own/Model+1 &x":{"inputPerMTok":2,"outputPerMTok":3},"litellm":{"inputPerMTok":0,"outputPerMTok":0}}}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	for _, c := range []struct{ model, source, pricedAs string }{
		{"own/Model+1 &x", "own", "own/Model+1 &x"},
		{"litellm", "own", "litellm"},
		{"gpt-5.4-mini", "litellm", spend.LiteLLM},
		{"unknown-e2e-model", "careful", spend.MaxPriced},
		{strings.Repeat("ä", 200), "careful", spend.MaxPriced},
	} {
		code, out := call(t, "GET", api+"/model-price?model="+url.QueryEscape(c.model), "", "", nil)
		if code != http.StatusOK || out["source"] != c.source || len(out) != 3 {
			t.Fatal(c.model, code, out)
		}
		for field, tokens := range map[string][2]int64{"inputPerMTok": {1e6, 0}, "outputPerMTok": {0, 1e6}} {
			if err := spend.Record(t.Context(), d, spend.Call{CallSite: "chat", Provider: "openai", Model: c.model, PromptTokens: tokens[0], CompletionTokens: tokens[1]}); err != nil {
				t.Fatal(err)
			}
			var cost float64
			var pricedAs string
			if err := d.QueryRow(`SELECT cost_usd, priced_as FROM model_spend ORDER BY id DESC LIMIT 1`).Scan(&cost, &pricedAs); err != nil {
				t.Fatal(err)
			}
			if got, ok := out[field].(float64); !ok || math.Abs(got-cost) > 1e-9 || pricedAs != c.pricedAs {
				t.Fatalf("%s: the route gives %s %v, the ledger %v as %q", c.model, field, out[field], cost, pricedAs)
			}
		}
	}
	for _, query := range []string{"", "?model=", "?model=%20%09", "?model=" + strings.Repeat("a", 201)} {
		if code, out := call(t, "GET", api+"/model-price"+query, "", "", nil); code != http.StatusBadRequest || out["error"] != "model must be a name with 1 to 200 characters" {
			t.Fatal(query, code, out)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, "GET", api+"/model-price?model=a", "", "", nil); code != http.StatusInternalServerError {
		t.Fatal("a store that cannot be read:", code, out)
	}
}

func TestSettingsWriteNeedsTheCurrentBaseRevision(t *testing.T) {
	api := settingsServer(t)
	// Only a write at revision 0 may omit the base.
	if code, out := call(t, "PATCH", api+"/settings", "", `{"port":8787}`, nil); code != http.StatusOK || out["revision"] != float64(1) {
		t.Fatal(code, out)
	}
	if code, out := call(t, "PATCH", api+"/settings", "", `{"port":8788}`, nil); code != http.StatusBadRequest || out["code"] != "base_revision_required" {
		t.Fatal(code, out)
	}
	for _, base := range []string{`"4"`, `1.5`, `-1`, `null`, `1e19`, `9007199254740992`, `9223372036854775807`, `9223372036854775808`} {
		body := `{"baseRevision":` + base + `,"port":8788}`
		if code, out := call(t, "PATCH", api+"/settings", "", body, nil); code != http.StatusBadRequest || out["code"] != "invalid_setting" {
			t.Fatal(body, code, out)
		}
	}
	if code, out := call(t, "PATCH", api+"/settings", "", `{"baseRevision":1,"port":8789}`, nil); code != http.StatusOK || out["revision"] != float64(2) {
		t.Fatal(code, out)
	}
	// Any base other than revision 2 is now stale and stores nothing, including a patch that changes nothing.
	for _, body := range []string{`{"baseRevision":1,"port":9000}`, `{"baseRevision":1,"port":8789}`,
		`{"baseRevision":0,"port":9000}`, `{"baseRevision":4,"port":9000}`, `{"baseRevision":9007199254740991,"port":9000}`} {
		code, out := call(t, "PATCH", api+"/settings", "", body, nil)
		if code != http.StatusConflict || out["code"] != "stale_base_revision" || out["currentRevision"] != float64(2) {
			t.Fatal(body, code, out)
		}
	}
	_, out := call(t, "GET", api+"/settings", "", "", nil)
	if s, _ := out["settings"].(map[string]any); out["revision"] != float64(2) || s["port"] != float64(8789) {
		t.Fatal("stale write changed the settings:", out)
	}
	if code, out := call(t, "PATCH", api+"/settings", "", `{"baseRevision":2,"port":9000}`, nil); code != http.StatusOK || out["revision"] != float64(3) {
		t.Fatal(code, out)
	}
	// The operator route writes without a base above revision 0 and still raises the revision.
	if code, out := call(t, "PUT", api+"/operator/bot-model-calls", "op", `{"botModelCalls":true}`, nil); code != http.StatusOK || out["revision"] != float64(4) {
		t.Fatal(code, out)
	}
	code, out := call(t, "PATCH", api+"/settings", "", `{"baseRevision":3,"port":9001}`, nil)
	if code != http.StatusConflict || out["code"] != "stale_base_revision" || out["currentRevision"] != float64(4) {
		t.Fatal(code, out)
	}
}
