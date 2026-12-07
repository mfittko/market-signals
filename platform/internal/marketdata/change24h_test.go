package marketdata

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const changeInstrument = "TEST/CHANGE"

// at is one stored bar: its open time and close.
type at struct {
	t     time.Time
	close float64
}

func storeCloses(t *testing.T, d *sql.DB, granularity string, bars ...at) {
	t.Helper()
	var cs []Candle
	for _, b := range bars {
		cs = append(cs, Candle{Time: b.t, Open: b.close, High: b.close, Low: b.close, Close: b.close, Volume: 1, Complete: true})
	}
	if _, err := Upsert(context.Background(), d, changeInstrument, granularity, cs); err != nil {
		t.Fatal(err)
	}
}

func wantPct(t *testing.T, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("change24hPct: got %v, want %v", got, want)
	}
}

func TestChange24hBaseIsTheStoredM5CloseNearestADayAgo(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	day := now.Add(-24 * time.Hour)
	d := testutil.DB(t)
	storeCloses(t, d, "M5", at{day.Add(-7 * time.Minute), 80}, at{day.Add(2 * time.Minute), 50}, at{now.Add(-10 * time.Minute), 60})
	// a newer row of another timeframe does not move the choice away from M5
	storeCloses(t, d, "H1", at{now.Add(-time.Minute), 999})

	wantPct(t, Change24h(ctx, d, changeInstrument, nil, now), 20) // (60-50)/50, the newest M5 close over the nearest base
	tail := Candle{Time: now, Close: 75}
	wantPct(t, Change24h(ctx, d, changeInstrument, &tail, now), 50) // the forming bar's close is the numerator
	tail.Close = 0
	wantPct(t, Change24h(ctx, d, changeInstrument, &tail, now), 20) // a tail without a price falls back to the newest close

	// at equal distance the earlier bar is the base
	e := testutil.DB(t)
	storeCloses(t, e, "M5", at{day.Add(-5 * time.Minute), 40}, at{day.Add(5 * time.Minute), 50}, at{now.Add(-10 * time.Minute), 60})
	wantPct(t, Change24h(ctx, e, changeInstrument, nil, now), 50)
}

func TestChange24hRejectsABaseOlderThan26Hours(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	d := testutil.DB(t)
	storeCloses(t, d, "M5", at{now.Add(-27 * time.Hour), 50}, at{now.Add(-10 * time.Minute), 60})
	if got := Change24h(ctx, d, changeInstrument, nil, now); got != nil {
		t.Fatalf("a base 27 h old must leave the quote's own value: %v", *got)
	}
	// 25 h old is inside the bound
	e := testutil.DB(t)
	storeCloses(t, e, "M5", at{now.Add(-25 * time.Hour), 50}, at{now.Add(-10 * time.Minute), 60})
	wantPct(t, Change24h(ctx, e, changeInstrument, nil, now), 20)
}

func TestChange24hYoungStoreBaseIsTheOldestBar(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	d := testutil.DB(t)
	// less than a day of history: no bar at or before now minus 24 h, so the oldest later bar is the base
	storeCloses(t, d, "M5", at{now.Add(-10 * time.Hour), 50}, at{now.Add(-5 * time.Hour), 55}, at{now.Add(-10 * time.Minute), 60})
	wantPct(t, Change24h(ctx, d, changeInstrument, nil, now), 20) // (60-50)/50
}

func TestChange24hRejectsANonPositiveBaseClose(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	d := testutil.DB(t)
	storeCloses(t, d, "M5", at{now.Add(-24 * time.Hour), 0}, at{now.Add(-10 * time.Minute), 60})
	if got := Change24h(ctx, d, changeInstrument, nil, now); got != nil {
		t.Fatalf("a base close of 0 must leave the quote's own value: %v", *got)
	}
}

func TestChange24hWithoutM5UsesTheTimeframeOfTheNewestRow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	d := testutil.DB(t)
	if got := Change24h(ctx, d, changeInstrument, nil, now); got != nil {
		t.Fatalf("no stored rows give no value: %v", *got)
	}
	storeCloses(t, d, "H4", at{now.Add(-24 * time.Hour), 10}, at{now.Add(-8 * time.Hour), 30})
	storeCloses(t, d, "H1", at{now.Add(-24 * time.Hour), 50}, at{now.Add(-time.Hour), 55})
	wantPct(t, Change24h(ctx, d, changeInstrument, nil, now), 10) // H1 holds the newest row
}
