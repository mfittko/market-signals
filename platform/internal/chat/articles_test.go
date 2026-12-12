package chat

import (
	"errors"
	"testing"
)

func TestFXEmpireArticlesLimits(t *testing.T) {
	const recording = `{"meta":{"degraded":false}, "articles":[{"title":"Sample","fullUrl":"https://example.test/a"}]}`
	for _, tc := range []struct {
		hours, items         any
		wantHours, wantItems int
	}{
		{1, 1, 1, 1}, {72.0, 20.0, 72, 20}, {48.0, 9, 48, 9},
		{nil, nil, 12, 6}, {0, 0, 12, 6}, {-1, -1, 12, 6},
		{73, 2, 12, 2}, {21, 21, 21, 6}, {1.5, 2.5, 12, 6},
		{"4", "3", 12, 6}, {true, false, 12, 6},
	} {
		got, err := fxEmpireArticles(tc.hours, tc.items, func(hours, items int) (string, error) {
			if hours != tc.wantHours || items != tc.wantItems {
				t.Errorf("args (%#v, %#v) yielded (%d, %d), want (%d, %d)", tc.hours, tc.items, hours, items, tc.wantHours, tc.wantItems)
			}
			return recording, nil
		})
		if err != nil || got != recording {
			t.Fatalf("got %q, %v, want unchanged articles", got, err)
		}
	}
}

func TestFXEmpireArticlesMatchesNode(t *testing.T) {
	const note = `"note":"No articles in the window from either the live SSR source or the legacy hub. Use web search for current market news instead of retrying."`
	for _, tc := range []struct{ recording, want string }{
		{`{"articles":[],"meta":{"hours":12,"degraded":true}}`, `{"articles":[],"meta":{"hours":12,"degraded":true},` + note + `}`},
		{`{"articles":null}`, `{"articles":null,` + note + `}`},
		{`{"note":"old"}`, `{` + note + `}`},
		{"bad JSON", "bad JSON"},
		{"null", "null"},
	} {
		got, err := fxEmpireArticles(nil, nil, func(int, int) (string, error) { return tc.recording, nil })
		if err != nil || got != tc.want {
			t.Errorf("got %q, %v, want %q", got, err, tc.want)
		}
	}
}

func TestFXEmpireArticlesSourceError(t *testing.T) {
	want := errors.New("source failed")
	_, err := fxEmpireArticles(nil, nil, func(int, int) (string, error) { return "", want })
	if !errors.Is(err, want) {
		t.Errorf("got %v, want %v", err, want)
	}
}
