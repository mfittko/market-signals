package alert

import (
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestNoTradeLongImpulseWindow(t *testing.T) {
	const inst = "WTICO/USD"
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{"jobOwner.alerts": "go", "watchers": inst + "|M5", "impulseVolWindow": 499.0})
	storeSeries(t, d, inst, 0, 500, 500)
	cs, err := marketdata.Recent(t.Context(), d, inst, "M5", 501)
	if err != nil {
		t.Fatal(err)
	}
	cs[499].Open = cs[499].Close - .25
	cs[499].Volume, cs[500].Volume, cs[500].Spread = 3, 3, 1
	if _, err := marketdata.Upsert(t.Context(), d, inst, "M5", cs); err != nil {
		t.Fatal(err)
	}
	setFlipSettings(t, d, map[string]any{"impulseVolWindow": 2147483647.0})
	runFlips(t, d, 500)
	wantRows(t, flipRows(t, d, inst), "01-06T17:40 supertrend-flip buy 880 100 muted spread wide 0")
	setFlipSettings(t, d, map[string]any{"impulseVolWindow": 499.0})
	runFlips(t, d, 500)
	wantRows(t, flipRows(t, d, inst), "01-06T17:40 volume-impulse buy 880 null muted spread wide 0",
		"01-06T17:40 supertrend-flip buy 880 100 muted spread wide 0")
}

func TestNoTradeImpulseWithoutFlip(t *testing.T) {
	const inst = "WTICO/USD"
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{"jobOwner.alerts": "go", "watchers": inst + "|M5", "impulseVolWindow": 1.0})
	for _, i := range []int{20, 47, 48} {
		var cs []marketdata.Candle
		for n, v := range []float64{1, 3, 3} {
			cs = append(cs, marketdata.Candle{Time: m5(i - 2 + n), Open: 99, Close: 100, Volume: v, Complete: true})
		}
		if _, err := marketdata.Upsert(t.Context(), d, inst, "M5", cs); err != nil {
			t.Fatal(err)
		}
		runFlips(t, d, i)
	}
	// No quote or ATR. The first candidate is outside thin hours and the last is on cooldown.
	wantRows(t, flipRows(t, d, inst), "01-05T03:55 volume-impulse buy 100 null muted thin hour 0")
}

func TestNoTradeSignals(t *testing.T) {
	const inst = "WTICO/USD"
	for _, tc := range []struct {
		name, ask, reason string
		thin, off, older  bool
	}{
		{"below", "99.99", "", false, false, false},
		{"equal", "100.1", "", false, false, false},
		{"above", "100.11", "spread wide", false, false, false},
		{"hour", "99.99", "thin hour", true, false, false},
		{"both", "100.11", "spread wide, thin hour", true, false, false},
		{"off spread", "100.11", "", false, true, false},
		{"off hour", "99.99", "", true, true, false},
		{"off both", "100.11", "", true, true, false},
		{"older fresh flip", "100.11", "spread wide", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			setFlipSettings(t, d, map[string]any{"jobOwner.alerts": "go", "watchers": inst + "|M5", "PUSHOVER_ENABLED": true})
			if tc.off {
				setFlipSettings(t, d, map[string]any{"noTradeGateEnabled": false})
			}
			i := 499
			if tc.thin {
				i = 623 // 03:55 UTC
			}
			at := m5(i)
			// True range 1 until the jump to 100. Its range of 11 makes ATR(10) exactly 2.
			var cs []marketdata.Candle
			for n := 499; n > 0; n-- {
				o := 89 + float64(n)*0.25
				cs = append(cs, marketdata.Candle{Time: m5(i - n), Open: o, High: o + .25, Low: o - .75, Close: o - .25, Volume: 1, Complete: true})
			}
			cs[498].Open, cs[498].Volume = 88.75, 4
			payload := fmt.Sprintf(`{"candles":[{"time":%q,"complete":true,"volume":4,"mid":{"o":89,"h":100,"l":89,"c":100},"bid":{"c":"99.5"},"ask":{"c":%q}}]}`, at.Format(time.RFC3339), tc.ask)
			bar, err := marketdata.ParseCandles([]byte(payload))
			if err != nil {
				t.Fatal(err)
			}
			cs = append(cs, bar...)
			if tc.older {
				i++
				cs = append(cs, marketdata.Candle{Time: m5(i), Open: 100, High: 101, Low: 99, Close: 100, Complete: true})
			}
			if _, err := marketdata.Upsert(ctx, d, inst, "M5", cs); err != nil {
				t.Fatal(err)
			}
			runFlips(t, d, i)
			runFlips(t, d, i)
			rows, err := RecentSignals(ctx, d, inst, "M5", 10)
			if err != nil || len(rows) == 0 || rows[len(rows)-1].Kind != "supertrend-flip" {
				t.Fatalf("missing flip: %+v %v", rows, err)
			}
			if tc.reason == "" {
				if len(rows) != 1 || rows[0].Verdict != nil || rows[0].Reason != nil {
					t.Fatalf("baseline changed: %+v", rows)
				}
			} else {
				for _, r := range rows {
					if !r.Time.Equal(at) || r.Verdict == nil || *r.Verdict != "muted" || r.Reason == nil || *r.Reason != tc.reason || r.Notified != 0 {
						t.Fatalf("want muted %q: %+v", tc.reason, r)
					}
				}
				if !tc.older && (len(rows) != 2 || rows[0].Kind != "volume-impulse") {
					t.Fatalf("missing impulse: %+v", rows)
				}
			}
			snap, err := settings.Load(ctx, d)
			if err != nil {
				t.Fatal(err)
			}
			decision := decideImpulse(impulseInput{Instrument: inst, Granularity: "M5", Settings: snap.Values, Notify: true, Location: time.UTC}, cs[:500])
			if decision.Row == nil || (decision.Event != nil) != (tc.reason == "") {
				t.Fatalf("unexpected event: %+v", decision)
			}
			if decision.Event != nil {
				enqueue(t, d, *decision.Event)
			}
			if _, err := d.Exec("UPDATE alert_deliveries SET next_attempt_at=?", db.TS(at)); err != nil {
				t.Fatal(err)
			}
			clk := &clock{t: at.Add(5 * time.Minute)}
			fake := &fakeAdapter{clk: clk}
			want := 0
			if tc.reason == "" {
				want = 1
			}
			if err := dispatcher(d, clk, fake).Tick(ctx); err != nil || len(fake.calls) != want {
				t.Fatalf("fake Pushover: %v %v", fake.calls, err)
			}
		})
	}
}
