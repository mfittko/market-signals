package marketdata

import (
	"context"
	"database/sql"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// EngineTime is the engine's candle time form, the raw provider string, so a store bar reads byte-identical.
const EngineTime = "2006-01-02T15:04:05.000000000Z"

// Owned returns the newest n stored bars, oldest first, when jobOwner.candles is go and the newest stored bar
// opened less than window bar durations ago. Otherwise it returns nil: for a nil db, another owner, an empty or
// older store, an unknown granularity and a failed read, so the caller falls back to the engine.
func Owned(ctx context.Context, d *sql.DB, instrument, granularity string, n, window int) []Candle {
	if d == nil {
		return nil
	}
	dur, err := domain.GranularityDuration(granularity)
	if err != nil {
		return nil
	}
	snap, err := settings.Load(ctx, d)
	if err != nil || snap.Values[settings.JobOwnerKey("candles")] != "go" {
		return nil
	}
	cs, err := Recent(ctx, d, instrument, granularity, n)
	if err != nil || len(cs) == 0 || time.Since(cs[len(cs)-1].Time) >= time.Duration(window)*dur {
		return nil
	}
	return cs
}
