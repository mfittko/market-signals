package runtime

import (
	"context"
	"io"
	"log/slog"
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
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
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
