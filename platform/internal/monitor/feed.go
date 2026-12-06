package monitor

import (
	"context"
	"database/sql"
	"net/url"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// EngineFeed reads the running engine with GET calls. A GET /api/chart has side effects on
// the engine: when its stored candles are stale, the engine fetches live candles from its
// upstream provider and upserts them into its SQLite before it answers. The monitor polls
// M1 for every instrument with an open shadow position, so it drives that traffic. With a DB, the M1 bars
// come from the Go candle store instead while jobOwner.candles is go, the store is fresh and its newest bar reaches
// the engine's newest completed candle of the position timeframe. When the store also holds the position
// timeframe, Market takes every value but the kill switch from the store (see storeMarket).
type EngineFeed struct {
	Eng *tools.Engine
	DB  *sql.DB          // reads the settings and the candles; nil reads every bar from the engine
	Now func() time.Time // the hold-back clock; nil is time.Now. The store gate (marketdata.Owned) still uses the real clock.
}

type chartResp struct {
	Candles []struct {
		Time     string  `json:"time"`
		Open     float64 `json:"open"`
		High     float64 `json:"high"`
		Low      float64 `json:"low"`
		Close    float64 `json:"close"`
		Volume   float64 `json:"volume"`
		Complete *bool   `json:"complete"`
	} `json:"candles"`
	Signals []struct {
		Time   string `json:"time"`
		Kind   string `json:"kind"`
		Signal string `json:"signal"`
	} `json:"signals"`
	// the series is computed on completed candles only; the quote value includes the forming one
	Supertrend []struct {
		Time  string  `json:"time"`
		Value float64 `json:"value"`
	} `json:"supertrend"`
	Quote struct {
		Last       float64 `json:"last"`
		Supertrend struct {
			Value float64 `json:"value"`
		} `json:"supertrend"`
	} `json:"quote"`
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Market fetches M1 bars for fills and the position timeframe for flips, impulses and ATR.
// Forming bars are dropped, so a rule never fires on a candle that can still change. With fresh store bars that
// reach the timeframe's newest completed candle, the engine M1 chart is read only for an M1 position's flips and
// quote; any other position takes its timeframe's quote. With the go flag, Market first holds back while a store
// lacks the bar that closed less than 60 s ago, then answers from storeMarket when its gate passes.
func (f EngineFeed) Market(ctx context.Context, instrument, granularity string) (Market, error) {
	if f.DB != nil {
		if snap, err := settings.Load(ctx, f.DB); err == nil && snap.Values[settings.JobOwnerKey("candles")] == "go" {
			if err := f.holdBack(ctx, instrument, granularity); err != nil {
				return Market{}, err
			}
			if m, ok, err := f.storeMarket(ctx, instrument, granularity, snap.Values); ok {
				return m, err
			}
		}
	}
	var m Market
	chart := func(g string, out *chartResp) error {
		return f.Eng.Get(ctx, "/api/chart", url.Values{"instrument": {instrument}, "granularity": {g}}, out)
	}
	store := f.storeBars(ctx, instrument)
	var m1 chartResp
	if store == nil || granularity == "M1" {
		if err := chart("M1", &m1); err != nil {
			return m, err
		}
	}
	// the position's own timeframe carries the flips the agent traded on
	tf := m1
	if granularity != "M1" {
		tf = chartResp{}
		if err := chart(granularity, &tf); err != nil {
			return m, err
		}
	}
	// the Supertrend line and ATR are as of tf's newest completed candle; a store bar that ends before it
	// would be judged with a value it could not have known, so this tick reads M1 from the engine
	if store != nil && !reaches(store, tf, granularity) {
		store = nil
		if granularity != "M1" {
			if err := chart("M1", &m1); err != nil {
				return m, err
			}
		}
	}
	if store != nil {
		m.Bars, m.Price = store, tf.Quote.Last
	} else {
		m.Price = m1.Quote.Last
		for _, c := range m1.Candles {
			if c.Complete != nil && !*c.Complete {
				continue
			}
			m.Bars = append(m.Bars, Bar{Time: parseTime(c.Time), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume})
		}
		SortBars(m.Bars)
	}
	m.AsOf = time.Now()
	m.Supertrend = completedSupertrend(tf)
	for _, s := range tf.Signals {
		e := Event{Time: parseTime(s.Time)}
		switch s.Kind {
		case "supertrend-flip":
			e.Dir = 1
			if s.Signal == "sell" {
				e.Dir = -1
			}
			m.Flips = append(m.Flips, e)
		case "volume-impulse":
			m.Impulses = append(m.Impulses, e)
		}
	}
	var ind struct {
		Indicators map[string]any `json:"indicators"`
	}
	if err := f.Eng.Get(ctx, "/api/indicators", url.Values{"instrument": {instrument}, "granularity": {granularity}}, &ind); err == nil {
		m.ATR, _ = ind.Indicators["atr14"].(float64)
	}
	var pf struct {
		Portfolio struct {
			Halted bool `json:"halted"`
		} `json:"portfolio"`
	}
	if err := f.Eng.Get(ctx, "/api/portfolio", nil, &pf); err == nil {
		m.Halted = pf.Portfolio.Halted
	}
	return m, nil
}

// storeBars returns the newest stored M1 bars when Go owns candles and the newest opened within 3 bars, else nil.
// At 5 s past each minute the keeper fetches the tail once the newest stored bar opened more than 2 bars ago, so a
// keeper that can fetch keeps it within about 2 min 5 s plus its sweep.
func (f EngineFeed) storeBars(ctx context.Context, instrument string) []Bar {
	cs := marketdata.Owned(ctx, f.DB, instrument, "M1", 500, 3) // the keeper's seed size
	if cs == nil {
		return nil
	}
	return toBars(cs)
}

func toBars(cs []marketdata.Candle) []Bar {
	bars := make([]Bar, len(cs))
	for i, c := range cs {
		bars[i] = Bar{Time: c.Time, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return bars
}

// reaches reports whether the newest store bar ends no earlier than tf's newest completed candle. An unknown
// granularity reports false, so the engine stays the fallback.
func reaches(bars []Bar, tf chartResp, granularity string) bool {
	d, err := domain.GranularityDuration(granularity)
	if err != nil {
		return false
	}
	var done time.Time
	for _, c := range tf.Candles {
		if c.Complete == nil || *c.Complete {
			done = parseTime(c.Time)
		}
	}
	return !bars[len(bars)-1].Time.Add(time.Minute).Before(done.Add(d))
}

// completedSupertrend returns the line as of the newest completed candle. The quote's value moves with
// the forming candle, and a trailing stop must not follow a bar that can still retrace.
func completedSupertrend(tf chartResp) float64 {
	done := ""
	for _, c := range tf.Candles {
		if c.Complete == nil || *c.Complete {
			done = c.Time
		}
	}
	for i := len(tf.Supertrend) - 1; i >= 0; i-- {
		if tf.Supertrend[i].Time <= done {
			return tf.Supertrend[i].Value
		}
	}
	return 0 // unknown: the trail rule then does nothing
}
