package evaluation

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReviewPushMessageFollowsTheLanguage(t *testing.T) {
	header := map[string]string{
		"":   "Weekly strategy review: 0 keep, 0 watch, 0 retire, 0 too early",
		"es": "Revisión semanal de estrategias: 0 conservar, 0 vigilar, 0 retirar, 0 aún prematuro",
		"de": "Wöchentliche Strategieprüfung: 0 behalten, 0 beobachten, 0 aussortieren, 0 noch zu früh",
		"fr": "Revue hebdomadaire des stratégies : 0 garder, 0 surveiller, 0 retirer, 0 trop tôt",
	}
	for lang, want := range header {
		t.Run(lang, func(t *testing.T) {
			d := seeded(t)
			goBot(t, d, map[string]any{})
			if lang != "" {
				set(t, d, map[string]any{"language": lang})
			}
			tick(t, d, saturday)
			if got := messages(t, d); len(got) != 1 || got[0] != want {
				t.Fatalf("messages %q, want [%q]", got, want)
			}
			var language string
			if err := d.QueryRow(`SELECT COALESCE(event->>'language', '') FROM alert_deliveries`).Scan(&language); err != nil {
				t.Fatal(err)
			}
			if language != lang {
				t.Fatalf("event language %q, want %q", language, lang)
			}
		})
	}
}

func TestReviewMessageTranslatesVerdictWords(t *testing.T) {
	entry := func(name string, version int, verdict string) ReviewEntry {
		return ReviewEntry{Name: name, Version: version, Verdict: verdict}
	}
	of := func(entries ...ReviewEntry) Review { return Review{Entries: entries} }
	for _, c := range []struct {
		lang, header, change, was, now string
	}{
		{"", "Weekly strategy review: %d keep, %d watch, %d retire, %d too early", "\n%s v%d: %s, now %s", "too early", "watch"},
		{"es", "Revisión semanal de estrategias: %d conservar, %d vigilar, %d retirar, %d aún prematuro", "\n%s v%d: %s, ahora %s", "aún prematuro", "vigilar"},
		{"de", "Wöchentliche Strategieprüfung: %d behalten, %d beobachten, %d aussortieren, %d noch zu früh", "\n%s v%d: %s, jetzt %s", "noch zu früh", "beobachten"},
		{"fr", "Revue hebdomadaire des stratégies : %d garder, %d surveiller, %d retirer, %d trop tôt", "\n%s v%d : %s, maintenant %s", "trop tôt", "surveiller"},
	} {
		now := of(entry("Trend", 3, Watch), entry("B", 1, Keep))
		earlier := []Review{of(entry("Trend", 3, TooEarly), entry("B", 1, Keep))}
		want := fmt.Sprintf(c.header, 1, 1, 0, 0) + fmt.Sprintf(c.change, "Trend", 3, c.was, c.now)
		if got := reviewMessage(now, earlier, c.lang); got != want {
			t.Errorf("%s:\n got %q\nwant %q", c.lang, got, want)
		}
	}
}

func TestWeeklyReviewFitsThePushLimitInEveryLanguage(t *testing.T) {
	names := make([]string, 8)
	for i := range names {
		names[i] = strings.Repeat(string(rune('A'+i)), 64)
	}
	verdicts := []string{Keep, Watch, Retire, TooEarly}
	for _, was := range verdicts {
		for _, nowVerdict := range verdicts {
			if was == nowVerdict {
				continue
			}
			var earlierEntries, nowEntries []ReviewEntry
			for _, name := range names {
				earlierEntries = append(earlierEntries, ReviewEntry{Name: name, Version: 1, Verdict: was})
				nowEntries = append(nowEntries, ReviewEntry{Name: name, Version: 1, Verdict: nowVerdict})
			}
			now := Review{Entries: nowEntries}
			earlier := []Review{{Entries: earlierEntries}}
			for _, lang := range []string{"", "es", "de", "fr"} {
				msg := reviewMessage(now, earlier, lang)
				if n := utf8.RuneCountInString(msg); n >= 1024 {
					t.Errorf("%s %s->%s: %d code points, want below the 1024 push limit", lang, was, nowVerdict, n)
				}
				if got := strings.Count(msg, "\n"); got != 8 {
					t.Errorf("%s %s->%s: %d change lines, want 8 in %q", lang, was, nowVerdict, got, msg)
				}
				for _, name := range names {
					if !strings.Contains(msg, name) {
						t.Errorf("%s %s->%s: message loses the strategy %q", lang, was, nowVerdict, name)
					}
				}
			}
		}
	}
}
