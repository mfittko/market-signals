package monitor

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// EngineFeed reads the M1 bars and the position timeframe from the Go candle store. The kill switch comes from the Go
// paper account while Go owns the bot, else from the engine.
type EngineFeed struct {
	Eng *tools.Engine
	DB  *sql.DB          // reads the settings and the candles; required
	Now func() time.Time // the hold-back clock; nil is time.Now. The store gate (marketdata.Owned) still uses the real clock.
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Market answers from storeMarket. It first holds back while a store lacks the bar that closed less than 60 s ago.
// When the store gate fails, it answers a stale market with the newest stored M1 bar, so the monitor holds every
// position and a feed_stale tripwire can still fire.
func (f EngineFeed) Market(ctx context.Context, instrument, granularity string) (Market, error) {
	if f.DB == nil {
		return Market{}, errors.New("the monitor feed has no candle store")
	}
	snap, err := settings.Load(ctx, f.DB)
	if err != nil {
		return Market{}, err
	}
	if err := f.holdBack(ctx, instrument, granularity); err != nil {
		return Market{}, err
	}
	if m, ok, err := f.storeMarket(ctx, instrument, granularity, snap.Values); ok {
		return m, err
	}
	cs, err := marketdata.Recent(ctx, f.DB, instrument, "M1", 1)
	if err != nil {
		return Market{}, err
	}
	m := Market{Bars: toBars(cs), Stale: true, AsOf: time.Now()}
	if len(cs) > 0 {
		m.Price = cs[0].Close
	}
	return m, nil
}

func toBars(cs []marketdata.Candle) []Bar {
	bars := make([]Bar, len(cs))
	for i, c := range cs {
		bars[i] = Bar{Time: c.Time, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return bars
}
