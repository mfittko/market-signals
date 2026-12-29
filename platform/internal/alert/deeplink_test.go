package alert

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// nodeData is platform/internal/alert/testdata/node.json, recorded from the Node engine by
// scripts/record-alert-testdata.mjs.
type nodeData struct {
	Payloads []struct {
		Name string            `json:"name"`
		Msg  string            `json:"msg"`
		Link string            `json:"link"`
		Want map[string]string `json:"want"`
	} `json:"payloads"`
	DeepLinks []struct {
		Name       string `json:"name"`
		ConsoleURL string `json:"consoleUrl"`
		Instrument string `json:"instrument"`
		Timeframe  string `json:"timeframe"`
		Time       string `json:"time"`
		Kind       string `json:"kind"`
		Want       string `json:"want"`
	} `json:"deepLinks"`
}

func readNode(t *testing.T) nodeData {
	t.Helper()
	b, err := os.ReadFile("testdata/node.json")
	if err != nil {
		t.Fatal(err)
	}
	var d nodeData
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPageLink(t *testing.T) {
	for base, want := range map[string]string{
		"": DefaultConsole + "/settings#bots", "  ": DefaultConsole + "/settings#bots",
		" https://desk.example/ ": "https://desk.example/settings#bots",
	} {
		if got := PageLink(base, "/settings#bots"); got != want {
			t.Errorf("consoleUrl %q: got %s, want %s", base, got, want)
		}
	}
}

func TestDeepLinkMatchesNode(t *testing.T) {
	d := readNode(t)
	if len(d.DeepLinks) != 3 {
		t.Fatalf("want the flip, impulse and default cases, got %d", len(d.DeepLinks))
	}
	got := map[string]string{}
	for _, c := range d.DeepLinks {
		bar, err := time.Parse(time.RFC3339, c.Time)
		if err != nil {
			t.Fatal(err)
		}
		// the bar time given in another zone gives the same link
		got[c.Name] = DeepLink(c.ConsoleURL, c.Instrument, c.Timeframe, bar.In(time.FixedZone("x", 2*3600)), c.Kind)
		if got[c.Name] != c.Want {
			t.Errorf("%s: got %s, want %s", c.Name, got[c.Name], c.Want)
		}
		if c.Name == "default" {
			for _, unset := range []string{"", "  "} {
				if l := DeepLink(unset, c.Instrument, c.Timeframe, bar, c.Kind); l != c.Want {
					t.Errorf("consoleUrl %q: got %s, want %s", unset, l, c.Want)
				}
			}
		}
	}
	if strings.Contains(got["flip"], "kind=") || !strings.HasSuffix(got["impulse"], "&kind=volume-impulse") {
		t.Errorf("kind parameter: flip %s, impulse %s", got["flip"], got["impulse"])
	}
}
