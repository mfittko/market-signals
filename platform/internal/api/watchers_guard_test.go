package api

import (
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// engineWith fakes an engine whose settings and portfolio answer as given; an empty string answers 500.
func engineWith(t *testing.T, settings, portfolio string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	serve := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if body == "" {
				http.Error(w, "down", 500)
				return
			}
			io.WriteString(w, body)
		}
	}
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			io.WriteString(w, `{"ok":true}`)
			return
		}
		serve(settings)(w, r)
	})
	mux.HandleFunc("/api/portfolio", serve(portfolio))
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func postWatchers(t *testing.T, eng *httptest.Server, watchers string) (int, string) {
	t.Helper()
	return postWatchersTo(t, testutil.DB(t), eng, watchers)
}

func postWatchersTo(t *testing.T, d *sql.DB, eng *httptest.Server, watchers string) (int, string) {
	t.Helper()
	srv := New(Config{EngineURL: eng.URL}, queue.NewDB(d), slog.New(slog.NewTextHandler(io.Discard, nil)))
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	code, out := call(t, "POST", hs.URL+"/api/v1/engine/settings", "", `{"watchers":"`+watchers+`"}`, map[string]string{"Origin": hs.URL})
	msg, _ := out["error"].(string)
	return code, msg
}

const twoPairs = `"watchers":"WTICO/USD|M5, XAU/USD|H1"`

func TestWatcherRemovalIsRefusedWhileTheBotIsEnabled(t *testing.T) {
	eng := engineWith(t, `{`+twoPairs+`,"bot":{"enabled":true}}`, `{"portfolio":{"positions":[]}}`)
	code, msg := postWatchers(t, eng, "WTICO/USD|M5")
	if code != http.StatusConflict || !strings.Contains(msg, "paper bot is on") {
		t.Fatalf("removal with the bot on must be refused: %d %q", code, msg)
	}
}

func TestWatcherRemovalIsRefusedWhenTheBotStateIsUnreadable(t *testing.T) {
	for name, eng := range map[string]*httptest.Server{
		"settings":  engineWith(t, ``, `{"portfolio":{"positions":[]}}`),
		"portfolio": engineWith(t, `{`+twoPairs+`,"bot":{"enabled":false}}`, ``),
	} {
		if code, msg := postWatchers(t, eng, "WTICO/USD|M5"); code != http.StatusConflict || msg == "" {
			t.Fatalf("%s unreadable must refuse: %d %q", name, code, msg)
		}
	}
}

func TestWatcherRemovalIsRefusedWithAnOpenPositionOnThatInstrument(t *testing.T) {
	eng := engineWith(t, `{`+twoPairs+`,"bot":{"enabled":false}}`, `{"portfolio":{"positions":[{"instrument":"XAU/USD"}]}}`)
	if code, msg := postWatchers(t, eng, "WTICO/USD|M5"); code != http.StatusConflict || !strings.Contains(msg, "XAU/USD") {
		t.Fatalf("removal with an open position must be refused: %d %q", code, msg)
	}
	if code, _ := postWatchers(t, eng, "XAU/USD|H1"); code != 200 {
		t.Fatalf("removing a pair with no position must pass: %d", code)
	}
}

func TestWatcherRemovalIsAllowedWhenTheBotIsOffAndHoldsNothing(t *testing.T) {
	eng := engineWith(t, `{`+twoPairs+`,"bot":{"enabled":false}}`, `{"portfolio":{"positions":[]}}`)
	if code, msg := postWatchers(t, eng, "WTICO/USD|M5"); code != 200 {
		t.Fatalf("removal with the bot off and no position must pass: %d %q", code, msg)
	}
}

// The engine keeps the case of an instrument and defaults the timeframe to M5 only when an
// entry has no separator, so the guard must read the list the same way.
func TestWatcherGuardReadsEntriesTheWayTheEngineDoes(t *testing.T) {
	eng := engineWith(t, `{`+twoPairs+`,"bot":{"enabled":true}}`, `{"portfolio":{"positions":[]}}`)
	cases := []struct {
		name, posted string
		refused      bool
	}{
		{"a changed case names another pair", "wtico/usd|M5, XAU/USD|H1", true},
		{"a missing timeframe means M5", "WTICO/USD, XAU/USD|H1", false},
		{"an empty timeframe after the separator is not M5", "WTICO/USD|, XAU/USD|H1", true},
		{"spaces around parts are ignored", " WTICO/USD | M5 , XAU/USD|H1", false},
	}
	for _, c := range cases {
		code, msg := postWatchers(t, eng, c.posted)
		if c.refused != (code == http.StatusConflict) {
			t.Fatalf("%s: refused=%v but got %d %q", c.name, c.refused, code, msg)
		}
	}
}

