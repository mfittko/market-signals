package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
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
