package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/golden"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// nodeRecheck is one case of runtime/testdata/recheck.json, frozen data that was recorded from recheckSignal of the
// Node engine. A case stores the first Bars of the file's shared candles.
type nodeRecheck struct {
	Name  string
	Input struct {
		Bars    int
		Signals []struct {
			Time, Kind, Signal string
			Price              *float64
			WinRate            *float64 `json:"win_rate"`
		}
		Snapshot   *string
		Latest     bool
		SignalTime string
		Override   *struct{ Prompt string }
		Providers  []string
		Replies    []struct {
			Status  int
			Content string
		}
	}
	Want struct {
		Requests []struct{ Body map[string]any }
		Result   *struct{ Verdict, Reason, PromptVersion string }
		Error    *string
		Rechecks []map[string]any
	}
}

const recheckURL = "/api/v1/recheck"

// recheckServer serves the api on a fresh store whose recheck route asks providers.
func recheckServer(t *testing.T, providers []runtime.FilterProvider) (*httptest.Server, *sql.DB) {
	t.Helper()
	st := queue.NewDB(testutil.DB(t))
	srv := New(Config{RecheckProviders: func(context.Context) ([]runtime.FilterProvider, error) { return providers, nil }},
		st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return hs, st.DB
}

func setAlertsOwner(t *testing.T, d *sql.DB, owner string) {
	t.Helper()
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): owner}, nil); err != nil {
		t.Fatal(err)
	}
}

func mustExec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func nodeTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// storedRows dumps the signals and signal_snapshots rows, so a test can prove a recheck left them as they were.
func storedRows(t *testing.T, d *sql.DB) string {
	t.Helper()
	var out string
	for _, q := range []string{
		`SELECT json_group_array(json_array(instrument, granularity, time, kind, signal, price, win_rate, verdict, reason, notified)) FROM (SELECT * FROM signals ORDER BY time, kind)`,
		`SELECT json_group_array(json_array(instrument, granularity, time, schema_version, snapshot, filter_verdict, filter_model, filter_prompt_hash, filter_prompt_version, context)) FROM signal_snapshots`,
	} {
		var s string
		if err := d.QueryRow(q).Scan(&s); err != nil {
			t.Fatal(err)
		}
		out += s
	}
	return out
}

