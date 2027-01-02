package alpaca

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestAlpacaStopMessageFollowsTheLanguage(t *testing.T) {
	for _, c := range []struct{ lang, want string }{
		{"", "The Alpaca test account differs from our record. No new order leaves. Look at both sides, disconnect, and connect a new test account."},
		{"es", "La cuenta de prueba de Alpaca no coincide con nuestro registro. No sale ningún pedido nuevo. Revisa ambos lados, desconecta y conecta una cuenta de prueba nueva."},
		{"de", "Das Alpaca-Testkonto weicht von unserem Protokoll ab. Keine neue Order wird gesendet. Beide Seiten prüfen, Verbindung trennen und ein neues Testkonto verbinden."},
		{"fr", "Le compte de test Alpaca diffère de notre registre. Aucun nouvel ordre n'est envoyé. Vérifiez les deux côtés, déconnectez et connectez un nouveau compte de test."},
	} {
		t.Run(c.lang, func(t *testing.T) {
			d := connected(t)
			patch := map[string]any{}
			if c.lang != "" {
				patch["language"] = c.lang
			}
			if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, patch, nil); err != nil {
				t.Fatal(err)
			}
			l := &Loop{DB: d, Log: slog.New(slog.DiscardHandler), conn: Connection{Key: key, Account: accountID}}
			now := time.Date(2026, 1, 5, 15, 30, 0, 0, time.UTC)
			if err := l.store(t.Context(), now, &Record{}, nil, "diff", true); err != nil {
				t.Fatal(err)
			}
			var message, language string
			if err := d.QueryRow(`SELECT event->>'message', COALESCE(event->>'language', '') FROM alert_deliveries`).Scan(&message, &language); err != nil {
				t.Fatal(err)
			}
			if language != c.lang || message != c.want {
				t.Fatalf("event language %q message %q, want %q and %q", language, message, c.lang, c.want)
			}
			if s := StopRecovery; s != "Look at both sides, disconnect, and connect a new test account." {
				t.Fatalf("StopRecovery changed: %q", s)
			}
		})
	}
}
