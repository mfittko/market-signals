package alert

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

func TestImpulseMatchesNode(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/impulse.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name string
		impulseInput
		Baseline []float64
		Pair     []marketdata.Candle
		Knobs    impulseSettings
		Want     impulseDecision
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 37 {
		t.Fatalf("got %d Node cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			in := c.impulseInput
			in.Instrument, in.Granularity, in.Location = "WTICO/USD", "M5", zone
			if got := impulseKnobs(in.Settings); got != c.Knobs {
				t.Errorf("settings %+v, want %+v", got, c.Knobs)
			}
			var closed []marketdata.Candle
			for i, v := range c.Baseline {
				at := c.Pair[0].Time.Add(time.Duration(i-len(c.Baseline)) * 5 * time.Minute)
				closed = append(closed, marketdata.Candle{Time: at, Volume: v, Complete: true})
			}
			for _, bar := range c.Pair {
				bar.Complete = true
				closed = append(closed, bar)
			}
			got := decideImpulse(in, closed)
			if !reflect.DeepEqual(got, c.Want) {
				actual, _ := json.Marshal(got)
				want, _ := json.Marshal(c.Want)
				t.Fatalf("got %s, want %s", actual, want)
			}
			if got.Row == nil {
				return
			}
			in.History = append(in.History, *got.Row)
			if again := decideImpulse(in, closed); again != (impulseDecision{Reason: "already processed"}) {
				t.Errorf("replay %+v", again)
			}
		})
	}
}

func TestImpulseCooldownTimeframe(t *testing.T) {
	for _, c := range []struct {
		granularity string
		elapsed     time.Duration
		cooldown    bool
	}{
		{"H01", time.Hour, true},
		{"M120", time.Hour, true},
		{"M01", 11 * time.Minute, false},
		{"X1", 50 * time.Minute, true},
		{"X1", 51 * time.Minute, false},
		{"H9223372036854775807", time.Hour, true},
	} {
		t.Run(c.granularity, func(t *testing.T) {
			at := time.Unix(3600, 0).UTC()
			in := impulseInput{Instrument: "WTICO/USD", Granularity: c.granularity, Notify: true, Location: time.UTC,
				Settings: map[string]any{"impulseVolWindow": 1.0}}
			in.History = []Signal{{Instrument: in.Instrument, Granularity: in.Granularity, Kind: "volume-impulse", Time: at.Add(-c.elapsed)}}
			closed := []marketdata.Candle{
				{Time: at.Add(-2 * time.Minute), Volume: 10, Complete: true},
				{Time: at.Add(-time.Minute), Open: 1, Close: 2, Volume: 20, Complete: true},
				{Time: at, Open: 1, Close: 2, Volume: 20, Complete: true},
			}
			got := decideImpulse(in, closed)
			if c.cooldown {
				if got != (impulseDecision{Reason: "impulse cooldown"}) {
					t.Fatalf("expected cooldown, got %+v", got)
				}
			} else if got.Event == nil || got.Row == nil {
				t.Fatalf("expected impulse, got %+v", got)
			}
		})
	}
}

func TestImpulseDefaultConsole(t *testing.T) {
	in := impulseInput{Instrument: "WTICO/USD", Granularity: "M1", Notify: true, Location: time.UTC,
		Settings: map[string]any{"impulseVolWindow": 1.0}}
	var closed []marketdata.Candle
	for i, volume := range []float64{10, 20, 20} {
		closed = append(closed, marketdata.Candle{Time: time.Unix(int64(i)*60, 0).UTC(), Open: 1, Close: 2, Volume: volume, Complete: true})
	}
	got := decideImpulse(in, closed)
	if got.Event == nil || !strings.HasPrefix(got.Event.DeepLink, DefaultConsole+"/instruments/") {
		t.Fatalf("default console event %+v", got.Event)
	}
}
