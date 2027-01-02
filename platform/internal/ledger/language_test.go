package ledger

import (
	"database/sql"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestPausePushMessageFollowsTheLanguage(t *testing.T) {
	for _, c := range []struct{ lang, want string }{
		{"", "WTI M5 paused: closed trades lost 690.00, limit 666.67. Open positions keep their stop and target."},
		{"es", "WTI M5 en pausa: las operaciones cerradas perdieron 690,00, límite 666,67. Las posiciones abiertas conservan su stop y objetivo."},
		{"de", "WTI M5 pausiert: geschlossene Trades verloren 690,00, Limit 666,67. Offene Positionen behalten ihren Stop und ihr Ziel."},
		{"fr", "WTI M5 en pause : les transactions fermées ont perdu 690,00, limite 666,67. Les positions ouvertes conservent leur stop et leur objectif."},
	} {
		t.Run(c.lang, func(t *testing.T) {
			r := newPauseRig(t)
			r.pushover()
			if c.lang != "" {
				if _, _, err := settings.Write(ctx, r.d, settings.FromAPI, map[string]any{"language": c.lang}, nil); err != nil {
					t.Fatal(err)
				}
			}
			r.book(&m5, -690)
			p := r.expect("breach", true)
			var message, language string
			r.check(r.d.QueryRow(`SELECT event->>'message', COALESCE(event->>'language', '') FROM alert_deliveries`).Scan(&message, &language))
			if language != c.lang || message != c.want {
				t.Fatalf("event language %q message %q, want %q and %q", language, message, c.lang, c.want)
			}
			if p.Reason != "closed trades lost 690.00, limit 666.67" {
				t.Errorf("journal reason %q, want English", p.Reason)
			}
		})
	}
}

func TestHaltPushMessagesFollowTheLanguage(t *testing.T) {
	for _, c := range []struct{ lang, equity, drawdown string }{
		{"", "bot halted — equity -100.00, all positions closed", "bot halted — drawdown 1.0% (equity 990.00)"},
		{"es", "bot detenido — capital -100,00, todas las posiciones cerradas", "bot detenido — drawdown 1,0% (capital 990,00)"},
		{"de", "Bot angehalten — Kapital -100,00, alle Positionen geschlossen", "Bot angehalten — Drawdown 1,0% (Kapital 990,00)"},
		{"fr", "bot arrêté — capital -100,00, toutes les positions fermées", "bot arrêté — drawdown 1,0% (capital 990,00)"},
	} {
		t.Run(c.lang, func(t *testing.T) {
			open := func(d *sql.DB) {
				if _, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true, "language": c.lang}, nil); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("equity halt", func(t *testing.T) {
				d := setup(t, 1000)
				open(d)
				g := m5
				mustOpen(t, d, "big", OpenInput{Notional: 10000, Price: 100, Leverage: 10, Stop: 50, Granularity: &g})
				if _, err := MarkCombo(ctx, d, "m1", "WTI", m5, 89, 20, 0, bar(1), bar(2)); err != nil {
					t.Fatal(err)
				}
				checkMessage(t, d, c.lang, c.equity)
			})
			t.Run("drawdown halt", func(t *testing.T) {
				d := setup(t, 1000)
				open(d)
				g := m5
				mustOpen(t, d, "small", OpenInput{Notional: 100, Price: 100, Leverage: 10, Stop: 50, Granularity: &g})
				if _, err := MarkCombo(ctx, d, "m0", "WTI", m5, 100, 0.5, 0, bar(1), bar(2)); err != nil {
					t.Fatal(err)
				}
				if _, err := MarkCombo(ctx, d, "m1", "WTI", m5, 90, 0.5, 0, bar(2), bar(3)); err != nil {
					t.Fatal(err)
				}
				checkMessage(t, d, c.lang, c.drawdown)
			})
		})
	}
}

func checkMessage(t *testing.T, d *sql.DB, lang, want string) {
	t.Helper()
	var message, language string
	if err := d.QueryRow(`SELECT event->>'message', COALESCE(event->>'language', '') FROM alert_deliveries WHERE event->>'kind' = 'halt'`).Scan(&message, &language); err != nil {
		t.Fatal(err)
	}
	if language != lang || message != want {
		t.Fatalf("event language %q message %q, want %q and %q", language, message, lang, want)
	}
}
