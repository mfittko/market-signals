package settings

import (
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestLanguageSetting(t *testing.T) {
	for _, v := range []any{"es", "de", "fr", "", nil} {
		if err := Check(FromAPI, "language", v); err != nil {
			t.Errorf("language %#v: %v", v, err)
		}
	}
	for _, v := range []any{"it", "en", "DE", " es", true, float64(1)} {
		err := Check(FromAPI, "language", v)
		if err == nil || !strings.Contains(err.Error(), "Choose English, Spanish, German or French") {
			t.Errorf("language %#v: got %v, want the refusal that names the recovery", v, err)
		}
	}
}

func TestLanguageSettingWriteAndClear(t *testing.T) {
	d := testutil.DB(t)
	for _, c := range []struct {
		value any
		want  any
	}{
		{"es", "es"},
		{"de", "de"},
		{"fr", "fr"},
		{"", nil},
		{nil, nil},
	} {
		patch := map[string]any{"language": c.value}
		if _, _, err := Write(t.Context(), d, FromAPI, patch, nil); err != nil {
			t.Fatalf("write %#v: %v", c.value, err)
		}
		snap, err := Load(t.Context(), d)
		if err != nil {
			t.Fatal(err)
		}
		if got := snap.Values["language"]; got != c.want {
			t.Fatalf("after %#v: language %#v, want %#v", c.value, got, c.want)
		}
	}
}

func TestUnknownStoredLanguageMeansEnglish(t *testing.T) {
	d := testutil.DB(t)
	testutil.StoreSettings(t, d, map[string]any{"language": "it"})
	snap, err := Load(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got := say.Language(snap.Values); got != "" {
		t.Fatalf("stored unknown language reads as %q, want English (empty)", got)
	}
}
