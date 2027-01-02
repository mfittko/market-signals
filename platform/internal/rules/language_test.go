package rules

import (
	"testing"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestRuleFireMessageFollowsTheLanguage(t *testing.T) {
	for _, c := range []struct{ lang, want string }{
		{"", "A/USD M5 alert rule 1 fired at close 101"},
		{"es", "A/USD M5 la regla de alerta 1 se activó al cierre 101"},
		{"de", "A/USD M5 Alarmregel 1 wurde beim Schluss 101 ausgelöst"},
		{"fr", "A/USD M5 la règle d'alerte 1 s'est déclenchée à la clôture 101"},
	} {
		t.Run(c.lang, func(t *testing.T) {
			r := newEvalRig(t)
			r.notify(true)
			patch := map[string]any{}
			if c.lang != "" {
				patch["language"] = c.lang
			}
			if _, _, err := settings.Write(t.Context(), r.s.DB, settings.FromAPI, patch, nil); err != nil {
				t.Fatal(err)
			}
			r.create(rule("A/USD", "repeat", 0, above100))
			r.store("A/USD", flats(30, at(10, 0))...)
			r.store("A/USD", flat(at(10, 5), 101))
			r.run(at(10, 10))
			var message, language string
			if err := r.s.DB.QueryRow(`SELECT event->>'message', COALESCE(event->>'language', '') FROM alert_deliveries`).Scan(&message, &language); err != nil {
				t.Fatal(err)
			}
			if language != c.lang || message != c.want {
				t.Fatalf("event language %q message %q, want %q and %q", language, message, c.lang, c.want)
			}
		})
	}
}
