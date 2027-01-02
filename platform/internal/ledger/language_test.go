package ledger

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

// rawLanguage stores a language row without its JSON check, so languageIn meets a malformed value.
func rawLanguage(t *testing.T, d *sql.DB, value string) {
	t.Helper()
	c, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, "PRAGMA ignore_check_constraints=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, "INSERT INTO settings (key, value, revision) SELECT 'language', ?, max(revision) FROM settings_revisions", value); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, "PRAGMA ignore_check_constraints=OFF"); err != nil {
		t.Fatal(err)
	}
}

// failingLanguageRead replaces settings with a view whose language read raises, as a damaged store does.
func failingLanguageRead(t *testing.T, d *sql.DB) {
	t.Helper()
	if _, err := d.Exec(`ALTER TABLE settings RENAME TO stored_settings;
		CREATE VIEW settings AS SELECT key, CASE key WHEN 'language' THEN json('{') ELSE value END AS value FROM
		(SELECT key, value FROM stored_settings UNION ALL SELECT 'language', '')`); err != nil {
		t.Fatal(err)
	}
	var value string
	err := d.QueryRow("SELECT value FROM settings WHERE key='language'").Scan(&value)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the read of language does not fail: %q, %v", value, err)
	}
}

func TestPausePushMessageFollowsTheLanguage(t *testing.T) {
	const english = "WTI M5 paused: closed trades lost 690.00, limit 666.67. Open positions keep their stop and target."
	for _, c := range []struct {
		name    string
		lang    string
		want    string
		prepare func(*testing.T, *sql.DB)
	}{
		{"English", "", english, nil},
		{"es", "es", "WTI M5 en pausa: las operaciones cerradas perdieron 690,00, límite 666,67. Las posiciones abiertas conservan su stop y objetivo.", nil},
		{"de", "de", "WTI M5 pausiert: geschlossene Trades verloren 690,00, Limit 666,67. Offene Positionen behalten ihren Stop und ihr Ziel.", nil},
		{"fr", "fr", "WTI M5 en pause : les transactions fermées ont perdu 690,00, limite 666,67. Les positions ouvertes conservent leur stop et leur objectif.", nil},
		{"malformed language row", "", english, func(t *testing.T, d *sql.DB) { rawLanguage(t, d, "not JSON") }},
		{"failing language read", "", english, failingLanguageRead},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.pushover()
			if c.prepare != nil {
				c.prepare(t, r.d)
			} else if c.lang != "" {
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
	const englishEquity = "bot halted — equity -100.00, all positions closed"
	const englishDrawdown = "bot halted — drawdown 1.0% (equity 990.00)"
	for _, c := range []struct {
		name, lang, equity, drawdown string
		prepare                      func(*testing.T, *sql.DB)
	}{
		{"English", "", englishEquity, englishDrawdown, nil},
		{"es", "es", "bot detenido — capital -100,00, todas las posiciones cerradas", "bot detenido — drawdown 1,0% (capital 990,00)", nil},
		{"de", "de", "Bot angehalten — Kapital -100,00, alle Positionen geschlossen", "Bot angehalten — Drawdown 1,0% (Kapital 990,00)", nil},
		{"fr", "fr", "bot arrêté — capital -100,00, toutes les positions fermées", "bot arrêté — drawdown 1,0% (capital 990,00)", nil},
		{"malformed language row", "", englishEquity, englishDrawdown, func(t *testing.T, d *sql.DB) { rawLanguage(t, d, "not JSON") }},
		{"failing language read", "", englishEquity, englishDrawdown, failingLanguageRead},
	} {
		t.Run(c.name, func(t *testing.T) {
			open := func(d *sql.DB) {
				values := map[string]any{"PUSHOVER_ENABLED": true}
				if c.lang != "" && c.prepare == nil {
					values["language"] = c.lang
				}
				if _, _, err := settings.Write(ctx, d, settings.FromAPI, values, nil); err != nil {
					t.Fatal(err)
				}
				if c.prepare != nil {
					c.prepare(t, d)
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
