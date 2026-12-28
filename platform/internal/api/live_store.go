package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// tailTTL is how long one provider read of the newest bars serves every poll, as the engine's live-tail gate.
const tailTTL = 8 * time.Second

// tailCache keeps the newest provider bars per instrument and timeframe in memory only, so a restarted or
// replaced server starts empty and its first poll reads the provider.
type tailCache struct {
	url   string           // "" means marketdata.Endpoint
	count int              // the bars of one read
	now   func() time.Time // nil means time.Now; tests inject a clock

	mu sync.Mutex
	// shortcut: entries are never removed, about 4 MB for the windows of 18 markets in 6 timeframes; evict when the api
	// serves many more markets
	m map[string]*tailEntry
}

type tailEntry struct {
	mu   sync.Mutex // one read per key at a time; other keys do not wait on it
	at   time.Time  // when the last read ended; zero before the first
	bars []marketdata.Candle
}

func (c *tailCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// get returns the newest count provider bars, oldest first, read at most once per tailTTL. A failed read is kept as
// no bars for the same time, so an outage does not make every poll wait for the timeout.
func (c *tailCache) get(ctx context.Context, instrument, granularity string) []marketdata.Candle {
	key := instrument + "|" + granularity
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*tailEntry{}
	}
	e := c.m[key]
	if e == nil {
		e = &tailEntry{}
		c.m[key] = e
	}
	c.mu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && c.clock().Sub(e.at) <= tailTTL {
		return e.bars
	}
	url := c.url
	if url == "" {
		url = marketdata.Endpoint
	}
	// a caller that gives up must not cache its cancellation as an outage
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	bars, err := marketdata.Fetch(fctx, http.DefaultClient, url, instrument, granularity, c.count, time.Time{})
	if err != nil {
		bars = nil
	}
	e.at, e.bars = c.clock(), bars
	return bars
}

// newerBars returns the closed provider bars of the cache after last and the current forming bar, in memory only.
func newerBars(ctx context.Context, c *tailCache, symbol, gran string, last time.Time) ([]marketdata.Candle, *marketdata.Candle) {
	// the merge needs the tail oldest first; sort a copy, since concurrent viewers share the cached slice
	tail := slices.Clone(c.get(ctx, symbol, gran))
	// a null, blank or zero provider price parses as 0, and the quote divides by prices: drop such a bar
	tail = slices.DeleteFunc(tail, func(c marketdata.Candle) bool {
		return !(c.Open > 0 && c.High > 0 && c.Low > 0 && c.Close > 0)
	})
	// a non-numeric or out-of-range provider volume parses as NaN, which the JSON answer cannot carry: read it as 0,
	// as a stored NULL volume reads back
	for i := range tail {
		if math.IsNaN(tail[i].Volume) || math.IsInf(tail[i].Volume, 0) {
			tail[i].Volume = 0
		}
	}
	slices.SortFunc(tail, func(a, b marketdata.Candle) int { return a.Time.Compare(b.Time) })
	var merged []marketdata.Candle
	for _, f := range tail {
		if f.Complete && f.Time.After(last) {
			merged, last = append(merged, f), f.Time
		}
	}
	var forming *marketdata.Candle
	for _, f := range tail {
		if !f.Complete && f.Time.After(last) {
			forming = &f
			break
		}
	}
	return merged, forming
}

// errNotLoaded marks a pair for which neither the store nor the provider gives a complete bar.
var errNotLoaded = errors.New("could not be loaded")

// liveFromStore answers the live window from the store. For a pair without fresh stored bars it reads the window from
// the provider and stores nothing, because the keeper refreshes every stored pair. storedOnly answers such a pair stale.
func (s *Server) liveFromStore(ctx context.Context, symbol, gran string, storedOnly bool) (map[string]any, error) {
	dur, granErr := domain.GranularityDuration(gran)
	stored := marketdata.Owned(ctx, s.st.DB, symbol, gran, liveWindow, 3)
	source := "store"
	var merged []marketdata.Candle
	var forming *marketdata.Candle
	switch {
	case stored != nil:
		merged, forming = newerBars(ctx, &s.tails, symbol, gran, stored[len(stored)-1].Time)
	case storedOnly || granErr != nil:
		return nil, marketdata.Stale(symbol, gran)
	default:
		source = "provider"
		if stored, forming = newerBars(ctx, &s.windows, symbol, gran, time.Time{}); stored == nil {
			return nil, fmt.Errorf("the candles of %s %s %w", symbol, gran, errNotLoaded)
		}
	}
	done := append(slices.Clip(stored), merged...)
	if len(done) > liveWindow {
		done = done[len(done)-liveWindow:]
	}
	win := slices.Clip(done)
	if forming != nil {
		win = append(win, *forming)
	}
	if len(win) > liveWindow {
		win = win[len(win)-liveWindow:]
	}
	candles := make([]liveCandle, len(win))
	for i, c := range win {
		candles[i] = liveCandle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume, Complete: c.Complete}
	}
	// the window drops at most done[0], which lies in the Supertrend warm-up, so every point falls on a candle
	st := indicator.SupertrendSeries(indicatorBars(done))

	// the quote covers the newest day of stored bars, which for M1 is more than the window holds
	day := int(math.Ceil(float64(24*time.Hour) / float64(dur)))
	recent := slices.Clip(stored[max(0, len(stored)-day):])
	if day > liveWindow && source == "store" {
		if more, err := marketdata.Recent(ctx, s.st.DB, symbol, gran, day); err == nil && len(more) > 0 {
			recent = more
		}
	}
	extra := slices.Clip(merged)
	if forming != nil {
		extra = append(extra, *forming)
	}
	for _, c := range extra {
		if c.Time.After(recent[len(recent)-1].Time) {
			recent = append(recent, c)
		}
	}
	q := indicator.Quote(indicatorBars(recent))
	current := forming
	if current == nil && source == "provider" {
		current = &stored[len(stored)-1] // the newest close in the store is too old to be the current price
	}
	if c := marketdata.Change24h(ctx, s.st.DB, symbol, current, time.Now()); c != nil {
		q.Change24hPct = c
	}

	sigs, err := s.storeSignals(ctx, symbol, gran, win[0].Time)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"source": source, "symbol": symbol, "granularity": gran, "fetchedAt": time.Now().UTC().Format(time.RFC3339),
		"candles": candles, "supertrend": st, "signals": sigs, "quote": q,
	}, nil
}

// storeSignals is the timeframe's stored signals from one bar time on, newest first, in the engine time form so the
// console matches each to its candle.
func (s *Server) storeSignals(ctx context.Context, symbol, gran string, from time.Time) ([]liveSignal, error) {
	out := []liveSignal{}
	rs, err := s.st.DB.QueryContext(ctx, `SELECT time, kind, signal, price, verdict, reason FROM signals
		WHERE instrument = $1 AND granularity = $2 AND time >= $3 ORDER BY time DESC, kind`, symbol, gran, db.TS(from))
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var t time.Time
		g := liveSignal{Granularity: gran}
		if err := rs.Scan(&t, &g.Kind, &g.Signal, &g.Price, &g.Verdict, &g.Reason); err != nil {
			return nil, err
		}
		g.Time = t.UTC().Format(marketdata.EngineTime)
		out = append(out, g)
	}
	return out, rs.Err()
}