func rechecks(t *testing.T, d *sql.DB) []map[string]any {
	t.Helper()
	rows, err := d.Query(`SELECT source_key, signal_time, instrument, granularity, at, verdict, reason, prompt_version FROM rechecks ORDER BY at, source_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var key, inst, gran, verdict string
		var sig, at time.Time
		var reason, version *string
		if err := rows.Scan(&key, &sig, &inst, &gran, &at, &verdict, &reason, &version); err != nil {
			t.Fatal(err)
		}
		out = append(out, map[string]any{"source_key": key, "signal_time": sig.UTC(), "instrument": inst, "granularity": gran, "at": at.UTC(),
			"verdict": verdict, "reason": reason, "prompt_version": version})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRecheckMatchesNode(t *testing.T) {
	data, err := os.ReadFile("../runtime/testdata/recheck.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Candles [][]any
		Cases   []nodeRecheck
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) != 12 {
		t.Fatalf("got %d Node cases", len(fixture.Cases))
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []map[string]any
			var sites []string
			var providers []runtime.FilterProvider
			models := []string{"recheck-model", "fallback-model"}
			for i, name := range c.Input.Providers {
				reply := c.Input.Replies[i]
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					mu.Lock()
					bodies = append(bodies, body)
					mu.Unlock()
					w.WriteHeader(reply.Status)
					if reply.Status == http.StatusOK {
						_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply.Content}}},
							"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}})
					} else {
						_, _ = io.WriteString(w, reply.Content)
					}
				}))
				t.Cleanup(srv.Close)
				cfg := runtime.ProviderConfig{Configured: true, BaseURL: srv.URL, APIKey: "test-key", Model: models[i]}
				gw := runtime.NewGateway(func(context.Context) (runtime.ProviderConfig, error) { return cfg, nil }, nil)
				gw.Record = func(_ context.Context, s runtime.SpendCall) error {
					mu.Lock()
					defer mu.Unlock()
					sites = append(sites, s.CallSite)
					return nil
				}
				providers = append(providers, runtime.FilterProvider{Name: name, Chat: gw})
			}
			hs, d := recheckServer(t, providers)
			ctx := t.Context()
			setAlertsOwner(t, d, "go")
			if _, _, err := settings.Write(ctx, d, settings.FromImport, map[string]any{"filterMaxCompletionTokens": 4096.0}, nil); err != nil {
				t.Fatal(err)
			}
			for _, k := range fixture.Candles[:c.Input.Bars] {
				mustExec(t, d, `INSERT INTO candles VALUES ('WTICO/USD','M5',$1,$2,$3,$4,$5,$6)`, db.TS(nodeTime(t, k[0].(string))), k[1], k[2], k[3], k[4], k[5])
			}
			for _, s := range c.Input.Signals {
				mustExec(t, d, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, win_rate) VALUES ('WTICO/USD','M5',$1,$2,$3,$4,$5)`,
					db.TS(nodeTime(t, s.Time)), s.Kind, s.Signal, s.Price, s.WinRate)
			}
			if c.Input.Snapshot != nil {
				mustExec(t, d, `INSERT INTO signal_snapshots (instrument, granularity, time, schema_version, snapshot, filter_verdict) VALUES ('WTICO/USD','M5',$1,1,$2,'alert')`,
					db.TS(nodeTime(t, c.Input.SignalTime)), *c.Input.Snapshot)
			}
			if o := c.Input.Override; o != nil {
				s, err := prompt.Save(ctx, d, "recheck", o.Prompt, "manual")
				if err == nil {
					_, err = prompt.SetActive(ctx, d, s.ID, true)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			before := storedRows(t, d)
			url := hs.URL + recheckURL
			if !c.Input.Latest {
				url += "?signal=" + c.Input.SignalTime
			}
			start := time.Now().UTC().Truncate(time.Millisecond)
			code, got := call(t, "POST", url, "", `{"instrument":"WTICO/USD","granularity":"M5","tz":"Europe/Berlin"}`, nil)

			if len(bodies) != len(c.Want.Requests) {
				t.Fatalf("got %d provider requests, want %d", len(bodies), len(c.Want.Requests))
			}
			billed := 0
			for i, want := range c.Want.Requests {
				if bodies[i]["temperature"] != 0.0 { // the one deliberate divergence from the engine
					t.Errorf("request %d temperature %v", i, bodies[i]["temperature"])
				}
				delete(bodies[i], "temperature")
				if g, w := userText(t, bodies[i]), userText(t, want.Body); g != w {
					t.Errorf("request %d user message differs from JSON.stringify:\n got %q\nwant %q", i, g, w)
				}
				b, _ := json.Marshal(want.Body)
				if err := golden.Match(bodies[i], b); err != nil {
					t.Errorf("request %d: %v", i, err)
				}
				if c.Input.Replies[i].Status == http.StatusOK {
					billed++
				}
			}
			if len(sites) != billed || (billed > 0 && sites[0] != "recheck") {
				t.Errorf("spend call sites %v, want %d recheck rows", sites, billed)
			}

			if after := storedRows(t, d); after != before {
				t.Errorf("the recheck changed a signal or snapshot row:\n%s\n%s", before, after)
			}
			stored := rechecks(t, d)
			if c.Want.Error != nil {
				// The gateway keeps no reply body, so its status error ends where the engine appends the body.
				msg, _ := got["error"].(string)
				if code != http.StatusBadGateway || got["ok"] != false || (msg != *c.Want.Error && !strings.HasPrefix(*c.Want.Error, msg+": ")) {
					t.Errorf("got %d %v, want 502 %q", code, got, *c.Want.Error)
				}
				if len(stored) != 0 {
					t.Errorf("a failed recheck stored %v", stored)
				}
				return
			}
			want := c.Want.Result
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(got["at"]))
			if code != 200 || got["ok"] != true || got["verdict"] != want.Verdict || got["reason"] != want.Reason || got["promptVersion"] != want.PromptVersion ||
				at.Before(start) || at.After(time.Now()) || !strings.HasSuffix(fmt.Sprint(got["at"]), "Z") || len(fmt.Sprint(got["at"])) != 24 {
				t.Fatalf("got %d %v, want %+v", code, got, *want)
			}
			if len(stored) != 1 || len(c.Want.Rechecks) != 1 {
				t.Fatalf("stored %v, Node stored %v", stored, c.Want.Rechecks)
			}
			s, n := stored[0], c.Want.Rechecks[0]
			if !strings.HasPrefix(s["source_key"].(string), "go:recheck:") || !s["at"].(time.Time).Equal(at) ||
				!s["signal_time"].(time.Time).Equal(nodeTime(t, n["signal_time"].(string))) || s["instrument"] != n["instrument"] ||
				s["granularity"] != n["granularity"] || s["verdict"] != n["verdict"] || *s["reason"].(*string) != n["reason"] ||
				*s["prompt_version"].(*string) != n["prompt_version"] {
				t.Errorf("stored %v, Node stored %v", s, n)
			}
		})
	}
}

// userText returns the raw JSON user message of a request body.
func userText(t *testing.T, body map[string]any) string {
	t.Helper()
	msg := body["messages"].([]any)[1].(map[string]any)
	raw := msg["content"].(string)
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("user message is not JSON: %v", err)
	}
	return raw
}

