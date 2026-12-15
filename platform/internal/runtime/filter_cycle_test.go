package runtime

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// DecideFlip is the cycle's flip judge. A filter that outlives the hook deadline still commits its fail-open verdict
// and one delivery, because the commit ignores the deadline.
func TestFlipHookCommitsAFailOpenVerdictAfterTheDeadline(t *testing.T) {
	d := testutil.DB(t)
	for _, w := range []struct {
		origin settings.Origin
		patch  map[string]any
	}{
		{settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): "go"}},
		{settings.FromAPI, map[string]any{"watchers": "A/USD|M5", "PUSHOVER_ENABLED": true}},
	} {
		if _, _, err := settings.Write(t.Context(), d, w.origin, w.patch, nil); err != nil {
			t.Fatal(err)
		}
	}
	// 500 M5 bars that fall 0.25 a bar, then jump 5 up on the last: a fresh buy flip.
	t0 := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	var cs []marketdata.Candle
	price := 1000.0
	for i := range 500 {
		open := price
		price -= 0.25
		if i == 499 {
			price += 5.25
		}
		cs = append(cs, marketdata.Candle{Time: t0.Add(time.Duration(i) * 5 * time.Minute), Open: open, High: max(open, price) + 0.125,
			Low: min(open, price) - 0.125, Close: price, Volume: 1, Complete: true})
	}
	if _, err := marketdata.Upsert(t.Context(), d, "A/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	slow := chatFunc(func(ctx context.Context, _ map[string]any) (map[string]any, usage, error) {
		<-ctx.Done()
		return nil, usage{}, &ModelError{Reason: ReasonTimeout}
	})
	judge := func(ctx context.Context, inst, gran string, closed []marketdata.Candle) (FlipDecision, error) {
		return DecideFlip(ctx, FlipInput{Instrument: inst, Granularity: gran, Candles: closed, Location: time.UTC,
			Providers: []FilterProvider{{Name: "slow", Chat: slow}}})
	}
	start := t0.Add(500 * 5 * time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	hook := alert.FlipHook(d, slog.New(slog.NewTextHandler(io.Discard, nil)), &alert.Notify{Judge: judge, Location: time.UTC})
	if err := hook.Run(ctx, scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	rows, err := alert.RecentSignals(t.Context(), d, "A/USD", "M5", 10)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "filter error: The operation was aborted due to timeout"
	if len(rows) != 1 || rows[0].Verdict == nil || *rows[0].Verdict != "alert" || rows[0].Reason == nil || *rows[0].Reason != reason ||
		rows[0].Notified != 1 {
		t.Fatalf("rows %+v", rows)
	}
	got, err := alert.Deliveries(t.Context(), d, "A/USD|M5|2026-01-06T17:35:00Z|supertrend-flip")
	if err != nil || len(got) != 1 || got[0].Status != "pending" {
		t.Fatalf("deliveries %+v, err %v", got, err)
	}
}

// A repair moves the flip to the bar before while the first filter call outlasts the hook deadline. The commit pass
// rolls back, and the retry still commits the fail-open verdict, its delivery and the folded impulse of the last bar.
func TestFlipHookRetriesAMovedFlipAfterTheDeadline(t *testing.T) {
	d := testutil.DB(t)
	for _, w := range []struct {
		origin settings.Origin
		patch  map[string]any
	}{
		{settings.FromOperator, map[string]any{settings.JobOwnerKey("alerts"): "go"}},
		{settings.FromAPI, map[string]any{"watchers": "A/USD|M5", "PUSHOVER_ENABLED": true}},
	} {
		if _, _, err := settings.Write(t.Context(), d, w.origin, w.patch, nil); err != nil {
			t.Fatal(err)
		}
	}
	// 500 M5 bars that fall 0.25 a bar, then jump 5 up on the last: a fresh buy flip. The last two bars carry ten
	// times the volume: a buy impulse that closes at the last bar.
	t0 := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	var cs []marketdata.Candle
	price := 1000.0
	for i := range 500 {
		open := price
		price -= 0.25
		if i == 499 {
			price += 5.25
		}
		vol := 1.0
		if i >= 498 {
			vol = 10
		}
		cs = append(cs, marketdata.Candle{Time: t0.Add(time.Duration(i) * 5 * time.Minute), Open: open, High: max(open, price) + 0.125,
			Low: min(open, price) - 0.125, Close: price, Volume: vol, Complete: true})
	}
	if _, err := marketdata.Upsert(t.Context(), d, "A/USD", "M5", cs); err != nil {
		t.Fatal(err)
	}
	// The repair moves the jump to bar 498 and keeps both bars rising.
	repaired := []marketdata.Candle{
		{Time: cs[498].Time, Open: 875.5, High: 880.125, Low: 875.375, Close: 880, Volume: 10, Complete: true},
		{Time: cs[499].Time, Open: 880, High: 880.375, Low: 879.875, Close: 880.25, Volume: 10, Complete: true},
	}
	var calls atomic.Int32
	slow := chatFunc(func(ctx context.Context, _ map[string]any) (map[string]any, usage, error) {
		if calls.Add(1) == 1 {
			<-ctx.Done()
			if _, err := marketdata.Upsert(context.Background(), d, "A/USD", "M5", repaired); err != nil {
				t.Error(err)
			}
		}
		return nil, usage{}, &ModelError{Reason: ReasonTimeout}
	})
	judge := func(ctx context.Context, inst, gran string, closed []marketdata.Candle) (FlipDecision, error) {
		return DecideFlip(ctx, FlipInput{Instrument: inst, Granularity: gran, Candles: closed, Location: time.UTC,
			Providers: []FilterProvider{{Name: "slow", Chat: slow}}})
	}
	start := t0.Add(500 * 5 * time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	hook := alert.FlipHook(d, slog.New(slog.NewTextHandler(io.Discard, nil)), &alert.Notify{Judge: judge, Location: time.UTC})
	if err := hook.Run(ctx, scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	rows, err := alert.RecentSignals(t.Context(), d, "A/USD", "M5", 10)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "filter error: The operation was aborted due to timeout"
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	imp, flip := rows[0], rows[1]
	if flip.Kind != "supertrend-flip" || !flip.Time.Equal(cs[498].Time) || flip.Verdict == nil || *flip.Verdict != "alert" ||
		flip.Reason == nil || *flip.Reason != reason || flip.Notified != 1 {
		t.Fatalf("flip %+v", flip)
	}
	if imp.Kind != "volume-impulse" || !imp.Time.Equal(cs[499].Time) || imp.Reason == nil || *imp.Reason != "flip alert already sent" {
		t.Fatalf("impulse %+v", imp)
	}
	got, err := alert.Deliveries(t.Context(), d, "A/USD|M5|2026-01-06T17:30:00Z|supertrend-flip")
	if err != nil || len(got) != 1 || got[0].Status != "pending" {
		t.Fatalf("deliveries %+v, err %v", got, err)
	}
}
