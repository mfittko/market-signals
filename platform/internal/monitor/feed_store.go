package monitor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// holdBackFor is how long after a bar close Market waits for the keeper to store that bar before it answers a stale
// market. The keeper stores a closed bar a few seconds after the minute, one combo after the other.
const holdBackFor = 60 * time.Second

// ErrHeldBack marks a Market error that only waits for the keeper to store a closed bar.
var ErrHeldBack = errors.New("held back")

func (f EngineFeed) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// holdBack returns an error while the M1 or the position timeframe store lacks exactly the bar that closed less than
// holdBackFor ago, so the tick skips and a later tick reads both stores with that bar. A store that is empty or lags
// further is stale; the gate in storeMarket then fails.
func (f EngineFeed) holdBack(ctx context.Context, instrument, granularity string) error {
	now := f.now()
	recent := func(closed time.Time) bool { return !closed.After(now) && now.Sub(closed) < holdBackFor }
	newest := map[string]time.Time{}
	for _, g := range slices.Compact([]string{"M1", granularity}) {
		d, err := domain.GranularityDuration(g)
		if err != nil {
			continue
		}
		cs, err := marketdata.Recent(ctx, f.DB, instrument, g, 1)
		if err != nil || len(cs) == 0 {
			continue
		}
		newest[g] = cs[0].Time
		// the close of the bar after the newest stored one
		if closed := cs[0].Time.Add(2 * d); recent(closed) {
			return fmt.Errorf("%w: %s %s bar that closed at %s is not stored yet", ErrHeldBack, instrument, g, closed.Format(time.RFC3339))
		}
	}
	// After a session gap the newest timeframe bar predates the gap, so the check above misses the first close after
	// it. The newest M1 bar marks that close when it ends on the timeframe grid past the newest timeframe bar. A
	// timeframe store that lags further also holds here for up to holdBackFor after each close, then is stale.
	m1, ok1 := newest["M1"]
	tf, ok := newest[granularity]
	if d, err := domain.GranularityDuration(granularity); err == nil && granularity != "M1" && ok1 && ok {
		if closed := m1.Add(time.Minute); closed.After(tf.Add(d)) && closed.Sub(tf)%d == 0 && recent(closed) {
			return fmt.Errorf("%w: %s %s bar that closed at %s is not stored yet", ErrHeldBack, instrument, granularity, closed.Format(time.RFC3339))
		}
	}
	return nil
}

// storeMarket answers from the Go store when it holds fresh M1 bars, the newest closed bar of the position timeframe
// and at least 120 timeframe bars, and the newest M1 bar ends no earlier than the newest timeframe bar. ok is false
// otherwise, and Market answers a stale market. The kill switch comes from the Go paper account while jobOwner.bot is
// go, else from the engine; a failed portfolio read fails Market, so no bar is judged without it.
func (f EngineFeed) storeMarket(ctx context.Context, instrument, granularity string, vals map[string]any) (m Market, ok bool, err error) {
	window := 3
	if granularity == "M1" {
		window = 2
	}
	m1 := marketdata.Owned(ctx, f.DB, instrument, "M1", 500, window)
	tf := m1
	if granularity != "M1" {
		tf = marketdata.Owned(ctx, f.DB, instrument, granularity, 500, 2)
	}
	d, _ := domain.GranularityDuration(granularity) // a non-nil tf proves granularity valid
	if m1 == nil || len(tf) < 120 || m1[len(m1)-1].Time.Add(time.Minute).Before(tf[len(tf)-1].Time.Add(d)) {
		return m, false, nil
	}
	book, err := tools.GoPortfolio(ctx, f.DB)
	if err != nil {
		return m, true, err
	}
	if book != nil {
		m.Halted = book["halted"].(bool)
	} else {
		var pf struct {
			Portfolio struct {
				Halted bool `json:"halted"`
			} `json:"portfolio"`
		}
		if err := f.Eng.Get(ctx, "/api/portfolio", nil, &pf); err != nil {
			return m, true, err
		}
		m.Halted = pf.Portfolio.Halted
	}
	m.Bars, m.Price, m.AsOf = toBars(m1), m1[len(m1)-1].Close, time.Now()
	cs := make([]indicator.Candle, len(tf))
	for i, c := range tf {
		cs[i] = indicator.Candle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	// the line over the engine chart's 120 bars and ATR over its indicator summary's 300 keep engine parity
	if st := indicator.SupertrendSeries(cs[len(cs)-120:]); len(st) > 0 {
		m.Supertrend = st[len(st)-1].Value
	}
	if s := indicator.Summary(cs[max(0, len(cs)-300):]); s != nil {
		m.ATR = s.ATR14
	}
	// flips and impulses scan every stored bar, so no event the engine never recorded is lost
	if bars, err := indicator.Supertrend(cs, 10, 3); err == nil {
		for _, fl := range indicator.Flips(cs, bars) {
			dir := 1
			if fl.Signal == "sell" {
				dir = -1
			}
			m.Flips = append(m.Flips, Event{Time: tf[fl.Index].Time, Dir: dir})
		}
	}
	mult, period, cooldown := impulseKnobs(vals)
	for _, im := range indicator.Impulses(cs, mult, period, cooldown) {
		m.Impulses = append(m.Impulses, Event{Time: parseTime(im.Time)})
	}
	return m, true, nil
}

// impulseKnobs reads the impulse settings the way Node's impulseSettings does: each knob that is absent, not a
// number or out of range falls back on its own to 2, 20 or 10.
func impulseKnobs(vals map[string]any) (mult float64, period, cooldown int) {
	mult, period, cooldown = 2, 20, 10
	if x, ok := vals["impulseVolMult"].(float64); ok && x >= 1 && !math.IsInf(x, 0) {
		mult = x
	}
	// a finite value past 1e9 acts as Node's: no stored window is that long. Infinity falls back, because Node's
	// Number.isInteger rejects it.
	if x, ok := vals["impulseVolWindow"].(float64); ok && x >= 1 && x == math.Trunc(x) && !math.IsInf(x, 0) {
		period = int(min(x, 1e9))
	}
	if x, ok := vals["impulseCooldownBars"].(float64); ok && x >= 0 && x == math.Trunc(x) && !math.IsInf(x, 0) {
		cooldown = int(min(x, 1e9))
	}
	return mult, period, cooldown
}
