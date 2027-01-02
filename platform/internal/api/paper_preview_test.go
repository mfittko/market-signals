package api

import (
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// previewServer stores the tested instruments, with the spread 0.06 for WTI Crude, and has no paper account.
func previewServer(t *testing.T) *Server {
	t.Helper()
	spreads := filepath.Join(t.TempDir(), "spreads.json")
	if err := os.WriteFile(spreads, []byte(`{"WTICO/USD":0.06}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Config{SpreadsFile: spreads}, queue.NewDB(testutil.DB(t)), slog.New(slog.DiscardHandler))
	seedExec(t, s, `INSERT INTO instruments (symbol,name,market,source,provider_symbol,kind) VALUES ('WTICO/USD','WTI Crude','commodities','oanda',NULL,'cfd'),
		('ALP/AAPL','Apple','stocks','alpaca','AAPL','stock'), ('MAS/AAPL','Apple','stocks','massive','AAPL','stock'), ('ALP/SPY','S&P 500 fund','funds','alpaca','SPY','etf')`)
	return s
}

func seedPreview(t *testing.T, s *Server) {
	t.Helper()
	if err := ledger.Seed(t.Context(), s.st.DB, 10000, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func getPreview(s *Server, query string) *httptest.ResponseRecorder {
	return send(s, "GET", "/api/v1/paper-preview?"+query, "")
}

func TestPaperPreviewRefusesAWrongPlan(t *testing.T) {
	s := previewServer(t)
	seedPreview(t, s)
	const pair = "instrument=WTICO/USD&granularity=M5"
	for query, recovery := range map[string]string{
		"granularity=M5":                              "instrument: missing",
		"instrument=WTICO/USD":                        "granularity: missing",
		pair + "&entry=70&stop=69":                    "side: missing",
		pair + "&side=long&stop=69":                   "entry: missing",
		pair + "&side=long&entry=70":                  "stop: missing",
		pair + "&side=&entry=&stop=":                  "side: missing",
		pair + "&side=buy&entry=70&stop=69":           "side: choose long or short",
		pair + "&target=75":                           `\"target\": unknown or repeated field`,
		pair + "&side=long&entry=70&entry=71&stop=69": `\"entry\": unknown or repeated field`,
		pair + "&side=%zz":                            "Encode the value",
		pair + "&side=long&entry=0&stop=69":           "entry: enter a price above 0",
		pair + "&side=short&entry=-70&stop=71":        "entry: enter a price above 0",
		pair + "&side=long&entry=70,5&stop=69":        "entry: enter a price above 0",
		pair + "&side=long&entry=NaN&stop=69":         "entry: enter a price above 0",
		pair + "&side=long&entry=70&stop=0":           "stop: enter a price above 0",
		pair + "&side=short&entry=70&stop=1e308":      "stop: enter a price above 0",
		pair + "&side=long&entry=70.06&stop=71":       "stop: enter a price below 70 for a long",
		pair + "&side=short&entry=69.94&stop=69":      "stop: enter a price above 70 for a short",
		pair + "&side=long&entry=70.06&stop=70.03":    "stop: enter a price below 70 for a long",
		pair + "&side=short&entry=69.94&stop=69.97":   "stop: enter a price above 70 for a short",
		pair + "&side=long&entry=0.05&stop=0.01":      "entry: too small for the spread of 0.06",
	} {
		if w := getPreview(s, query); answer(w) != "400 plan_refused" || !strings.Contains(w.Body.String(), recovery) {
			t.Errorf("%s: got %d %s, want %q", query, w.Code, w.Body, recovery)
		}
	}
}

func TestPaperPreviewNamesAPairWithoutABotAndAMissingAccount(t *testing.T) {
	s := previewServer(t)
	for _, pair := range []string{"instrument=ALP/AAPL&granularity=M1", "instrument=ALP/AAPL&granularity=H1", "instrument=MAS/AAPL&granularity=M5",
		"instrument=WTICO/USD&granularity=D", "instrument=x&granularity=M5",
		"instrument=wtico/usd&granularity=M5", "instrument=ALP/ZZZZ&granularity=M5"} { // well formed, and not stored
		if w := getPreview(s, pair); answer(w) != "400 pair_unsupported" || !strings.Contains(w.Body.String(), "an Alpaca instrument in M5, M15 or M30, or an OANDA instrument in M1, M5, M15 or H1.") {
			t.Errorf("%s: %d %s", pair, w.Code, w.Body)
		}
	}
	if w := getPreview(s, "instrument=WTICO/USD&granularity=M5"); answer(w) != "409 no_paper_account" ||
		!strings.Contains(w.Body.String(), "cmd/ledger-import and --commit, or start the api with a new, empty database file") {
		t.Errorf("no account: %d %s", w.Code, w.Body)
	}
	s.cfg.SpreadsFile = ""
	if w := getPreview(s, "instrument=WTICO/USD&granularity=M5"); w.Code != 500 {
		t.Errorf("no spreads file: %d %s", w.Code, w.Body)
	}
	s.st.DB.Close()
	if w := getPreview(s, "instrument=ALP/ZZZZ&granularity=M5"); w.Code != 500 {
		t.Errorf("failed read: %d %s", w.Code, w.Body)
	}
}

func TestPaperPreviewUsesTheTermsOfThePair(t *testing.T) {
	s := previewServer(t)
	seedPreview(t, s)
	testutil.StoreSettings(t, s.st.DB, map[string]any{"bot": map[string]any{"bots": map[string]any{
		"WTICO/USD|M15": map[string]any{"enabled": true, "strategyName": "trend", "riskPct": 2},
		"WTICO/USD|M30": map[string]any{"enabled": false, "allocationPct": 0.5},
	}, "leverage": map[string]any{"ALP/SPY": 5}}})
	for _, c := range []struct {
		pair, limit                           string
		size, locked, pct, entry, stop, price float64
		spread, loss                          float64
	}{
		{"instrument=WTICO/USD&granularity=M5", "trade", 1000, 100, 1, 70.06, 69.65, 70, 0.06, 0.41 * 1000 / 70},
		{"instrument=WTICO/USD&granularity=M15", "trade", 2000, 200, 2, 70.06, 69.65, 70, 0.06, 0.41 * 2000 / 70},
		{"instrument=WTICO/USD&granularity=M30", "instrument", 500, 50, 0.5, 70.06, 69.65, 70, 0.06, 0.41 * 500 / 70},
		// A stock has 10 times riskPct and an assumed spread of 0.1%, and the fund 0.03%. An own leverage keeps the size.
		{"instrument=ALP/AAPL&granularity=M5", "trade", 1000, 1000, 10, 200, 190, 199.8, 0.2, 10 * 1000 / 199.8},
		{"instrument=ALP/SPY&granularity=M30", "trade", 1000, 200, 2, 500, 490, 499.85, 0.15, 10 * 1000 / 499.85},
	} {
		near := func(name string, got *float64, want float64) {
			t.Helper()
			if got == nil || math.Abs(*got-want) > 1e-9 {
				t.Errorf("%s: %s is not %v", c.pair, name, want)
			}
		}
		read := func(plan string) (p ledger.TradePreview) {
			t.Helper()
			w := getPreview(s, c.pair+plan)
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != 200 || p.Limit == nil || *p.Limit != c.limit || p.Refusal != nil || time.Since(p.At) > time.Minute {
				t.Fatalf("%s: %d %s", c.pair, w.Code, w.Body)
			}
			near("size", p.Size, c.size)
			near("locked money", p.Locked, c.locked)
			near("limit", p.LimitPct, c.pct)
			near("loss for 1%", p.LossPerPercent, c.size/100)
			return p
		}
		if p := read(""); p.Plan != nil {
			t.Errorf("%s: a loss without a plan: %+v", c.pair, p.Plan)
		}
		p := read("&side=long&entry=" + mustJSON(t, c.entry) + "&stop=" + mustJSON(t, c.stop))
		if p.Plan == nil {
			t.Fatalf("%s: no loss", c.pair)
		}
		near("spread", &p.Plan.Spread, c.spread)
		near("loss", &p.Plan.Loss, c.loss)
		// the entry of the plan is the one that the ledger books from the price without the spread
		entry := ledger.EntryPrice("long", c.price, p.Plan.Spread)
		near("entry", &entry, c.entry)
	}
}

// No name of the answer calls the loss the largest possible one, because a price that jumps over the stop loses more.
func TestPaperPreviewAnswerHasTheseFields(t *testing.T) {
	s := previewServer(t)
	seedPreview(t, s)
	var out map[string]any
	w := getPreview(s, "instrument=WTICO/USD&granularity=M5&side=long&entry=70.06&stop=69.65")
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err, w.Body)
	}
	plan, _ := out["plan"].(map[string]any)
	if got, want := slices.Sorted(maps.Keys(out)), []string{"at", "equity", "freeCash", "leverage", "limit", "limitPct", "locked", "lockedOnInstrument",
		"lossPerPercent", "maxPositions", "openPositions", "plan", "refusal", "size"}; !slices.Equal(got, want) {
		t.Errorf("fields %v, want %v", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(plan)), []string{"canCloseBeforeStop", "loss", "lossPct", "spread"}; !slices.Equal(got, want) {
		t.Errorf("fields of the plan %v, want %v", got, want)
	}
}
