package runtime

import "testing"

func TestFlipPushMessageFollowsTheLanguage(t *testing.T) {
	var fixture nodeFlip
	for _, c := range nodeFlips(t) {
		if c.Name == "unfiltered" {
			fixture = c
		}
	}
	if fixture.Name == "" {
		t.Fatal("filter fixture unfiltered is missing")
	}
	for _, tc := range []struct{ lang, want string }{
		{"", "WTICO/USD M5 SELL @ 78.349 — flip 12:10, win rate 25% [low-confidence]"},
		{"es", "WTICO/USD M5 VENTA @ 78.349 — giro 12:10, tasa de acierto 25% [poca confianza]"},
		{"de", "WTICO/USD M5 VERKAUF @ 78.349 — Flip 12:10, Trefferquote 25% [geringe Zuversicht]"},
		{"fr", "WTICO/USD M5 VENTE @ 78.349 — retournement 12:10, taux de réussite 25% [faible confiance]"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			in := fixture.input(t)
			if tc.lang != "" {
				in.Settings["language"] = tc.lang
			}
			got, err := DecideFlip(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if got.Event == nil || got.Event.Language != tc.lang || got.Event.Message != tc.want {
				t.Fatalf("event %+v, want language %q and message %q", got.Event, tc.lang, tc.want)
			}
		})
	}
}
