package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// The expected values follow the engine's signalOutcomes on the same rows: dir * (close - price) / price * 100,
// rounded to 3 decimals, with prices away from the rounding edges.
func TestRecentSignalsWithOutcomesMatchTheEngine(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	bar := func(i int) time.Time { return t0.Add(time.Duration(i) * 5 * time.Minute) }
	for i := 0; i <= 10; i++ { // close 100 + i
		if _, err := d.ExecContext(ctx, `INSERT INTO candles VALUES ('WTICO/USD','M5',$1,1,1,1,$2,1)`, db.TS(bar(i)), 100+float64(i)); err != nil {
			t.Fatal(err)
		}
	}
	type row struct {
		bar          int
		kind, signal string
		price        any
	}
	for _, r := range []row{
		{0, "supertrend-flip", "buy", 100},
		{0, "volume-impulse", "sell", 100},
		{1, "volume-impulse", "sell", 101}, // never the adverse flip of the buy at bar 0
		{3, "supertrend-flip", "sell", 103.5},
		{7, "supertrend-flip", "buy", 107.25},
		{8, "supertrend-flip", "sell", nil},
		{9, "volume-impulse", "buy", 108},
		{10, "volume-impulse", "buy", 0},
	} {
		if _, err := d.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD','M5',$1,$2,$3,$4)`,
			db.TS(bar(r.bar)), r.kind, r.signal, r.price); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ('WTICO/USD','H1',$1,'supertrend-flip','buy',1)`, db.TS(bar(10))); err != nil {
		t.Fatal(err)
	}

	rows, err := RecentSignals(ctx, d, "WTICO/USD", "M5", 20)
	if err != nil {
		t.Fatal(err)
	}
	if err := WithOutcomes(ctx, d, rows); err != nil {
		t.Fatal(err)
	}
	f := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return fmt.Sprint(*p)
	}
	var got []string
	for _, s := range rows {
		got = append(got, fmt.Sprintf("%s %s %s out=%s adv=%s open=%v", s.Time.Format("15:04"), s.Kind, s.Signal, f(s.OutcomePct), f(s.AdverseOutcomePct), s.AdverseOpen))
	}
	want := []string{
		"10:50 volume-impulse buy out=null adv=null open=false",   // a zero price
		"10:45 volume-impulse buy out=null adv=1.852 open=true",   // no 6th bar; no later sell flip: to the newest close
		"10:40 supertrend-flip sell out=null adv=null open=false", // a null price
		"10:35 supertrend-flip buy out=null adv=null open=false",  // the next sell flip has a null price
		"10:15 supertrend-flip sell out=-5.314 adv=-3.623 open=false",
		"10:05 volume-impulse sell out=-5.941 adv=-6.188 open=false",
		"10:00 volume-impulse sell out=-6 adv=-7.25 open=false", // an impulse and a flip on one bar: the impulse first
		"10:00 supertrend-flip buy out=6 adv=3.5 open=false",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got\n%v\nwant\n%v", got, want)
	}

	// the newest 3 rows hold 2 impulses, which take no place in the flip limit
	flips, err := RecentFlips(ctx, d, "WTICO/USD", "M5", 3)
	if err != nil || len(flips) != 3 {
		t.Fatalf("the newest 3 flips: %v %+v", err, flips)
	}
	for i, b := range []int{8, 7, 3} {
		if flips[i].Kind != "supertrend-flip" || !flips[i].Time.Equal(bar(b)) {
			t.Fatalf("flip %d: %+v", i, flips[i])
		}
	}

	limited, err := RecentSignals(ctx, d, "WTICO/USD", "M5", 3)
	if err != nil || len(limited) != 3 || !limited[2].Time.Equal(bar(8)) || limited[0].OutcomePct != nil {
		t.Fatalf("the newest 3, without outcomes: %v %+v", err, limited)
	}
}

func TestGoOwnsAlertsReadsTheFlag(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	if GoOwnsAlerts(ctx, d) {
		t.Fatal("unset is node")
	}
	for owner, want := range map[string]bool{"node": false, "go": true} {
		if _, _, err := settings.Write(ctx, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): owner}, nil); err != nil {
			t.Fatal(err)
		}
		if GoOwnsAlerts(ctx, d) != want {
			t.Fatalf("%s: want %v", owner, want)
		}
	}
	// with the flag go, a settings read error counts as node
	if _, _, err := settings.Write(ctx, d, settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): "go"}, nil); err != nil {
		t.Fatal(err)
	}
	if !GoOwnsAlerts(ctx, d) {
		t.Fatal("go: want true")
	}
	if _, err := d.ExecContext(ctx, `DROP TABLE settings`); err != nil {
		t.Fatal(err)
	}
	if GoOwnsAlerts(ctx, d) {
		t.Fatal("a settings read error is node")
	}
}

// A sell whose comparison close equals its price has a zero return, never a negative zero, which JSON would write as -0.
func TestWithOutcomesWritesZeroNotNegativeZero(t *testing.T) {
	d := testutil.DB(t)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if _, err := d.Exec(`INSERT INTO candles VALUES ('WTICO/USD','M1',$1,1,1,1,70,1)`, db.TS(at.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	rows := []Signal{{Instrument: "WTICO/USD", Granularity: "M1", Time: at, Kind: "volume-impulse", Signal: "sell", Price: new(float64)}}
	*rows[0].Price = 70
	if err := WithOutcomes(context.Background(), d, rows); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(rows[0].AdverseOutcomePct); err != nil || string(b) != "0" {
		t.Fatalf("got %s %v", b, err)
	}
}
