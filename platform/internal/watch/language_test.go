package watch

import (
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestWatchMessageFollowsTheLanguage(t *testing.T) {
	v := func(f float64) *float64 { return &f }
	at := time.Date(2026, 10, 1, 6, 1, 0, 0, time.UTC)
	type row struct {
		name, signal, decision string
		in                     Inputs
	}
	cases := []row{
		{"confirmed high", "buy", "confirmed", Inputs{VolumeRatio: v(1.84)}},
		{"confirmed low", "sell", "confirmed", Inputs{VolumeRatio: v(1.84)}},
		{"pullback", "buy", "pullback", Inputs{Supertrend: v(92.21)}},
		{"reversal flip", "buy", "reversal", Inputs{Judged: Alert{"M1", at, "supertrend-flip", "sell"}, Line: v(92.25), ATR: v(0.25)}},
		{"reversal impulse", "buy", "reversal", Inputs{Judged: Alert{"M5", at, "volume-impulse", "buy"}, Line: v(92.61), ATR: v(0.25)}},
		{"exhausted", "buy", "exhausted", Inputs{RSI: v(74.12)}},
	}
	want := map[string]map[string]string{
		"confirmed high": {
			"":   "WTICO/USD UP confirmed @ 92.41: 20-bar high on 1.8x volume",
			"es": "WTICO/USD SUBIDA confirmada @ 92.41: máximo de 20 barras con volumen 1,8x",
			"de": "WTICO/USD AUFWÄRTS bestätigt @ 92.41: 20-Balken-Hoch bei 1,8x Volumen",
			"fr": "WTICO/USD HAUSSE confirmée @ 92.41 : plus haut sur 20 barres à 1,8x volume",
		},
		"confirmed low": {
			"":   "WTICO/USD DOWN confirmed @ 92.41: 20-bar low on 1.8x volume",
			"es": "WTICO/USD BAJADA confirmada @ 92.41: mínimo de 20 barras con volumen 1,8x",
			"de": "WTICO/USD ABWÄRTS bestätigt @ 92.41: 20-Balken-Tief bei 1,8x Volumen",
			"fr": "WTICO/USD BAISSE confirmée @ 92.41 : plus bas sur 20 barres à 1,8x volume",
		},
		"pullback": {
			"":   "WTICO/USD UP intact @ 92.41: pullback held the supertrend line 92.21",
			"es": "WTICO/USD SUBIDA intacta @ 92.41: el retroceso mantuvo la línea de supertrend 92.21",
			"de": "WTICO/USD AUFWÄRTS intakt @ 92.41: Rückzug hielt die Supertrend-Linie 92.21",
			"fr": "WTICO/USD HAUSSE intacte @ 92.41 : le repli a tenu la ligne supertrend 92.21",
		},
		"reversal flip": {
			"":   "WTICO/USD UP again @ 92.41: M1 sell flip of 06:01 UTC invalidated, 0.64 ATR beyond 92.25",
			"es": "WTICO/USD SUBIDA de nuevo @ 92.41: M1 venta giro de 06:01 UTC invalidado, 0,64 ATR más allá de 92.25",
			"de": "WTICO/USD AUFWÄRTS erneut @ 92.41: M1 Verkauf Flip von 06:01 UTC ungültig, 0,64 ATR jenseits von 92.25",
			"fr": "WTICO/USD HAUSSE de nouveau @ 92.41 : M1 vente retournement de 06:01 UTC invalidé, 0,64 ATR au-delà de 92.25",
		},
		"reversal impulse": {
			"":   "WTICO/USD DOWN reversal @ 92.41: M5 buy impulse of 06:01 UTC invalidated, 0.80 ATR beyond 92.61",
			"es": "WTICO/USD giro a la BAJADA @ 92.41: M5 compra impulso de 06:01 UTC invalidado, 0,80 ATR más allá de 92.61",
			"de": "WTICO/USD ABWÄRTS-Wende @ 92.41: M5 Kauf Impuls von 06:01 UTC ungültig, 0,80 ATR jenseits von 92.61",
			"fr": "WTICO/USD retournement à la BAISSE @ 92.41 : M5 achat impulsion de 06:01 UTC invalidé, 0,80 ATR au-delà de 92.61",
		},
		"exhausted": {
			"":   "WTICO/USD UP exhausted @ 92.41: two quiet inside bars, RSI 74.1",
			"es": "WTICO/USD SUBIDA agotada @ 92.41: dos barras interiores tranquilas, RSI 74,1",
			"de": "WTICO/USD AUFWÄRTS erschöpft @ 92.41: zwei ruhige innere Balken, RSI 74,1",
			"fr": "WTICO/USD HAUSSE épuisée @ 92.41 : deux barres intérieures calmes, RSI 74,1",
		},
	}
	for _, c := range cases {
		for _, lang := range []string{"", "es", "de", "fr"} {
			w := Watch{Instrument: wti, Triggers: []Trigger{{Signal: c.signal}}}
			entry := Entry{Candle: indicator.Candle{Close: 92.41}, Decision: c.decision, Inputs: c.in}
			if got := Message(w, entry, lang); got != want[c.name][lang] {
				t.Errorf("%s/%s: %q, want %q", c.name, lang, got, want[c.name][lang])
			}
		}
	}
}

func TestWatchPushMessageFollowsTheLanguageAndApiTextStaysEnglish(t *testing.T) {
	bars, signals := wtiBars(t), wtiSignals(t)
	const english = "WTICO/USD UP again @ 92.182: M1 sell flip of 06:01 UTC invalidated, 0.38 ATR beyond 92.14588"
	for _, c := range []struct{ lang, want string }{
		{"", english},
		{"es", "WTICO/USD SUBIDA de nuevo @ 92.182: M1 venta giro de 06:01 UTC invalidado, 0,38 ATR más allá de 92.14588"},
		{"de", "WTICO/USD AUFWÄRTS erneut @ 92.182: M1 Verkauf Flip von 06:01 UTC ungültig, 0,38 ATR jenseits von 92.14588"},
		{"fr", "WTICO/USD HAUSSE de nouveau @ 92.182 : M1 vente retournement de 06:01 UTC invalidé, 0,38 ATR au-delà de 92.14588"},
	} {
		t.Run(c.lang, func(t *testing.T) {
			d := testutil.DB(t)
			vals := map[string]any{"PUSHOVER_ENABLED": true, "consoleUrl": "https://console.example/"}
			if c.lang != "" {
				vals["language"] = c.lang
			}
			configure(t, d, vals)
			replayWTI(t, d, bars, signals, windowStart, windowEnd)
			events := queued(t, d)
			ev, ok := events[reversalID]
			if !ok {
				t.Fatalf("no push for %s: %v", reversalID, events)
			}
			if ev.Language != c.lang || ev.Message != c.want {
				t.Errorf("push %+v, want language %q and %q", ev, c.lang, c.want)
			}
			ws, audits := stored(t, d)
			var found bool
			for i, w := range ws {
				for _, e := range audits[i] {
					if barTime(t, e.Time).Equal(clock(6, 8)) {
						found = true
						if got := Message(w, e); got != english {
							t.Errorf("api text %q, want English %q", got, english)
						}
					}
				}
			}
			if !found {
				t.Fatal("the 06:08 reversal audit row is missing")
			}
		})
	}
}
