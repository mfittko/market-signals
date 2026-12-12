package runtime_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/golden"
	"github.com/mfittko/market-signals/platform/internal/runtime"
)

func TestGoldenDecisions(t *testing.T) {
	data, err := os.ReadFile("../../../test/golden/decisions.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := golden.Decode(data, "decisions")
	if err != nil {
		t.Fatal(err)
	}
	stops := map[string]string{
		"open":         "completed",
		"close":        "completed",
		"hold":         "completed",
		"malformed":    "malformed decision",
		"missing-stop": "malformed decision",
		"empty":        "empty model reply",
	}
	for _, c := range fixture.Cases {
		stop, ok := stops[c.Name]
		if !ok {
			t.Fatalf("unexpected or duplicate case %q", c.Name)
		}
		delete(stops, c.Name)
		t.Run(c.Name, func(t *testing.T) {
			var in struct {
				Kind  string
				Reply *string
			}
			if err := json.Unmarshal(c.Input, &in); err != nil {
				t.Fatal(err)
			}
			if in.Kind != "decision" || in.Reply == nil {
				t.Fatalf("invalid input: %s", c.Input)
			}
			srv, reqs := fakeLLM(t, text(*in.Reply))
			gw, _ := gateway(fixed(srv.URL), nil)
			out, err := (&runtime.LLM{GW: gw}).Run(t.Context(), input(&fakeTools{}, 0))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(*reqs); got != 1 {
				t.Errorf("got %d provider requests, want 1", got)
			}
			if out == nil || out.Proposal == nil || out.StopReason != stop {
				t.Fatalf("want proposal with stop reason %q, got %+v", stop, out)
			}
			d := out.Proposal
			if stop == "completed" {
				if d.Action != c.Name {
					t.Errorf("got action %q, want %q", d.Action, c.Name)
				}
				if err := golden.Match(d, c.Expected); err != nil {
					t.Error(err)
				}
				return
			}
			if string(c.Expected) != "null" {
				t.Errorf("want Node rejection, got %s", c.Expected)
			}
			if d.Action != "hold" || strings.TrimSpace(d.Reasoning) == "" {
				t.Errorf("want a reasoned hold, got %+v", d)
			}
		})
	}
	for name := range stops {
		t.Errorf("missing decision case %q", name)
	}
}