func TestRecheckRoute(t *testing.T) {
	var asked []string
	reply := runtime.FilterProvider{Name: "openai", Chat: chatReply(func(user string) string {
		asked = append(asked, user)
		return `{"verdict":"valid","reason":"holds"}`
	})}
	hs, d := recheckServer(t, []runtime.FilterProvider{reply})
	body := `{"instrument":"WTICO/USD","granularity":"M5","tz":"Europe/Berlin"}`
	post := func(query, body string, hdr map[string]string) (int, map[string]any) {
		t.Helper()
		return call(t, "POST", hs.URL+recheckURL+query, "", body, hdr)
	}
	expect := func(name string, code int, got map[string]any, wantCode int, wantErr string) {
		t.Helper()
		if code != wantCode || got["ok"] != false || got["error"] != wantErr {
			t.Errorf("%s: got %d %v, want %d %q", name, code, got, wantCode, wantErr)
		}
	}

	// Owner unset, then node: the route refuses before it reads a signal or asks a model.
	code, got := post("", body, nil)
	expect("owner unset", code, got, http.StatusConflict, "the engine owns rechecks until jobOwner.alerts is go")
	setAlertsOwner(t, d, "node")
	mustExec(t, d, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES
		('WTICO/USD','M5','2026-10-06T07:00:00.000000Z','supertrend-flip','sell',80),
		('WTICO/USD','M5','2026-10-06T08:00:00.000000Z','supertrend-flip','buy',79),
		('WTICO/USD','M5','2026-10-06T08:30:00.000000Z','volume-impulse','buy',79.5),
		('OTHER/USD','M5','2026-10-06T09:00:00.000000Z','supertrend-flip','sell',10)`)
	mustExec(t, d, `INSERT INTO candles VALUES ('WTICO/USD','M5','2026-10-06T07:55:00.000000Z',79,79,79,79,1),
		('WTICO/USD','M5','2026-10-06T08:00:00.000000Z',79,79.2,78.9,79,NULL), ('WTICO/USD','M5','2026-10-06T08:05:00.000000Z',79,79.8,79,79.79,3)`)
	code, got = post("", body, nil)
	expect("owner node", code, got, http.StatusConflict, "the engine owns rechecks until jobOwner.alerts is go")
	if n := len(rechecks(t, d)); n != 0 || len(asked) != 0 {
		t.Fatalf("a refused recheck stored %d rows and asked %d times", n, len(asked))
	}
	setAlertsOwner(t, d, "go")

	for _, bad := range []string{`{"granularity":"M5","tz":"Europe/Berlin"}`, `{"instrument":"WTICO/USD","granularity":"X5","tz":"Europe/Berlin"}`,
		`{"instrument":"WTICO/USD","granularity":"M5"}`, `{"instrument":"WTICO/USD","granularity":"M5","tz":"Mars/Base"}`,
		`{"instrument":"WTICO/USD","granularity":"M5","tz":"Local"}`} {
		code, got = post("", bad, nil)
		expect(bad, code, got, http.StatusBadRequest, "instrument, granularity and tz are required")
	}
	if code, _ = post("", `{`, nil); code != http.StatusBadRequest {
		t.Errorf("malformed body: %d", code)
	}
	if code, _ = post("", body, map[string]string{"Origin": "https://evil.example"}); code != http.StatusForbidden {
		t.Errorf("cross-origin recheck: %d", code)
	}
	code, got = post("?signal=2026-10-06T08:30:00.000000000Z", body, nil)
	expect("impulse", code, got, http.StatusBadRequest, "impulse signals are not recheckable")
	code, got = post("?signal=2026-10-06T08:10:00Z", body, nil)
	expect("unknown time", code, got, http.StatusNotFound, "unknown signal '2026-10-06T08:10:00Z' for this view")
	code, got = post("?signal=yesterday", body, nil)
	expect("unparsable time", code, got, http.StatusNotFound, "unknown signal 'yesterday' for this view")
	code, got = post("", `{"instrument":"BRENT/USD","granularity":"M5","tz":"Europe/Berlin"}`, nil)
	expect("no signal", code, got, http.StatusNotFound, "no signal recorded for this view yet")
	if n := len(rechecks(t, d)); n != 0 || len(asked) != 0 {
		t.Fatalf("a refused recheck stored %d rows and asked %d times", n, len(asked))
	}

	// The latest flip is the 08:00 buy, whose NULL volume bar sends a null volume; the impulse after it is no flip.
	before := storedRows(t, d)
	code, got = post("", body, nil)
	if code != 200 || got["verdict"] != "valid" || got["reason"] != "holds" || got["promptVersion"] != "builtin" {
		t.Fatalf("latest: %d %v", code, got)
	}
	want := `{"flip":{"time":"06/10 10:00","timezone":"Europe/Berlin","side":"buy","price":79},"axisSnapshotAtFlip":null,` +
		`"priceSince":[{"t":"10:00","o":79,"h":79.2,"l":78.9,"c":79,"v":null},{"t":"10:05","o":79,"h":79.8,"l":79,"c":79.79,"v":3}],` +
		`"excursion":{"currentPct":1,"maxFavorablePct":1,"maxAdversePct":0}}`
	if len(asked) != 1 || asked[0] != want {
		t.Fatalf("payload %v\nwant %s", asked, want)
	}
	// An explicit time selects the older sell flip, in any time form the engine writes.
	if code, got = post("?signal=2026-10-06T07:00:00.000Z", body, nil); code != 200 {
		t.Fatalf("explicit: %d %v", code, got)
	}
	if !strings.HasPrefix(asked[1], `{"flip":{"time":"06/10 09:00","timezone":"Europe/Berlin","side":"sell","price":80}`) {
		t.Fatalf("explicit payload %s", asked[1])
	}
	stored := rechecks(t, d)
	if len(stored) != 2 || storedRows(t, d) != before || stored[0]["source_key"] == stored[1]["source_key"] {
		t.Fatalf("stored %v", stored)
	}
	// Two rechecks in one millisecond order by their random keys, so compare the set of flip hours.
	hours := []int{stored[0]["signal_time"].(time.Time).Hour(), stored[1]["signal_time"].(time.Time).Hour()}
	slices.Sort(hours)
	if !slices.Equal(hours, []int{7, 8}) {
		t.Fatalf("signal hours %v", hours)
	}
}

func TestRecheckWithoutProviders(t *testing.T) {
	for name, src := range map[string]func(context.Context) ([]runtime.FilterProvider, error){
		"none":  nil,
		"empty": func(context.Context) ([]runtime.FilterProvider, error) { return nil, nil },
		"error": func(context.Context) ([]runtime.FilterProvider, error) { return nil, fmt.Errorf("settings changed") },
	} {
		t.Run(name, func(t *testing.T) {
			st := queue.NewDB(testutil.DB(t))
			hs := httptest.NewServer(New(Config{RecheckProviders: src}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
			t.Cleanup(hs.Close)
			setAlertsOwner(t, st.DB, "go")
			mustExec(t, st.DB, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD','M5','2026-10-06T08:00:00.000000Z','supertrend-flip','buy',79)`)
			code, got := call(t, "POST", hs.URL+recheckURL, "", `{"instrument":"WTICO/USD","granularity":"M5","tz":"UTC"}`, nil)
			// A provider lookup failure is an internal read failure; no provider is the model's 502.
			wantCode, want := http.StatusBadGateway, "no LLM provider configured"
			if name == "error" {
				wantCode, want = http.StatusInternalServerError, "internal error"
			}
			if code != wantCode || got["error"] != want || len(rechecks(t, st.DB)) != 0 {
				t.Fatalf("got %d %v", code, got)
			}
		})
	}
}

