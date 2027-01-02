package alert

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestDirectionTextFollowsTheLanguage(t *testing.T) {
	for _, c := range []struct {
		lang, word, want string
	}{
		{"", "buy", "buy"},
		{"", "UP", "UP"},
		{"", "DOWN", "DOWN"},
		{"de", "buy", "Kauf"},
		{"de", "UP", "AUFWÄRTS"},
		{"de", "DOWN", "ABWÄRTS"},
		{"es", "UP", "SUBIDA"},
		{"fr", "DOWN", "BAISSE"},
		{"de", "UNKNOWN", "UNKNOWN"},
	} {
		if got := DirectionText(c.lang, c.word); got != c.want {
			t.Errorf("DirectionText(%q, %q) = %q, want %q", c.lang, c.word, got, c.want)
		}
	}
}

func TestImpulsePushMessageFollowsTheLanguage(t *testing.T) {
	last := time.Date(2026, 10, 1, 0, 30, 0, 0, time.UTC)
	bars := flatBars(200, 5*time.Minute, last, 100, 0.05, 0.04)
	for _, c := range []struct {
		lang, main, facts string
	}{
		{"", "WTICO/USD M5 volume impulse UP @ 100.04 — 2 bars >=2x avg volume (last 10x), 00:30",
			"bull regime, ADX 0.0, VWAP +0.35 ATR, RSI 100.0, 0.10 ATR below day high, invalidation 99.7"},
		{"es", "WTICO/USD M5 impulso de volumen SUBIDA @ 100.04 — 2 barras >=2x volumen medio (última 10x), 00:30",
			"régimen alcista, ADX 0,0, VWAP +0,35 ATR, RSI 100,0, 0,10 ATR por debajo del máximo del día, invalidación 99.7"},
		{"de", "WTICO/USD M5 Volumenimpuls AUFWÄRTS @ 100.04 — 2 Balken >=2x Durchschnittsvolumen (letzte 10x), 00:30",
			"bullisches Regime, ADX 0,0, VWAP +0,35 ATR, RSI 100,0, 0,10 ATR unter dem Tageshoch, Invalidierung 99.7"},
		{"fr", "WTICO/USD M5 impulsion de volume HAUSSE @ 100.04 — 2 barres >=2x volume moyen (dernière 10x), 00:30",
			"régime haussier, ADX 0,0, VWAP +0,35 ATR, RSI 100,0, 0,10 ATR sous le plus haut du jour, invalidation 99.7"},
	} {
		t.Run(c.lang, func(t *testing.T) {
			d := testutil.DB(t)
			if c.lang != "" {
				setFlipSettings(t, d, map[string]any{"language": c.lang})
			}
			ev := notifyImpulse(t, d, "WTICO/USD", "M5", bars)
			if ev.Language != c.lang {
				t.Errorf("language %q, want %q", ev.Language, c.lang)
			}
			if want := c.main + "\n" + c.facts; ev.Message != want {
				t.Errorf("message\n%s\nwant\n%s", ev.Message, want)
			}
		})
	}
}

func TestPushoverLinkTitleFollowsTheEventLanguage(t *testing.T) {
	const base = "https://desk.example/console"
	chart := DeepLink(base, "WTICO/USD", "M5", time.Unix(0, 0), "volume-impulse")
	console := PageLink(base, "/portfolio")
	for _, c := range []struct {
		lang, chart, console string
	}{
		{"", "open chart", "open console"},
		{"es", "abrir gráfico", "abrir consola"},
		{"de", "Chart öffnen", "Konsole öffnen"},
		{"fr", "ouvrir le graphique", "ouvrir la console"},
	} {
		if got := payload("m", chart, c.lang)["url_title"]; got != c.chart {
			t.Errorf("%s chart title %q, want %q", c.lang, got, c.chart)
		}
		if got := payload("m", console, c.lang)["url_title"]; got != c.console {
			t.Errorf("%s console title %q, want %q", c.lang, got, c.console)
		}
	}
}

type recordAdapter struct{ sent []Event }

func (a *recordAdapter) Name() string { return PushoverName }

func (a *recordAdapter) Send(_ context.Context, ev Event) error {
	a.sent = append(a.sent, ev)
	return nil
}

func TestPendingPushKeepsItsLanguageWhenTheSettingChanges(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{"language": "de"})
	last := time.Date(2026, 10, 1, 0, 30, 0, 0, time.UTC)
	bars := flatBars(200, 5*time.Minute, last, 100, 0.05, 0.04)
	ev := notifyImpulse(t, d, "WTICO/USD", "M5", bars)
	if ev.Language != "de" {
		t.Fatalf("stored language %q, want de", ev.Language)
	}
	setFlipSettings(t, d, map[string]any{"language": "fr"})
	target := &recordAdapter{}
	now := last.Add(5 * time.Minute)
	if _, err := d.Exec(`UPDATE alert_deliveries SET next_attempt_at = ?`, db.TS(now)); err != nil {
		t.Fatal(err)
	}
	dispatcher := &Dispatcher{DB: d, Adapters: []Adapter{target}, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}
	for range 2 {
		if err := dispatcher.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(target.sent) != 1 {
		t.Fatalf("%d sends, want 1", len(target.sent))
	}
	if target.sent[0].Language != "de" || target.sent[0].Message != ev.Message {
		t.Fatalf("sent %+v, want the stored German event %+v", target.sent[0], ev)
	}
}

// The judge builds its event before the commit pass. A language change between the two renders the message again in
// the commit-time language, and the queued event and its link title use the same language.
func TestFlipCommitRendersInTheLanguageStoredAfterTheJudge(t *testing.T) {
	d := notifyStore(t)
	setFlipSettings(t, d, map[string]any{"language": "de"})
	j := &notifyJudge{edit: func(dec *FlipDecision) {
		dec.Event.Language = "de"
		dec.Event.Message = "judge-time German message"
		dec.Event.DeepLink = DeepLink("https://desk.example/console", dec.Row.Instrument, dec.Row.Granularity, dec.Row.Time, dec.Row.Kind)
		dec.Render = func(lang string) string {
			return say.Format(lang, "%s %s %s @ %s — flip %s, win rate %s%%%s%s", "A/USD", "M5", DirectionText(lang, "BUY"), "880.25", "17:35", "100", "", "")
		}
		setFlipSettings(t, d, map[string]any{"language": "fr"})
	}}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := d.QueryRow(`SELECT event FROM alert_deliveries WHERE alert_id = ?`, flipID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var ev Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	want := say.Format("fr", "%s %s %s @ %s — flip %s, win rate %s%%%s%s", "A/USD", "M5", DirectionText("fr", "BUY"), "880.25", "17:35", "100", "", "")
	if ev.Language != "fr" || ev.Message != want {
		t.Fatalf("queued event language %q message %q, want fr %q", ev.Language, ev.Message, want)
	}
	if got := payload(ev.Message, ev.DeepLink, ev.Language)["url_title"]; got != "ouvrir le graphique" {
		t.Fatalf("link title %q, want the French chart title", got)
	}
}
