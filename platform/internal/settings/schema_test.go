package settings

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestCheck(t *testing.T) {
	cases := []struct {
		o     Origin
		key   string
		val   any
		error string // "" means accepted
	}{
		{FromAPI, "port", float64(8787), ""},
		{FromAPI, "port", "8787", "must be an integer"},
		{FromAPI, "port", float64(0), "must be an integer from 1 to 65535"},
		// the limits are printed in full, without an exponent
		{FromAPI, "maxCompletionTokens", float64(3e9), "must be an integer from 1 to 2147483647"},
		{FromAPI, "GNEWS_REQUEST_BUDGET", float64(1e16), "must be an integer from 0 to 1000000000000000"},
		{FromAPI, "nope", "x", "unknown settings key"},
		{FromAPI, "provider", "gpt", "must be one of"},
		{FromAPI, "mutedPairs", "WTICO/USD|M5, XAU/USD|H1", ""},
		{FromAPI, "mutedPairs", "", ""},
		{FromAPI, "mutedPairs", true, "must be a string"},
		{FromAPI, "oandaHidden", []any{"XAU/USD", "WTICO/USD"}, ""},
		{FromAPI, "oandaHidden", []any{}, ""},
		{FromAPI, "oandaHidden", "XAU/USD", "must be a list"},
		{FromAPI, "oandaHidden", []any{"XAU/USD", float64(5)}, `"" must be the symbol`},
		{FromAPI, "oandaHidden", []any{"alp/SPY"}, `"alp/SPY" must be the symbol of an OANDA instrument`},
		{FromAPI, "oandaHidden", []any{"/etc/passwd"}, "must be the symbol"},
		{FromAPI, "oandaHidden", []any{"XAU\x00"}, "must be the symbol"},
		{FromAPI, "oandaHidden", slices.Repeat([]any{"XAU/USD"}, 201), "at most 200"},
		{FromAPI, "oandaOff", true, ""},
		{FromAPI, "oandaOff", "1", "must be true or false"},
		{FromAPI, "keepFresh", "1", ""},
		{FromAPI, "keepFresh", "yes", "must be true"},
		{FromAPI, "NEWSAPI_AI_REQUEST_BUDGET", "500", ""},
		{FromAPI, "cycleMinutes", map[string]any{"M5": float64(5)}, ""},
		{FromAPI, "cycleMinutes", map[string]any{"5m": float64(5)}, "granularity"},
		{FromAPI, "OPENAI_BASE_URL", "https://api.example.test/v1", ""},
		{FromAPI, "OPENAI_BASE_URL", "https://u:p@api.example.test/v1", "credentials"},
		{FromAPI, "consoleUrl", "http://127.0.0.1:3737", ""},
		{FromAPI, "consoleUrl", "ftp://console.example", "http(s) URL"},
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "riskPct": float64(1)}}}, ""},
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": "yes"}}}, "enabled must be true"},
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"strategyName": "Oil breakout M5"}}}, ""},
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"strategyName": "Oil breakout "}}}, "strategyName must match"},
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"strategyName": ""}}}, "strategyName must match"},
		{FromAPI, "bot", map[string]any{"resetHalt": true}, "unknown key bot.resetHalt"},
		{FromAPI, "noTradeGateEnabled", "false", "must be true or false"},
		// a NUL character is refused in a value, a secret and a map key
		{FromAPI, "model", "m\x00", "NUL character"},
		{FromAPI, "PUSHOVER_TOKEN", "p\x00", "NUL character"},
		{FromAPI, "llmModelPrices", map[string]any{"m\x00": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(1)}}, "NUL character"},
		// paths: refused over HTTP, by key or by value, and accepted from FromImport
		{FromAPI, "piBin", "/opt/homebrew/bin/pi", "path is not accepted"},
		{FromAPI, "piBin", nil, "path is not accepted"},
		{FromImport, "piBin", "/opt/homebrew/bin/pi", ""},
		{FromAPI, "model", "/usr/bin/env", "path is not accepted"},
		{FromAPI, "sttModel", "../../etc/passwd", "path is not accepted"},
		{FromAPI, "models", map[string]any{"pi": "~/bin/model"}, "path is not accepted"},
		{FromAPI, "model", "openai/gpt-5", ""},
		{FromAPI, "model", "gpt-5", ""},
		{FromAPI, "model", "FILE:///etc/passwd", "path is not accepted"},
		{FromAPI, "model", " /usr/bin/env", "path is not accepted"},
		// a traversal segment after the first character is a path too
		{FromAPI, "model", "x/../../etc/passwd", "path is not accepted"},
		{FromAPI, "model", "openai/../../../bin/sh", "path is not accepted"},
		{FromAPI, "model", "openai/..", "path is not accepted"},
		{FromAPI, "model", "..", "path is not accepted"},
		// the engine accepts any integer strategy id, so an imported bot can hold one
		{FromImport, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "strategyId": float64(0)}}}, ""},
		{FromImport, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"strategyId": float64(-3)}}}, ""},
		{FromImport, "bot", map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"strategyId": float64(1.5)}}}, "must be an integer"},
		// a path used as a map key is refused like a path value
		{FromAPI, "bot", map[string]any{"leverage": map[string]any{"/etc/passwd": float64(2)}}, "path is not accepted"},
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"/etc/passwd|M5": map[string]any{"enabled": false}}}, "path is not accepted"},
		{FromAPI, "bot", map[string]any{"leverage": map[string]any{"XAU/USD": float64(2)}, "bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": false}}}, ""},
		// a null per-combo entry is the engine's merge-delete marker, not data
		{FromAPI, "bot", map[string]any{"bots": map[string]any{"XAU/USD|H1": nil}}, "[XAU/USD|H1] must be an object"},
		// a secret is an opaque token: a leading slash is not a path
		{FromAPI, "TYPESAFE_API_KEY", "/aB3-fake-token", ""},
		// an older store can still hold these flags, but nothing writes them
		{FromAPI, "jobOwner.bot", "go", "unknown settings key"},
		{FromImport, "jobOwner.bot", "go", "unknown settings key"},
		{FromOperator, "jobOwner.bot", "go", "unknown settings key"},
		{FromOperator, "port", float64(1), "port: no operator route writes this key"},
		// the connection of the Alpaca test account: operator route only
		{FromAPI, "ALPACA_PAPER_KEY_ID", "invented-key-id", "only through its operator route"},
		{FromAPI, "ALPACA_PAPER_SECRET", nil, "only through its operator route"},
		{FromAPI, "ALPACA_PAPER_ACCOUNT", map[string]any{"id": "a", "number": ""}, "only through its operator route"},
		{FromImport, "ALPACA_PAPER_SECRET", "invented-secret", "only through its operator route"},
		{FromOperator, "ALPACA_PAPER_KEY_ID", "invented-key-id", ""},
		{FromOperator, "ALPACA_PAPER_SECRET", float64(1), "must be a string"},
		{FromOperator, "ALPACA_PAPER_ACCOUNT", map[string]any{"id": "a", "number": ""}, ""},
		{FromOperator, "ALPACA_PAPER_ACCOUNT", map[string]any{"id": "a", "status": "x"}, "unknown key status"},
		{FromOperator, "ALPACA_PAPER_ACCOUNT", "a", "must be an object"},
		// the paid-call switch of the Go bot: operator route only, a boolean
		{FromAPI, "botModelCalls", true, "operator route"},
		{FromImport, "botModelCalls", true, "operator route"},
		{FromOperator, "botModelCalls", true, ""},
		{FromOperator, "botModelCalls", false, ""},
		{FromOperator, "botModelCalls", "1", "must be true or false"},
		// model spend cap and price table
		{FromAPI, "llmDailyCapUsd", float64(5), ""},
		{FromAPI, "llmDailyCapUsd", float64(1000), ""},
		{FromAPI, "llmDailyCapUsd", float64(0), "must be a number above 0"},
		{FromAPI, "llmDailyCapUsd", float64(1000.01), "must be a number above 0"},
		{FromAPI, "llmDailyCapUsd", "5", "must be a number above 0"},
		{FromAPI, "llmModelPrices", map[string]any{"glm-5": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(3.2)}}, ""},
		{FromAPI, "llmModelPrices", map[string]any{"free": map[string]any{"inputPerMTok": float64(0), "outputPerMTok": float64(0)}}, ""},
		{FromAPI, "llmModelPrices", map[string]any{}, "must not be empty"},
		{FromAPI, "llmModelPrices", "x", "must be an object"},
		{FromAPI, "llmModelPrices", map[string]any{" ": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(1)}}, "non-blank"},
		{FromAPI, "llmModelPrices", map[string]any{strings.Repeat("m", 201): map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(1)}}, "non-blank"},
		{FromAPI, "llmModelPrices", map[string]any{"m": map[string]any{"inputPerMTok": float64(1)}}, "[m] needs inputPerMTok and outputPerMTok"},
		{FromAPI, "llmModelPrices", map[string]any{"m": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": nil}}, "[m] needs inputPerMTok and outputPerMTok"},
		{FromAPI, "llmModelPrices", map[string]any{"m": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(1), "x": float64(1)}}, "unknown key x"},
		{FromAPI, "llmModelPrices", map[string]any{"m": map[string]any{"inputPerMTok": float64(-1), "outputPerMTok": float64(1)}}, "inputPerMTok must be a number >= 0"},
		{FromAPI, "llmModelPrices", map[string]any{"m": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": "1"}}, "outputPerMTok must be a number >= 0"},
		// the own model of the alert filter
		{FromAPI, FilterModel, map[string]any{"provider": "openai", "model": "gpt-x"}, ""},
		{FromAPI, FilterModel, map[string]any{"provider": "claude-code", "model": "sonnet"}, ""},
		{FromAPI, FilterModel, nil, ""},
		{FromAPI, FilterModel, "gpt-x", "must be an object"},
		{FromAPI, FilterModel, map[string]any{"provider": "openai", "model": "/bin/sh"}, "path is not accepted"},
		{FromAPI, FilterModel, map[string]any{}, "needs a provider and a model name"},
		{FromAPI, FilterModel, map[string]any{"provider": "openai", "model": nil}, "needs a provider and a model name"},
		// the detection of speech
		{FromAPI, "voiceSensitivity", float64(10), ""},
		{FromAPI, "voiceSensitivity", float64(90), ""},
		{FromAPI, "voiceSensitivity", nil, ""},
		{FromAPI, "voiceSensitivity", float64(9), "voiceSensitivity: must be an integer from 10 to 90"},
		{FromAPI, "voiceSensitivity", float64(91), "must be an integer from 10 to 90"},
		{FromAPI, "voiceSensitivity", 25.5, "must be an integer from 10 to 90"},
		{FromAPI, "voiceSensitivity", "25", "must be an integer from 10 to 90"},
		{FromAPI, "voiceSilenceMs", float64(96), ""},
		{FromAPI, "voiceSilenceMs", float64(2880), ""},
		{FromAPI, "voiceSilenceMs", float64(95), "voiceSilenceMs: must be an integer from 96 to 2880"},
		{FromAPI, "voiceSilenceMs", float64(2881), "must be an integer from 96 to 2880"},
		{FromAPI, "voiceInterrupt", false, ""},
		{FromAPI, "voiceInterrupt", "0", "voiceInterrupt: must be true or false"},
		// cleared values delete and need no type
		{FromAPI, "port", "", ""},
		{FromAPI, "OPENAI_API_KEY", "  ", ""},
	}
	for _, c := range cases {
		err := Check(c.o, c.key, c.val)
		if c.error == "" && err != nil {
			t.Errorf("%s %s=%v: refused: %v", c.o, c.key, c.val, err)
		}
		if c.error != "" && (err == nil || !strings.Contains(err.Error(), c.error)) {
			t.Errorf("%s %s=%v: got %v, want %q", c.o, c.key, c.val, err, c.error)
		}
	}
}

func TestFindPathInputForms(t *testing.T) {
	for _, s := range []string{"XAU/USD", "XAU/USD|H1", "EUR/USD|M5", "gpt-5", "openai/gpt-5", "https://api.example.com"} {
		if p := findPath(s); p != "" {
			t.Errorf("value %q: refused as a path", s)
		}
		if p := findPath(map[string]any{s: float64(1)}); p != "" {
			t.Errorf("key %q: refused as a path", s)
		}
	}
	for _, s := range []string{"/etc/passwd", "/etc/passwd|M5", "~/x|H1", "FILE:///etc/passwd", " /usr/bin/env", "\t~/bin/x", "File:x",
		"x/../../etc/passwd", "openai/../../../bin/sh", "openai/..", ".."} {
		if p := findPath(s); p != s {
			t.Errorf("value %q: got %q", s, p)
		}
		if p := findPath(map[string]any{s: float64(1)}); p != s {
			t.Errorf("key %q: got %q", s, p)
		}
	}
}

func TestCheckBoundsTheDrawdownLimit(t *testing.T) {
	for _, c := range []struct {
		limit any
		ok    bool
	}{{99.0, true}, {0.5, true}, {0.0, false}, {-1.0, false}, {100.0, false}, {"20", false}} {
		entry := map[string]any{"killSwitchDrawdownPct": c.limit}
		for name, v := range map[string]map[string]any{"bot block": entry, "per bot": {"bots": map[string]any{"A/USD|M5": entry}}} {
			err := Check(FromAPI, "bot", v)
			if c.ok && err != nil || !c.ok && (err == nil || !strings.Contains(err.Error(), "killSwitchDrawdownPct must be a number above 0 and below 100")) {
				t.Errorf("%s %v: got %v, want accepted %v", name, c.limit, err, c.ok)
			}
		}
	}
}

func TestCheckNamesTheFirstSortedBadEntry(t *testing.T) {
	v := map[string]any{"bots": map[string]any{
		"B/USD|M5": map[string]any{"enabled": "y"},
		"A/USD|M5": map[string]any{"enabled": "x"},
		"C/USD|M5": map[string]any{"enabled": "z"},
	}}
	for range 20 {
		if err := Check(FromAPI, "bot", v); err == nil || !strings.Contains(err.Error(), "[A/USD|M5]") {
			t.Fatalf("got %v, want the A/USD|M5 entry", err)
		}
	}
}

func TestCheckAllListsEveryRefusal(t *testing.T) {
	err := CheckAll(FromAPI, map[string]any{"zzz": 1, "port": "x", "model": "m"})
	if err == nil || !strings.Contains(err.Error(), "zzz") || !strings.Contains(err.Error(), "port") {
		t.Fatal(err)
	}
	if errors.Is(err, ErrInvalid) {
		t.Fatal("CheckAll returns the plain list; Write wraps it")
	}
}

func TestMaskedHidesSecretsAndLeavesOutOperatorAndUnknownKeys(t *testing.T) {
	out := Masked(map[string]any{"OPENAI_API_KEY": "sk-fake", "PUSHOVER_USER": "u-fake", "INWORLD_API_KEY": "i-fake", "port": float64(1), "botModelCalls": true,
		AlpacaKeyID: "invented-key-id", AlpacaSecret: "invented-secret", AlpacaAccount: map[string]any{"id": "a", "number": "1"},
		"jobOwner.candles": "go", "jobOwner.alerts": "go", "jobOwner.bot": "node", "jobOwner.news": "node"})
	if want := map[string]any{"OPENAI_API_KEY": Mask, "PUSHOVER_USER": Mask, "INWORLD_API_KEY": Mask, "port": float64(1)}; !maps.Equal(out, want) {
		t.Fatalf("got %v, want %v", out, want)
	}
}

func TestTheAlpacaConnectionIsSecret(t *testing.T) {
	for _, key := range []string{AlpacaKeyID, AlpacaSecret, AlpacaAccount} {
		if !IsSecret(key) {
			t.Error(key, "is no secret")
		}
	}
}

func TestTheKeyOfTheVoiceProviderIsStoredAndMasked(t *testing.T) {
	d := testutil.DB(t)
	if _, _, err := Write(t.Context(), d, FromAPI, map[string]any{"INWORLD_API_KEY": "i-fake"}, nil); err != nil {
		t.Fatal(err)
	}
	snap, err := Load(t.Context(), d)
	if err != nil || snap.Values["INWORLD_API_KEY"] != "i-fake" || Masked(snap.Values)["INWORLD_API_KEY"] != Mask {
		t.Fatalf("stored %v, read %v, err %v", snap.Values, Masked(snap.Values), err)
	}
}

func TestBotsWithoutPair(t *testing.T) {
	vals := map[string]any{
		"watchers": "WTICO/USD, XAU/USD|H1",
		"bot": map[string]any{"bots": map[string]any{
			"WTICO/USD | M5": map[string]any{"enabled": true},
			"XAU/USD|H1":     map[string]any{"enabled": true},
			"NAS100/USD|M5":  map[string]any{"enabled": true},
			"SPX500/USD|M5":  map[string]any{"enabled": false},
		}},
	}
	if got := botsWithoutPair(vals); !slices.Equal(got, []string{"NAS100/USD|M5"}) {
		t.Fatal(got)
	}
}

func TestBotsWithoutPairUsesTheEngineFallback(t *testing.T) {
	bots := map[string]any{"bots": map[string]any{
		"XAU/USD|H1":   map[string]any{"enabled": true},
		"WTICO/USD|M5": map[string]any{"enabled": true},
		"BCO/USD|M5":   map[string]any{"enabled": true},
	}}
	cases := []struct {
		vals map[string]any
		want []string
	}{
		// absent or empty watchers: the engine watches instrument|granularity
		{map[string]any{"instrument": "XAU/USD", "granularity": "H1", "bot": bots}, []string{"BCO/USD|M5", "WTICO/USD|M5"}},
		{map[string]any{"watchers": " , ", "instrument": "XAU/USD", "granularity": "H1", "bot": bots}, []string{"BCO/USD|M5", "WTICO/USD|M5"}},
		// no instrument or granularity: the engine defaults to BCO/USD and M5
		{map[string]any{"bot": bots}, []string{"WTICO/USD|M5", "XAU/USD|H1"}},
		// a non-empty watcher list replaces the fallback
		{map[string]any{"watchers": "WTICO/USD", "instrument": "XAU/USD", "granularity": "H1", "bot": bots}, []string{"BCO/USD|M5", "XAU/USD|H1"}},
	}
	for _, c := range cases {
		if got := botsWithoutPair(c.vals); !slices.Equal(got, c.want) {
			t.Errorf("%v: got %v, want %v", c.vals, got, c.want)
		}
	}
}
