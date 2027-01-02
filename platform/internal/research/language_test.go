package research

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestPullbackPushMessagesFollowTheLanguage(t *testing.T) {
	for _, c := range []struct {
		lang, setup, close string
	}{
		{"", setupText, closeText},
		{"es", "SPX500/USD configuración de swing: LONG\nEntrada: apertura de la siguiente barra diaria, 2025-10-20 23:00 CEST\nSalida: primer cierre por encima de la media de 5 días; si no, el cierre de la barra 10\nStop de catástrofe: 10,0 puntos por debajo de la entrada",
			"SPX500/USD swing cerrado: primer cierre por encima de la media de 5 días\nDías de negociación mantenidos: 2\nResultado: +2,35% antes de costes, +2,29% después de costes"},
		{"de", "SPX500/USD Swing-Setup: LONG\nEinstieg: Eröffnung des nächsten Tagesbalkens, 2025-10-20 23:00 CEST\nAusstieg: erster Schluss über dem 5-Tage-Durchschnitt, sonst der Schluss des 10. Balkens\nKatastrophen-Stop: 10,0 Punkte unter dem Einstieg",
			"SPX500/USD Swing geschlossen: erster Schluss über dem 5-Tage-Durchschnitt\nHalterdauer in Handelstagen: 2\nErgebnis: +2,35% vor Kosten, +2,29% nach Kosten"},
		{"fr", "SPX500/USD configuration swing : LONG\nEntrée : ouverture de la barre quotidienne suivante, 2025-10-20 23:00 CEST\nSortie : première clôture au-dessus de la moyenne sur 5 jours, sinon la clôture de la 10e barre\nStop catastrophe : 10,0 points sous l'entrée",
			"SPX500/USD swing clôturé : première clôture au-dessus de la moyenne sur 5 jours\nJours de bourse détenus : 2\nRésultat : +2,35% avant coûts, +2,29% après coûts"},
	} {
		t.Run(c.lang, func(t *testing.T) {
			d := pushoverDB(t)
			if c.lang != "" {
				if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{"language": c.lang}, nil); err != nil {
					t.Fatal(err)
				}
			}
			s := newSwing(t, d)
			s.mustTick(t, 205, time.Hour)
			s.mustTick(t, 207, time.Hour)
			wantMessages(t, s.DB, c.setup, c.close)
			rows, err := s.DB.Query(`SELECT COALESCE(event->>'language', '') FROM alert_deliveries ORDER BY rowid`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var langs []string
			for rows.Next() {
				var lang string
				if err := rows.Scan(&lang); err != nil {
					t.Fatal(err)
				}
				langs = append(langs, lang)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(langs) != 2 || langs[0] != c.lang || langs[1] != c.lang {
				t.Fatalf("event languages %q, want two %q", langs, c.lang)
			}
		})
	}
}

func TestPullbackCloseMessageReasonsFollowTheLanguage(t *testing.T) {
	netR := func(exit float64) float64 { return (math.Log(exit/300) - 4e-4) / 0.1 }
	for _, c := range []struct {
		lang string
		want map[string]string
	}{
		{"", map[string]string{"sma5": "first close above the 5-day average", "time": "close of the 10th bar", "stop": "catastrophe stop"}},
		{"es", map[string]string{"sma5": "primer cierre por encima de la media de 5 días", "time": "cierre de la barra 10", "stop": "stop de catástrofe"}},
		{"de", map[string]string{"sma5": "erster Schluss über dem 5-Tage-Durchschnitt", "time": "Schluss des 10. Balkens", "stop": "Katastrophen-Stop"}},
		{"fr", map[string]string{"sma5": "première clôture au-dessus de la moyenne sur 5 jours", "time": "clôture de la 10e barre", "stop": "stop catastrophe"}},
	} {
		for kind, exit := range map[string]float64{"sma5": 306, "time": 294, "stop": 270} {
			o := Outcome{Exit: kind, EntryPrice: 300, ExitPrice: exit, NetR: netR(exit)}
			got := closeMessage("SPX500/USD", 3, 30, o, c.lang)
			if !strings.Contains(got, c.want[kind]) {
				t.Errorf("%s/%s: %q has no %q", c.lang, kind, got, c.want[kind])
			}
		}
	}
}