// An owner rollback to node during the model call stores no recheck row.
func TestRecheckOwnerRollbackDuringModelCall(t *testing.T) {
	var d *sql.DB
	reply := runtime.FilterProvider{Name: "openai", Chat: chatReply(func(string) string {
		setAlertsOwner(t, d, "node")
		return `{"verdict":"valid","reason":"holds"}`
	})}
	hs, d := recheckServer(t, []runtime.FilterProvider{reply})
	setAlertsOwner(t, d, "go")
	mustExec(t, d, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD','M5','2026-10-06T08:00:00.000000Z','supertrend-flip','buy',79)`)
	code, got := call(t, "POST", hs.URL+recheckURL, "", `{"instrument":"WTICO/USD","granularity":"M5","tz":"UTC"}`, nil)
	if code != http.StatusConflict || got["error"] != "the engine owns rechecks until jobOwner.alerts is go" || len(rechecks(t, d)) != 0 {
		t.Fatalf("got %d %v, stored %v", code, got, rechecks(t, d))
	}
}

// chatReply is a gateway model that answers each user message with reply(user) and never reaches the network.
func chatReply(reply func(user string) string) *runtime.Gateway {
	gw := runtime.NewGateway(func(context.Context) (runtime.ProviderConfig, error) {
		return runtime.ProviderConfig{Configured: true, BaseURL: "https://model.invalid", Model: "test"}, nil
	}, nil)
	gw.Record = func(context.Context, runtime.SpendCall) error { return nil }
	gw.HTTP.Transport = speechStub(func(r *http.Request) *http.Response {
		var req struct{ Messages []struct{ Content string } }
		_ = json.NewDecoder(r.Body).Decode(&req)
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": reply(req.Messages[1].Content)}}}})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}
	})
	return gw
}
