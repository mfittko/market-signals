package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/golden"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// nodeFlip is one case of testdata/filter.json, frozen data that was recorded from processSignal of the Node engine.
type nodeFlip struct {
	Name  string
	Input struct {
		Candles [][]any
		History []struct {
			Time              time.Time
			Signal            string
			Price, OutcomePct *float64
			Verdict           *string
		}
		Notes         string
		Memories      *string
		Sentinel      json.RawMessage // raw, so the payload keeps the engine's key order
		PromptVersion any
		Providers     []string
		Replies       []struct {
			Status         int
			Content, Error string // Error: the request leaves, then the transport fails with this text
		}
	}
	Want struct {
		Requests []struct{ Body map[string]any }
		Row      json.RawMessage
		Snapshot json.RawMessage
		Push     *struct{ Message, DeepLink string }
	}
}

func nodeFlips(t *testing.T) []nodeFlip {
	data, err := os.ReadFile("testdata/filter.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []nodeFlip
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func (c nodeFlip) input(t *testing.T) FlipInput {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	in := FlipInput{Instrument: "WTICO/USD", Granularity: "M5", Notes: c.Input.Notes,
		Settings: map[string]any{"consoleUrl": "https://desk.example/"}, Location: zone}
	in.Sentinel = c.Input.Sentinel
	if c.Input.Memories != nil {
		in.Memories = *c.Input.Memories
	}
	for _, k := range c.Input.Candles {
		at, err := time.Parse(time.RFC3339Nano, k[0].(string))
		if err != nil {
			t.Fatal(err)
		}
		in.Candles = append(in.Candles, marketdata.Candle{Time: at, Open: k[1].(float64), High: k[2].(float64),
			Low: k[3].(float64), Close: k[4].(float64), Volume: k[5].(float64), Complete: true})
	}
	for _, h := range c.Input.History {
		in.History = append(in.History, alert.Signal{Time: h.Time, Signal: h.Signal, Price: h.Price, Verdict: h.Verdict, OutcomePct: h.OutcomePct})
	}
	return in
}

// unwrapUser decodes the JSON user message in place, so the rest of the request compares by value. It returns
// the raw message text.
func unwrapUser(t *testing.T, body map[string]any) string {
	msg := body["messages"].([]any)[1].(map[string]any)
	raw := msg["content"].(string)
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("user message is not JSON: %v", err)
	}
	msg["content"] = v
	return raw
}

func TestFilterMatchesNode(t *testing.T) {
	cases := nodeFlips(t)
	if len(cases) != 11 {
		t.Fatalf("got %d Node cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			in := c.input(t)
			if len(c.Want.Requests) > 0 {
				// An override replaces only the rules; the store appends the verdict instructions.
				system := c.Want.Requests[0].Body["messages"].([]any)[0].(map[string]any)["content"].(string)
				if c.Input.PromptVersion != "builtin" {
					s, err := prompt.Save(ctx, d, "filter", strings.TrimSuffix(system, ` Reply JSON: {"alert": boolean, "reason": "<max 90 chars>"}.`), "manual")
					if err == nil {
						_, err = prompt.SetActive(ctx, d, s.ID, true)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				gates, err := prompt.List(ctx, d)
				if err != nil {
					t.Fatal(err)
				}
				in.System, in.PromptVersion = gates["filter"].Prompt, gates["filter"].PromptVersion
				if in.System != system || golden.Match(in.PromptVersion, mustJSON(t, c.Input.PromptVersion)) != nil {
					t.Fatalf("prompt store gives %q v%v", in.System, in.PromptVersion)
				}
			}
			var mu sync.Mutex
			var bodies []map[string]any
			var spend []SpendCall
			models := []string{"filter-model", "fallback-model"}
			for i, name := range c.Input.Providers {
				reply := c.Input.Replies[i]
				if reply.Error != "" {
					// The gateway cannot fail with a chosen transport text, so this provider records the request
					// in its wire form and fails like a rejected fetch.
					in.Providers = append(in.Providers, FilterProvider{Name: name, Chat: chatFunc(func(_ context.Context, req map[string]any) (map[string]any, usage, error) {
						req["model"] = models[i]
						var body map[string]any
						if err := json.Unmarshal(mustJSON(t, req), &body); err != nil {
							t.Fatal(err)
						}
						mu.Lock()
						bodies = append(bodies, body)
						mu.Unlock()
						return nil, usage{Model: models[i]}, errors.New(reply.Error)
					})})
					continue
				}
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
					}
				}))
				t.Cleanup(srv.Close)
				cfg := ProviderConfig{Configured: true, BaseURL: srv.URL, APIKey: "test-key", Model: models[i]}
				gw := NewGateway(func(context.Context) (ProviderConfig, error) { return cfg, nil }, nil)
				gw.Record = func(_ context.Context, s SpendCall) error {
					mu.Lock()
					defer mu.Unlock()
					spend = append(spend, s)
					return nil
				}
				in.Providers = append(in.Providers, FilterProvider{Name: name, Chat: gw})
			}

			got, err := DecideFlip(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			if len(bodies) != len(c.Want.Requests) {
				t.Fatalf("got %d provider requests, want %d", len(bodies), len(c.Want.Requests))
			}
			billed := 0
			for i, want := range c.Want.Requests {
				if bodies[i]["temperature"] != 0.0 { // the one deliberate divergence from the engine
					t.Errorf("request %d temperature %v", i, bodies[i]["temperature"])
				}
				delete(bodies[i], "temperature")
				if g, w := unwrapUser(t, bodies[i]), unwrapUser(t, want.Body); g != w {
					t.Errorf("request %d user message differs from JSON.stringify:\n got %q\nwant %q", i, g, w)
				}
				if err := golden.Match(bodies[i], mustJSON(t, want.Body)); err != nil {
					t.Errorf("request %d: %v", i, err)
				}
				if c.Input.Replies[i].Status == http.StatusOK {
					billed++
				}
			}
			for _, s := range spend {
				if s.CallSite != "alert_filter" {
					t.Errorf("spend call site %q", s.CallSite)
				}
			}
			if len(spend) != billed {
				t.Errorf("got %d spend rows, want one per answered call (%d)", len(spend), billed)
			}
			row := map[string]any{"verdict": got.Row.Verdict, "reason": got.Row.Reason, "notified": got.Row.Notified, "price": got.Row.Price, "win_rate": got.Row.WinRate}
			if err := golden.Match(row, c.Want.Row); err != nil {
				t.Errorf("row: %v", err)
			}
			s := got.Snapshot
			snap := map[string]any{"snapshot": s.Snapshot, "filter_verdict": s.Verdict, "filter_model": s.Model, "filter_prompt_hash": s.PromptHash, "filter_prompt_version": s.PromptVersion}
			if err := golden.Match(snap, c.Want.Snapshot); err != nil {
				t.Errorf("snapshot: %v", err)
			}
			if want := c.Want.Push; want == nil || got.Event == nil {
				if (want == nil) != (got.Event == nil) {
					t.Fatalf("push %+v, event %+v", want, got.Event)
				}
				return
			}
			ev := got.Event
			// The engine links its stored time text; the console reads both forms of the same bar instant.
			link := strings.Replace(c.Want.Push.DeepLink, ".000000000Z", "Z", 1)
			if ev.Message != c.Want.Push.Message || ev.DeepLink != link || ev.Kind != "supertrend-flip" || ev.Timeframe != "M5" ||
				ev.Instrument != "WTICO/USD" || !ev.BarTime.Equal(got.Row.Time) {
				t.Errorf("event %+v, want %+v", ev, c.Want.Push)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type chatFunc func(ctx context.Context, req map[string]any) (map[string]any, usage, error)

func (f chatFunc) Chat(ctx context.Context, req map[string]any) (map[string]any, usage, error) {
	return f(ctx, req)
}

func replying(s string) chatFunc {
	return func(context.Context, map[string]any) (map[string]any, usage, error) {
		return map[string]any{"content": s}, usage{Model: "m"}, nil
	}
}

func failing(err error) chatFunc {
	return func(context.Context, map[string]any) (map[string]any, usage, error) {
		return nil, usage{Model: "m"}, err
	}
}

func TestFilterFailures(t *testing.T) {
	status := &ModelError{Provider: "https://compat.example/v1/chat/completions", Reason: ReasonProvider, Status: 500}
	var req map[string]any
	capture := func(ctx context.Context, r map[string]any) (map[string]any, usage, error) {
		req = r
		return replying(`{"alert":true,"reason":5}`)(ctx, r)
	}
	for _, tc := range []struct {
		name      string
		providers []Chatter
		reason    string // "" is a null reason
		message   string // the message suffix after "win rate 100%"
	}{
		// The engine's own texts, so its classifyFilterError reads "HTTP 5xx" and "timeout" from the stored reason.
		{"status failure without fallback", []Chatter{failing(status)}, "filter error: openai HTTP 500", ""},
		{"timeout without fallback", []Chatter{failing(&ModelError{Provider: status.Provider, Reason: ReasonTimeout})},
			"filter error: The operation was aborted due to timeout", ""},
		{"transport failure without fallback", []Chatter{failing(&ModelError{Provider: status.Provider, Reason: ReasonProvider, Err: errors.New("connection reset")})},
			"filter error: fetch failed", ""},
		{"unlabelled fallback failure", []Chatter{failing(status), failing(errors.New("connection refused by the peer host"))},
			"filter error: both failed (a+b) [other]: connection refused by th", ""},
		{"timeout label", []Chatter{replying("no json"), failing(&ModelError{Reason: ReasonTimeout})},
			"filter error: both failed (a+b) [timeout]", ""},
		{"server error label", []Chatter{replying("no json"), failing(&ModelError{Provider: status.Provider, Reason: ReasonProvider, Status: 503})},
			"filter error: both failed (a+b) [server error]", ""},
		{"overloaded label", []Chatter{failing(status), failing(&ModelError{Provider: status.Provider, Reason: ReasonProvider, Status: 529})},
			"filter error: both failed (a+b) [overloaded]", ""},
		{"no answer label", []Chatter{failing(status), replying("{}")}, "filter error: both failed (a+b) [no answer]", ""},
		{"non-string reason", []Chatter{chatFunc(capture)}, "", ""},
		{"fallback after unparsable verdict", []Chatter{replying(`{"alert": tru}`), replying(`{"alert":false,"reason":"x"}`)}, "x [fallback: b]", "suppressed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := nodeFlips(t)[0].input(t)
			in.Settings["filterMaxCompletionTokens"] = 2048.0
			for i, p := range tc.providers {
				in.Providers = append(in.Providers, FilterProvider{Name: []string{"a", "b"}[i], Chat: p})
			}
			d, err := DecideFlip(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			// The input sets no prompt version, and the snapshot keeps it null.
			if s := d.Snapshot; s == nil || s.PromptHash == nil || s.PromptVersion != nil {
				t.Fatalf("snapshot provenance %+v", s)
			}
			if tc.reason == "" {
				if d.Row.Reason != nil || d.Event == nil || !strings.HasSuffix(d.Event.Message, "win rate 100%") || req["max_completion_tokens"] != 2048.0 {
					t.Fatalf("got %+v %+v, request %v", d.Row, d.Event, req["max_completion_tokens"])
				}
				return
			}
			want := tc.reason
			if d.Row.Reason == nil || *d.Row.Reason != want {
				t.Fatalf("reason %v, want %q", d.Row.Reason, want)
			}
			if tc.message == "suppressed" {
				if d.Event != nil || *d.Row.Verdict != "suppress" || d.Row.Notified != 0 {
					t.Fatalf("want suppression: %+v %+v", d.Row, d.Event)
				}
				return
			}
			if d.Event == nil || *d.Row.Verdict != "alert" || !strings.HasSuffix(d.Event.Message, "win rate 100% — "+want) {
				t.Fatalf("want a fail-open alert: %+v %+v", d.Row, d.Event)
			}
		})
	}
}

// The engine's verdictMaxTokens reads the setting with Number() and keeps it only when finite and above 0.
func TestFilterTokenSettingCoercion(t *testing.T) {
	for _, tc := range []struct {
		setting any
		want    float64
	}{
		{32768.0, 32768}, {"32768", 32768}, {" 32768 ", 32768},
		{"abc", 16384}, {"", 16384}, {"0", 16384}, {"-5", 16384}, {"Infinity", 16384},
	} {
		var req map[string]any
		in := nodeFlips(t)[0].input(t)
		in.Settings["filterMaxCompletionTokens"] = tc.setting
		in.Providers = []FilterProvider{{Name: "a", Chat: chatFunc(func(ctx context.Context, r map[string]any) (map[string]any, usage, error) {
			req = r
			return replying(`{"alert":true,"reason":"x"}`)(ctx, r)
		})}}
		if _, err := DecideFlip(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		if req["max_completion_tokens"] != tc.want {
			t.Errorf("setting %q: max_completion_tokens %v, want %v", tc.setting, req["max_completion_tokens"], tc.want)
		}
	}
}

func TestFilterSharedLimit(t *testing.T) {
	limit, floor := filterLimit, fallbackFloor
	t.Cleanup(func() { filterLimit, fallbackFloor = limit, floor })
	var primaryDeadline, fallbackDeadline time.Time
	hang := chatFunc(func(ctx context.Context, _ map[string]any) (map[string]any, usage, error) {
		primaryDeadline, _ = ctx.Deadline()
		<-ctx.Done()
		return nil, usage{}, &ModelError{Reason: ReasonTimeout}
	})
	fallbacks := 0
	fallback := chatFunc(func(ctx context.Context, _ map[string]any) (map[string]any, usage, error) {
		fallbacks++
		fallbackDeadline, _ = ctx.Deadline()
		return map[string]any{"content": `{"alert":true,"reason":"ok"}`}, usage{}, nil
	})

	// The primary uses the whole limit, so less than the floor remains: the fallback is skipped and the alert
	// fails open.
	filterLimit, fallbackFloor = 200*time.Millisecond, 100*time.Millisecond
	in := nodeFlips(t)[0].input(t)
	in.Providers = []FilterProvider{{"a", hang}, {"b", fallback}}
	d, err := DecideFlip(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if fallbacks != 0 || d.Event == nil || *d.Row.Reason != "filter error: The operation was aborted due to timeout" {
		t.Fatalf("fallbacks=%d %+v", fallbacks, d.Row)
	}

	// A fast primary failure leaves almost the whole limit, and the fallback keeps the primary's deadline.
	// The long limit keeps a slow race-detector run far above the floor.
	filterLimit = time.Minute
	in.Providers[0].Chat = chatFunc(func(ctx context.Context, _ map[string]any) (map[string]any, usage, error) {
		primaryDeadline, _ = ctx.Deadline()
		return nil, usage{}, errors.New("down")
	})
	if d, err = DecideFlip(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if fallbacks != 1 || primaryDeadline.IsZero() || !fallbackDeadline.Equal(primaryDeadline) || *d.Row.Reason != "ok [fallback: b]" {
		t.Fatalf("fallbacks=%d primary deadline %v, fallback deadline %v: %+v", fallbacks, primaryDeadline, fallbackDeadline, d.Row)
	}
}

func TestFilterCallerDeadlineBoundsTheLimit(t *testing.T) {
	floor := fallbackFloor
	t.Cleanup(func() { fallbackFloor = floor })
	// The caller leaves less than the floor of the 90 s limit, so a fast primary failure skips the fallback.
	fallbackFloor = time.Minute
	end := time.Now().Add(30 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), end)
	defer cancel()
	var seen time.Time
	in := nodeFlips(t)[0].input(t)
	in.Providers = []FilterProvider{{"a", chatFunc(func(ctx context.Context, _ map[string]any) (map[string]any, usage, error) {
		seen, _ = ctx.Deadline()
		return nil, usage{}, errors.New("down")
	})}, {"b", chatFunc(func(context.Context, map[string]any) (map[string]any, usage, error) {
		t.Error("the fallback ran past the caller deadline")
		return nil, usage{}, nil
	})}}
	d, err := DecideFlip(ctx, in)
	if err != nil || !seen.Equal(end) || d.Event == nil || *d.Row.Reason != "filter error: down" {
		t.Fatalf("deadline %v, want %v: %+v %v", seen, end, d.Row, err)
	}
}

func TestFilterPayloadText(t *testing.T) {
	in := nodeFlips(t)[0].input(t)
	in.Sentinel = json.RawMessage{} // empty drops the key, as nil does
	// Rounded returns -0.1, -0.2 and +0.3 sum to a tiny negative that rounds to a negative zero.
	flips := []indicator.Flip{{Index: 1, Signal: "buy", Price: 100}, {Index: 2, Signal: "sell", Price: 99.9},
		{Index: 3, Signal: "buy", Price: 100.0998}, {Index: 4, Signal: "sell", Price: 100.4001}}
	s, err := filterPayload(in, flips[3], flips, indicator.STBar{Valid: true, Trend: "down", Value: 80}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, `"totalReturnPct":0,`) || strings.Contains(s, `"sentinel"`) {
		t.Fatalf("payload %s", s)
	}
	// The engine sends sentinel || undefined, so a JSON null sentinel drops the key as well.
	in.Sentinel = json.RawMessage("null")
	if s, err = filterPayload(in, flips[3], flips, indicator.STBar{Valid: true, Trend: "down", Value: 80}, nil); err != nil || strings.Contains(s, `"sentinel"`) {
		t.Fatalf("null sentinel payload %s, %v", s, err)
	}
	in.Sentinel = json.RawMessage(`{"headline":"x"}`)
	if s, err = filterPayload(in, flips[3], flips, indicator.STBar{Valid: true, Trend: "down", Value: 80}, nil); err != nil || !strings.Contains(s, `"sentinel":{"headline":"x"}`) {
		t.Fatalf("sentinel payload %s, %v", s, err)
	}
	// An all-zero volume window has no average, so avg20 and ratio are null as in buildFilterPayload.
	for i := range in.Candles {
		in.Candles[i].Volume = 0
	}
	if s, err = filterPayload(in, flips[3], flips, indicator.STBar{Valid: true, Trend: "down", Value: 80}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, `"volumeContext":{"flipVolume":0,"avg20":null,"ratio":null}`) {
		t.Fatalf("payload %s", s)
	}
}

func TestJSSliceCutsASurrogatePair(t *testing.T) {
	if got := jsSlice("a\U0001F600", 2); got != "a�" {
		t.Fatalf("got %q", got)
	}
}

func TestFilterCancelledCallerGetsNoDecision(t *testing.T) {
	for _, n := range []int{1, 2} {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		primary := chatFunc(func(context.Context, map[string]any) (map[string]any, usage, error) {
			calls++
			cancel()
			return nil, usage{}, errors.New("request aborted")
		})
		in := nodeFlips(t)[0].input(t)
		in.Providers = []FilterProvider{{"a", primary}, {"b", chatFunc(func(context.Context, map[string]any) (map[string]any, usage, error) {
			calls++
			return map[string]any{"content": `{"alert":true}`}, usage{}, nil
		})}}[:n]
		d, err := DecideFlip(ctx, in)
		// A cancelled caller gets the cancellation, never a fail-open alert, and the fallback is not asked.
		if !errors.Is(err, context.Canceled) || calls != 1 || d.Event != nil || d.Row.Verdict != nil {
			t.Fatalf("%d providers: err %v, calls %d, %+v", n, err, calls, d)
		}
	}
}

func TestFilterPayloadErrorFailsOpen(t *testing.T) {
	in := nodeFlips(t)[0].input(t)
	in.Sentinel = json.RawMessage("{") // JSON cannot encode it
	in.System, in.PromptVersion = "rules", 7
	in.Providers = []FilterProvider{{"a", chatFunc(func(context.Context, map[string]any) (map[string]any, usage, error) {
		t.Error("a payload error reached the provider")
		return nil, usage{}, nil
	})}}
	d, err := DecideFlip(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if d.Event == nil || *d.Row.Verdict != "alert" || !strings.HasPrefix(*d.Row.Reason, "filter error: json: error calling MarshalJSON") {
		t.Fatalf("want a fail-open alert: %+v %+v", d.Row, d.Event)
	}
	// The prompt provenance is recorded whether or not the call happened; no call names no model.
	if s := d.Snapshot; s.PromptHash == nil || *s.PromptHash != "6c621d1a" || s.PromptVersion == nil || *s.PromptVersion != "7" || s.Model != nil {
		t.Fatalf("snapshot provenance %+v", s)
	}
}

func TestFilterSpendUnrecordedAsksNoFallback(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": `{"alert":true}`}}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5}})
	}))
	t.Cleanup(primary.Close)
	gw := NewGateway(func(context.Context) (ProviderConfig, error) {
		return ProviderConfig{Configured: true, BaseURL: primary.URL, APIKey: "k", Model: "m"}, nil
	}, nil)
	gw.Record = func(context.Context, SpendCall) error { return errors.New("disk full") }
	fallback := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the fallback was asked after the primary's spend went unrecorded")
	}))
	t.Cleanup(fallback.Close)
	fgw := NewGateway(func(context.Context) (ProviderConfig, error) {
		return ProviderConfig{Configured: true, BaseURL: fallback.URL, APIKey: "k", Model: "f"}, nil
	}, nil)
	fgw.Record = func(context.Context, SpendCall) error { return nil }
	in := nodeFlips(t)[0].input(t)
	in.Providers = []FilterProvider{{"a", gw}, {"b", fgw}}
	d, err := DecideFlip(t.Context(), in)
	if err != nil || d.Event == nil || !strings.HasPrefix(*d.Row.Reason, "filter error: model gateway: spend_unrecorded") {
		t.Fatalf("%+v %v", d.Row, err)
	}
}

func TestFilterNeedsALocation(t *testing.T) {
	in := nodeFlips(t)[0].input(t)
	in.Location = nil
	if _, err := DecideFlip(t.Context(), in); err == nil || err.Error() != "flip input has no location" {
		t.Fatalf("got %v", err)
	}
}

func TestFilterCapReachedAsksNoProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a capped call reached the provider") }))
	t.Cleanup(srv.Close)
	gw := NewGateway(func(context.Context) (ProviderConfig, error) {
		return ProviderConfig{Configured: true, BaseURL: srv.URL, APIKey: "k", Model: "m", CapReached: true}, nil
	}, nil)
	gw.Record = func(context.Context, SpendCall) error { t.Error("a capped call recorded spend"); return nil }
	in := nodeFlips(t)[0].input(t)
	in.Providers = []FilterProvider{{"a", gw}}
	d, err := DecideFlip(t.Context(), in)
	if err != nil || d.Event == nil || !strings.HasPrefix(*d.Row.Reason, "filter error: model gateway: cap_reached") {
		t.Fatalf("%+v %v", d.Row, err)
	}
}

func TestFilterNeedsAFlip(t *testing.T) {
	in := nodeFlips(t)[0].input(t)
	for i := range in.Candles {
		in.Candles[i].Open, in.Candles[i].High, in.Candles[i].Low, in.Candles[i].Close = 80, 80, 80, 80
	}
	if _, err := DecideFlip(t.Context(), in); err == nil || err.Error() != "no flip in the window" {
		t.Fatalf("got %v", err)
	}
	in.Candles = in.Candles[:5]
	if _, err := DecideFlip(t.Context(), in); err == nil {
		t.Fatal("a short window must fail")
	}
}

func TestTriageAnswersAtTemperatureZero(t *testing.T) {
	for site, want := range map[string]any{"news_triage": 0, "news_summary": nil} {
		var req map[string]any
		l := &LLM{GW: chatFunc(func(ctx context.Context, r map[string]any) (map[string]any, usage, error) {
			req = r
			return map[string]any{"content": "[]"}, usage{}, nil
		})}
		if _, err := l.Complete(WithCall(t.Context(), site, 0), nil); err != nil {
			t.Fatal(err)
		}
		if req["temperature"] != want {
			t.Errorf("%s temperature %v, want %v", site, req["temperature"], want)
		}
	}
}
