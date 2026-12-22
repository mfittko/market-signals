package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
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

func TestSettingsRouteRefusesNULAndStoresNothing(t *testing.T) {
	api := settingsServer(t)
	if code, out := call(t, "PATCH", api+"/settings", "", `{"port":8787,"model":"m1"}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	_, before := call(t, "GET", api+"/settings", "", "", nil)
	for _, field := range []string{
		`"model":"a\u0000b"`,
		`"models":{"openai":"a\u0000"}`,
		`"llmModelPrices":{"a\u0000":{"inputPerMTok":1,"outputPerMTok":2}}`,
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

func TestJobOwnerFlagsOnlyThroughTheOperatorRoute(t *testing.T) {
	api := settingsServer(t)
	if code, out := call(t, "PATCH", api+"/settings", "", `{"jobOwner.bot":"go"}`, nil); code != http.StatusBadRequest {
		t.Fatal("settings route wrote a job owner flag:", code, out)
	}
	if code, _ := call(t, "PUT", api+"/operator/job-owners", "", `{"bot":"go"}`, nil); code != http.StatusUnauthorized {
		t.Fatal("operator route without token:", code)
	}
	if code, _ := call(t, "GET", api+"/operator/job-owners", "wrong", "", nil); code != http.StatusUnauthorized {
		t.Fatal("operator read with a wrong token:", code)
	}
	if code, out := call(t, "PUT", api+"/operator/job-owners", "op", `{"weather":"go"}`, nil); code != http.StatusBadRequest {
		t.Fatal("unknown job kind:", code, out)
	}
	code, out := call(t, "PUT", api+"/operator/job-owners", "op", `{"bot":"go"}`, nil)
	owners, _ := out["owners"].(map[string]any)
	if code != http.StatusOK || owners["bot"] != "go" || owners["news"] != "node" {
		t.Fatal(code, out)
	}
	code, out = call(t, "GET", api+"/operator/job-owners", "op", "", nil)
	if owners, _ = out["owners"].(map[string]any); code != http.StatusOK || owners["bot"] != "go" {
		t.Fatal(code, out)
	}
	_, out = call(t, "GET", api+"/settings", "", "", nil)
	if s, _ := out["settings"].(map[string]any); len(s) != 0 {
		t.Fatal("job owner flag visible on the settings route:", out)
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
	if code, out := call(t, "PUT", hs.URL+"/api/v1/operator/job-owners", "op", `{"botModelCalls":true}`, nil); code != http.StatusBadRequest {
		t.Fatal("job-owners route wrote botModelCalls:", code, out)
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

func TestSettingsRouteNamesTheJobOwners(t *testing.T) {
	api := settingsServer(t)
	for _, want := range []string{"node", "go", "node"} {
		if want == "go" {
			call(t, "PUT", api+"/operator/job-owners", "op", `{"bot":"go"}`, nil)
		}
		code, out := call(t, "GET", api+"/settings", "", "", nil)
		if owners, _ := out["owners"].(map[string]any); code != http.StatusOK || owners["bot"] != want || owners["alerts"] != "node" {
			t.Fatalf("want bot owner %s: %d %v", want, code, out)
		}
		if want == "go" {
			call(t, "PUT", api+"/operator/job-owners", "op", `{"bot":"node"}`, nil)
		}
	}
}

func TestSettingsRouteSaysWhetherAnEngineFileIsSet(t *testing.T) {
	for api, want := range map[string]bool{settingsServer(t): false, newFileEngine(t, `{}`).api: true} {
		if code, out := call(t, "GET", api+"/settings", "", "", nil); code != http.StatusOK || out["engineFile"] != want {
			t.Fatalf("want engineFile %t: %d %v", want, code, out)
		}
	}
}

// fileEngine is an engine whose settings route merges a posted patch into its settings file. A provider named
// "refused" answers 400 and writes nothing.
type fileEngine struct {
	api, path string
	db        *sql.DB
	log       *bytes.Buffer
}

func newFileEngine(t *testing.T, file string) *fileEngine {
	t.Helper()
	e := &fileEngine{path: filepath.Join(t.TempDir(), "settings.json"), db: testutil.DB(t), log: &bytes.Buffer{}}
	e.write(t, file)
	var inside atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/settings", func(w http.ResponseWriter, _ *http.Request) {
		b, _ := os.ReadFile(e.path)
		w.Write(b)
	})
	mux.HandleFunc("POST /api/settings", func(w http.ResponseWriter, r *http.Request) {
		if inside.Add(1) != 1 {
			t.Error("two settings saves reached the engine at the same time")
		}
		defer inside.Add(-1)
		var file, patch map[string]any
		b, _ := os.ReadFile(e.path)
		_ = json.Unmarshal(b, &file)
		_ = json.NewDecoder(r.Body).Decode(&patch)
		if patch["provider"] == "refused" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "provider must be known"})
			return
		}
		if file == nil { // the fixture of a broken file
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		maps.Copy(file, patch)
		b, _ = json.Marshal(file)
		_ = os.WriteFile(e.path, b, 0o600)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	eng := httptest.NewServer(mux)
	t.Cleanup(eng.Close)
	srv := New(Config{EngineURL: eng.URL, SettingsPath: e.path, OperatorToken: "op"}, queue.NewDB(e.db), slog.New(slog.NewTextHandler(e.log, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	e.api = hs.URL + "/api/v1"
	e.start(t)
	return e
}

func (e *fileEngine) write(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(e.path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
}

// start imports the file as an api start does.
func (e *fileEngine) start(t *testing.T) {
	t.Helper()
	if _, err := settings.Import(t.Context(), e.db, e.path); err != nil {
		t.Fatal(err)
	}
}

// save posts patch through the console proxy and returns the status and the revision header.
func (e *fileEngine) save(t *testing.T, patch string) (int, string) {
	t.Helper()
	res, err := http.Post(e.api+"/engine/settings", "application/json", strings.NewReader(patch))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	return res.StatusCode, res.Header.Get(settingsRevisionHeader)
}

func (e *fileEngine) stored(t *testing.T) settings.Snapshot {
	t.Helper()
	snap, err := settings.Load(t.Context(), e.db)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestEngineSaveReachesTheStoreBeforeTheAnswer(t *testing.T) {
	e := newFileEngine(t, `{"watchers":"WTICO/USD|M5","GNEWS_MODE":"off"}`)
	if code, rev := e.save(t, `{"GNEWS_MODE":"auto"}`); code != http.StatusOK || rev != "1 2" || e.stored(t).Values["GNEWS_MODE"] != "auto" {
		t.Fatal("save:", code, rev, e.stored(t))
	}
	if code, rev := e.save(t, `{"GNEWS_MODE":"auto"}`); code != http.StatusOK || rev != "2 2" || e.stored(t).Revision != 2 {
		t.Fatal("a save without a change:", code, rev, e.stored(t))
	}
	// The import rules stay: a key that the schema refuses keeps its stored value and is logged.
	e.write(t, `{"watchers":"WTICO/USD|M5","GNEWS_MODE":"auto","port":"bad"}`)
	if code, _ := e.save(t, `{"freshBars":3}`); code != http.StatusOK || e.stored(t).Values["freshBars"] != float64(3) || !strings.Contains(e.log.String(), "port") {
		t.Fatal("a skipped key:", code, e.stored(t), e.log)
	}
}

func TestRefusedEngineSaveImportsNothing(t *testing.T) {
	e := newFileEngine(t, `{"watchers":"WTICO/USD|M5"}`)
	e.write(t, `{"watchers":"XAU/USD|H1"}`) // a hand edit, which an import would copy
	for _, patch := range []string{`{"provider":"refused"}`, `{"bot":{}}`} {
		if code, rev := e.save(t, patch); code < 400 || rev != "" || e.stored(t).Values["watchers"] != "WTICO/USD|M5" || e.stored(t).Revision != 1 {
			t.Fatal(patch, code, rev, e.stored(t))
		}
	}
}

func TestFailedImportAfterAnEngineSaveIsLoggedAndTheSaveStands(t *testing.T) {
	e := newFileEngine(t, `{"watchers":"WTICO/USD|M5"}`)
	e.write(t, `{"OPENAI_API_KEY":"sk-SECRET"`)
	if code, rev := e.save(t, `{"TYPESAFE_API_KEY":"ts-SECRET"}`); code != http.StatusOK || rev != "" || e.stored(t).Revision != 1 {
		t.Fatal(code, rev, e.stored(t))
	}
	if !strings.Contains(e.log.String(), "settings import failed") || strings.Contains(e.log.String(), "SECRET") {
		t.Fatal("log:", e.log)
	}
}

func TestParallelEngineSavesAreImportedInTurn(t *testing.T) {
	e := newFileEngine(t, `{"freshBars":100}`)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if code, rev := e.save(t, fmt.Sprintf(`{"freshBars":%d}`, i)); code != http.StatusOK || rev == "" {
				t.Error(i, code, rev)
			}
		})
	}
	wg.Wait()
	var file map[string]any
	b, _ := os.ReadFile(e.path)
	if json.Unmarshal(b, &file) != nil || e.stored(t).Values["freshBars"] != file["freshBars"] || e.stored(t).Revision != 9 {
		t.Fatalf("store %v, file %s", e.stored(t), b)
	}
}

// A console save of the pair must count at once, else the next import could remove the pair of an enabled bot.
func TestGoBotIsEnabledOnlyWithThePairOfTheLastEngineSave(t *testing.T) {
	const off = `{"bots":{"WTICO/USD|M5":{"enabled":false,"allocationPct":50},"XAU/USD|H1":{"enabled":false}}}`
	e := newFileEngine(t, `{"watchers":"WTICO/USD|M5, XAU/USD|H1","bot":`+off+`}`)
	if code, out := call(t, "PUT", e.api+"/operator/job-owners", "op", `{"bot":"go"}`, nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	enable := func() (int, map[string]any) {
		return call(t, "PATCH", e.api+"/settings", "", fmt.Sprintf(`{"baseRevision":%d,"bot":%s}`, e.stored(t).Revision,
			strings.Replace(off, `"XAU/USD|H1":{"enabled":false}`, `"XAU/USD|H1":{"enabled":true}`, 1)), nil)
	}
	if code, _ := e.save(t, `{"watchers":"WTICO/USD|M5"}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if code, out := enable(); code != http.StatusConflict || out["code"] != "bot_needs_pair" {
		t.Fatal("enabled without its pair:", code, out)
	}
	if code, _ := e.save(t, `{"watchers":"WTICO/USD|M5, XAU/USD|H1"}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if code, out := enable(); code != http.StatusOK {
		t.Fatal(code, out)
	}
	before := e.stored(t)
	e.start(t)
	after := e.stored(t)
	bots := after.Values["bot"].(map[string]any)["bots"].(map[string]any)
	if !reflect.DeepEqual(after, before) || bots["XAU/USD|H1"].(map[string]any)["enabled"] != true || after.Values["watchers"] != "WTICO/USD|M5, XAU/USD|H1" {
		t.Fatalf("an api start changed the settings: %v, was %v", after, before)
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
	// The operator job-owner route writes without a base above revision 0 and still raises the revision.
	if code, out := call(t, "PUT", api+"/operator/job-owners", "op", `{"bot":"go"}`, nil); code != http.StatusOK || out["revision"] != float64(4) {
		t.Fatal(code, out)
	}
	code, out := call(t, "PATCH", api+"/settings", "", `{"baseRevision":3,"port":9001}`, nil)
	if code != http.StatusConflict || out["code"] != "stale_base_revision" || out["currentRevision"] != float64(4) {
		t.Fatal(code, out)
	}
}