// The Node book is empty and every Node bot is off, as after the live switch.
func TestWatcherGuardReadsTheGoBotAndPositionsWhileGoOwnsTheBot(t *testing.T) {
	const botCard = "in the Paper bots card in Settings"
	on := map[string]any{"enabled": true}
	perCombo := map[string]any{"bots": map[string]any{"XAU/USD | H1": on, "WTICO/USD|M5": map[string]any{"enabled": false}}}
	flat := map[string]any{"enabled": true, "watchers": "XAU/USD|H1"}
	for name, tc := range map[string]struct {
		owner    string // "" leaves the flag unset
		engine   string // the engine's watched pairs
		bot      map[string]any
		position string // the timeframe of an open XAU/USD position; "-" means no position
		broken   string // a table that cannot be read
		posted   string
		refused  string // part of the refusal; "" means allowed
	}{
		"enabled bot":                  {"go", twoPairs, perCombo, "-", "", "WTICO/USD|M5", botCard},
		"flat bot":                     {"go", twoPairs, flat, "-", "", "WTICO/USD|M5", "switch the bot off in the Go settings with PATCH /api/v1/settings and"},
		"disabled bot":                 {"go", twoPairs, perCombo, "-", "", "XAU/USD|H1", ""},
		"enabled bot, owner node":      {"node", twoPairs, perCombo, "-", "", "WTICO/USD|M5", ""},
		"enabled bot, no owner":        {"", twoPairs, perCombo, "-", "", "WTICO/USD|M5", ""},
		"open position":                {"go", twoPairs, nil, "H1", "", "WTICO/USD|M5", "The pair stays watched until the position closes. You can switch the bot off before that"},
		"position and bot":             {"go", twoPairs, perCombo, "H1", "", "WTICO/USD|M5", "The pair stays watched until the position closes. You can switch the bot off before that"},
		"position without a timeframe": {"go", twoPairs, nil, "", "", "WTICO/USD|M5", "only a balance reset closes it, together with every other open position"},
		"position elsewhere":           {"go", twoPairs, nil, "H1", "", "XAU/USD|H1", ""},
		"open position, owner node":    {"node", twoPairs, nil, "H1", "", "WTICO/USD|M5", ""},
		"default pair":                 {"go", `"watchers":"","instrument":"XAU/USD","granularity":"H1"`, perCombo, "-", "", "WTICO/USD|M5", botCard},
		"addition":                     {"go", twoPairs, perCombo, "H1", "", "WTICO/USD|M5, XAU/USD|H1, BTC/USD|M5", ""},
		"unreadable positions":         {"go", twoPairs, nil, "-", "ledger_positions", "WTICO/USD|M5", "could not be read"},
		"unreadable bot":               {"go", twoPairs, flat, "-", "strategies", "WTICO/USD|M5", "could not be read"},
		"unreadable owner":             {"go", twoPairs, nil, "-", "settings", "WTICO/USD|M5", "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, d, at := t.Context(), testutil.DB(t), time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := settings.Write(ctx, d, settings.FromImport, map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1", "bot": tc.bot}, nil)
			check(err)
			if tc.owner != "" {
				_, _, err := settings.Write(ctx, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): tc.owner}, nil)
				check(err)
			}
			if tc.position != "-" {
				in := ledger.OpenInput{Instrument: "XAU/USD", Side: "long", Notional: 10, Price: 100, Leverage: 1, Stop: 90}
				if tc.position != "" {
					in.Granularity = &tc.position
				}
				check(ledger.Seed(ctx, d, 1000, at))
				_, err := ledger.Open(ctx, d, "open", in, at)
				check(err)
			}
			if tc.broken != "" {
				_, err := d.Exec("ALTER TABLE " + tc.broken + " RENAME TO gone")
				check(err)
			}
			eng := engineWith(t, `{`+tc.engine+`,"bot":{"bots":{"XAU/USD|H1":{"enabled":false}}}}`, `{"portfolio":{"positions":[]}}`)
			code, msg := postWatchersTo(t, d, eng, tc.posted)
			if tc.refused == "" && code != http.StatusOK {
				t.Fatalf("the change must pass: %d %q", code, msg)
			}
			if tc.refused != "" && (code != http.StatusConflict || !strings.Contains(msg, tc.refused)) {
				t.Fatalf("got %d %q, want a refusal with %q", code, msg, tc.refused)
			}
			if tc.position != "-" && code == http.StatusConflict && (!strings.Contains(msg, botCard) || !strings.Contains(msg, "stay on for XAU/USD H1 while")) {
				t.Fatalf("the refusal does not name the pair and where the bot is switched off: %q", msg)
			}
			if strings.Contains(msg, "balance reset") != (tc.position == "" && code == http.StatusConflict) {
				t.Fatalf("only a position without a timeframe needs a balance reset: %q", msg)
			}
		})
	}
}

func TestWatcherAdditionIsAlwaysAllowed(t *testing.T) {
	eng := engineWith(t, `{`+twoPairs+`,"bot":{"enabled":true}}`, ``)
	if code, msg := postWatchers(t, eng, "WTICO/USD|M5, XAU/USD|H1, BTC/USD|M5"); code != 200 {
		t.Fatalf("an addition must pass even with the bot on: %d %q", code, msg)
	}
}
