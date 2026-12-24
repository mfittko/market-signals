package alert

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// Measures how long after its close an M1 flip is stored by the running cycle loop on a fake clock. READY is stored
// 5 s after each close and LAST 35 s after, as the last pair of a sweep. SLOW misses the first tick by 5 s.
func TestFlipRecordDelayAtTheCycleOffset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testutil.DB(t)
		setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "freshBars": 1.0,
			"watchers": "READY/USD|M1,LAST/USD|M1,SLOW/USD|M1"})
		start := time.Now() // a whole minute: the close of bar 0
		store := func(inst string, bar int, price float64) {
			t.Helper()
			if _, err := marketdata.Upsert(t.Context(), d, inst, "M1", []marketdata.Candle{{Time: start.Add(time.Duration(bar-1) * time.Minute),
				Open: 1001, High: 1020, Low: 980, Close: price, Complete: true}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, inst := range []string{"READY/USD", "LAST/USD", "SLOW/USD"} {
			var history []marketdata.Candle // 500 falling bars before bar 0
			for n := 500; n > 0; n-- {
				price := float64(1000 + n)
				history = append(history, marketdata.Candle{Time: start.Add(-time.Duration(n+1) * time.Minute), Open: price + 1, High: price + 1,
					Low: price, Close: price, Complete: true})
			}
			if _, err := marketdata.Upsert(t.Context(), d, inst, "M1", history); err != nil {
				t.Fatal(err)
			}
		}

		var got []string
		seen := map[string]bool{}
		measure := scheduler.Hook{Name: "measure", Run: func(ctx context.Context, _ scheduler.Cycle) error {
			for _, inst := range []string{"READY/USD", "LAST/USD", "SLOW/USD"} {
				rows, err := RecentSignals(ctx, d, inst, "M1", 10)
				if err != nil {
					return err
				}
				for _, s := range slices.Backward(rows) {
					closed := s.Time.Add(time.Minute)
					key := fmt.Sprintf("%s bar %d %s", inst, int(closed.Sub(start)/time.Minute), s.Signal)
					if !seen[key] {
						seen[key] = true
						got = append(got, key+" "+time.Since(closed).String())
					}
				}
			}
			return nil
		}}
		ctx, cancel := context.WithCancel(t.Context())
		r := &scheduler.Runner{DB: d, Hooks: []scheduler.Hook{notifyHook(d, discard, &notifyJudge{}), measure}, Log: discard}
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		for _, s := range []struct {
			at    time.Duration
			inst  string
			bar   int
			price float64
		}{
			{5 * time.Second, "READY/USD", 0, 1020},
			{35 * time.Second, "LAST/USD", 0, 1020},
			{55 * time.Second, "SLOW/USD", 0, 1020}, // after the tick at 50 s
			{65 * time.Second, "READY/USD", 1, 980},
			{65 * time.Second, "SLOW/USD", 1, 1020},
			{95 * time.Second, "LAST/USD", 1, 980},
		} {
			time.Sleep(time.Until(start.Add(s.at)))
			store(s.inst, s.bar, s.price)
		}
		time.Sleep(time.Until(start.Add(2 * time.Minute)))
		cancel()
		<-done

		for _, line := range got {
			t.Log("close to stored row:", line)
		}
		want := []string{"READY/USD bar 0 buy 50s", "LAST/USD bar 0 buy 50s",
			"READY/USD bar 1 sell 50s", "LAST/USD bar 1 sell 50s", "SLOW/USD bar 0 buy 1m50s"}
		if !slices.Equal(got, want) {
			t.Fatalf("delays %q, want %q", got, want)
		}
	})
}
