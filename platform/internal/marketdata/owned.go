package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
)

// EngineTime is the engine's candle time form, the raw provider string, so a store bar reads byte-identical.
const EngineTime = "2006-01-02T15:04:05.000000000Z"

// ErrStale marks a read the candle store cannot answer: the pair is not kept, its newest bar is too old, or the store
// read fails.
var ErrStale = errors.New("the candle store is stale")

// Stale is ErrStale for one instrument and granularity.
func Stale(instrument, granularity string) error {
	return fmt.Errorf("%w for %s %s", ErrStale, instrument, granularity)
}

// Owned returns the newest n stored bars, oldest first, when the newest stored bar opened less than window bar
// durations ago. Otherwise it returns nil: for a nil db, an empty or older store, an unknown granularity and a
// failed read; the read paths then answer Stale, except the live route of a market page or a Desk tile, which reads the
// window from the price provider.
func Owned(ctx context.Context, d *sql.DB, instrument, granularity string, n, window int) []Candle {
	if d == nil {
		return nil
	}
	dur, err := domain.GranularityDuration(granularity)
	if err != nil {
		return nil
	}
	cs, err := Recent(ctx, d, instrument, granularity, n)
	if err != nil || len(cs) == 0 || time.Since(cs[len(cs)-1].Time) >= time.Duration(window)*dur {
		return nil
	}
	return cs
}
