package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// tailTTL is how long one provider read serves every poll, except for the whole windows that a Desk tile reads through
// getTile.
const tailTTL = 8 * time.Second

const (
	tileStep    = 5 * time.Minute  // the longest time between two reads for the tiles of one market and timeframe
	tileDelay   = 5 * time.Second  // the time the provider gets to close a bar, as the keeper's delay
	tileFailTTL = 2 * time.Minute  // how long a failed read serves the tiles
	tileReads   = 4                // the provider reads for tiles at the same time
	tileWait    = 10 * time.Second // the longest wait of a tile for one of these reads

	newSourceReads = 4                      // the window reads of all new sources at the same time
	newSourceWait  = 900 * time.Millisecond // the longest wait of a route for a new source, so that it answers within 1 s
)

// tailCache keeps the newest provider bars per instrument and timeframe in memory only, so a restarted or
// replaced server starts empty and its first poll reads the provider.
type tailCache struct {
	feeds  *marketdata.Feeds
	count  int              // the bars of one read
	now    func() time.Time // nil means time.Now; tests inject a clock
	places chan struct{}    // one element per running read for a tile; its capacity is the limit
	wait   time.Duration    // the longest wait of a tile for a place
	others chan struct{}    // as places, for the reads of new sources

	mu sync.Mutex
	// shortcut: only the entries of a removed market go away, about 4 MB for the windows of 18 markets in 6 timeframes;
	// evict when the api serves many more markets
	m map[string]*tailEntry
}

type tailEntry struct {
	mu   sync.Mutex // one read per key at a time; other keys do not wait on it
	at   time.Time  // when the last read ended; zero before the first
	tile time.Time  // until when the last read serves the tiles; zero before the first
	bars []marketdata.Candle

	// only for a new source, whose reads run without mu
	page    time.Time     // until when the last read serves the market pages; zero before the first
	reading chan struct{} // closed when the running read ends; nil without one
	late    time.Time     // the due time of the last answer that missed its newest bar; zero before the first
	err     error         // the fault of the last read; nil after a good one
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
	e := c.entry(instrument, granularity)
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && c.clock().Sub(e.at) <= tailTTL {
		return e.bars
	}
	return c.read(ctx, e, instrument, granularity)
}

// getTile is get for a Desk tile. It shares the entry with get and reads the provider once per bar, at least once per
// tileStep, or tileFailTTL after a failed read. It returns no bars and stores nothing when it gets no place in time.
func (c *tailCache) getTile(ctx context.Context, instrument, granularity string) []marketdata.Candle {
	e := c.entry(instrument, granularity)
	e.mu.Lock()
	bars, valid := e.bars, c.clock().Before(e.tile)
	e.mu.Unlock()
	if valid {
		return bars
	}
	// no lock is held here, so a market page can read the same entry while the tile waits
	ctx, cancel := context.WithTimeout(ctx, c.wait)
	defer cancel()
	select {
	case c.places <- struct{}{}:
		defer func() { <-c.places }()
	case <-ctx.Done():
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c.clock().Before(e.tile) { // another request read it during the wait
		return e.bars
	}
	return c.read(ctx, e, instrument, granularity)
}

// entry returns the entry of one instrument and timeframe, which it makes on the first call.
func (c *tailCache) entry(instrument, granularity string) *tailEntry {
	key := instrument + "|" + granularity
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]*tailEntry{}
	}
	e := c.m[key]
	if e == nil {
		e = &tailEntry{}
		c.m[key] = e
	}
	return e
}

// forget drops the windows of a removed instrument. A read that still runs fills only its dropped entry.
func (c *tailCache) forget(instrument string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	maps.DeleteFunc(c.m, func(key string, _ *tailEntry) bool { return strings.HasPrefix(key, instrument+"|") })
}

// read fills e from the provider. The caller holds e.mu.
func (c *tailCache) read(ctx context.Context, e *tailEntry, instrument, granularity string) []marketdata.Candle {
	start := c.clock()
	// a caller that gives up must not cache its cancellation as an outage
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	bars, err := c.feeds.Bars(fctx, start, instrument, granularity, c.count, time.Time{})
	if marketdata.IsPricesOff(err) {
		return nil // not kept, so the first poll after the return asks the provider
	}
	e.at = c.clock()
	if err != nil {
		bars, e.tile = nil, e.at.Add(tileFailTTL)
	} else {
		// from the start of the read, because a bar that closes during the read can be missing in the answer
		dur, _ := domain.GranularityDuration(granularity) // the callers ask only for a timeframe with a bar length
		step := min(dur, tileStep)
		e.tile = start.Add(-tileDelay).Truncate(step).Add(step + tileDelay)
	}
	e.bars = bars
	return bars
}

// getNew is get and getTile for a pair of a new source. The read runs apart from the caller, who waits at most
// newSourceWait and then gets the bars of the last good read, if any. The next poll gets the result. Without bars, the
// error is errLoading while the read goes on, and else marketdata.ErrNoTimeframe or errNotLoaded.
func (c *tailCache) getNew(ctx context.Context, instrument, granularity string, tile bool) ([]marketdata.Candle, error) {
	e := c.entry(instrument, granularity)
	e.mu.Lock()
	until := e.page
	if tile {
		until = e.tile
	}
	if c.clock().Before(until) {
		defer e.mu.Unlock()
		return e.window(instrument, granularity)
	}
	if e.reading == nil {
		e.reading = make(chan struct{})
		go c.readNew(e, instrument, granularity)
	}
	reading := e.reading
	e.mu.Unlock()
	select {
	case <-reading:
	case <-time.After(newSourceWait):
	case <-ctx.Done():
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.window(instrument, granularity)
}

// window is the answer of getNew. The caller holds mu.
func (e *tailEntry) window(instrument, granularity string) ([]marketdata.Candle, error) {
	switch {
	case e.bars != nil:
		return e.bars, nil
	case e.reading != nil:
		return nil, fmt.Errorf("the candles of %s %s %w", instrument, granularity, errLoading)
	case errors.Is(e.err, marketdata.ErrNoTimeframe):
		return nil, e.err
	}
	return nil, notLoaded(instrument, granularity)
}

// readNew fills e from a new source. A good read serves until the next bar is due by the calendar. An answer without a
// usable bar is a failed read, because a session always lies before now. A failed read keeps the last good window. An
// answer without the newest bar is asked again once after tileFailTTL, because a source can deliver a bar late.
func (c *tailCache) readNew(e *tailEntry, instrument, granularity string) {
	c.others <- struct{}{}
	defer func() { <-c.others }()
	// as long as a request to a new source, which can wait for the requests of other pairs
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// tileDelay late, so the source had the time to close the newest bar that the read expects
	bars, due, late, err := c.feeds.Window(ctx, c.clock().Add(-tileDelay), instrument, granularity, c.count)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.err = err
	if err != nil || len(bars) == 0 {
		now := c.clock()
		e.page, e.tile = now.Add(tailTTL), now.Add(tileFailTTL)
	} else {
		until := due.Add(tileDelay)
		if again := c.clock().Add(tileFailTTL); late && !e.late.Equal(due) && again.Before(until) {
			until, e.late = again, due
		}
		e.bars, e.page, e.tile = bars, until, until
	}
	close(e.reading)
	e.reading = nil
}

// newerBars returns the closed provider bars of the cache after last and the current forming bar, in memory only. A new
// source has no forming bar and gets no request.
func newerBars(ctx context.Context, c *tailCache, symbol, gran string, last time.Time) ([]marketdata.Candle, *marketdata.Candle) {
	if marketdata.IsNewSource(symbol) {
		return nil, nil
	}
	return splitBars(c.get(ctx, symbol, gran), last)
}

// splitBars returns the usable closed bars of a provider answer after last and its current forming bar.
func splitBars(bars []marketdata.Candle, last time.Time) ([]marketdata.Candle, *marketdata.Candle) {
	// the merge needs the tail oldest first; sort a copy, since concurrent viewers share the cached slice
	tail := slices.Clone(bars)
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

// errLoading marks a pair of a new source whose first window is still read.
var errLoading = errors.New("are still loading")

func notLoaded(symbol, gran string) error {
	return fmt.Errorf("the candles of %s %s %w", symbol, gran, errNotLoaded)
}

// liveFromStore answers the live window from the store. For a pair without fresh stored bars it reads the window from
// the provider and stores nothing, because the keeper refreshes every stored pair. tile applies the read rule and the
// limit of the Desk tiles to that window.
func (s *Server) liveFromStore(ctx context.Context, symbol, gran string, tile bool) (map[string]any, error) {
	dur, granErr := domain.GranularityDuration(gran)
	stored := marketdata.Owned(ctx, s.st.DB, symbol, gran, liveWindow, 3)
	source := "store"
	var merged []marketdata.Candle
	var forming *marketdata.Candle
	switch {
	case stored != nil:
		merged, forming = newerBars(ctx, &s.tails, symbol, gran, stored[len(stored)-1].Time)
	case granErr != nil:
		return nil, marketdata.Stale(symbol, gran)
	default:
		source = "provider"
		var bars []marketdata.Candle
		var err error
		switch {
		case marketdata.IsNewSource(symbol):
			bars, err = s.windows.getNew(ctx, symbol, gran, tile)
		case tile:
			bars = s.windows.getTile(ctx, symbol, gran)
		default:
			bars = s.windows.get(ctx, symbol, gran)
		}
		if err != nil {
			return nil, err
		}
		if stored, forming = splitBars(bars, time.Time{}); stored == nil {
			return nil, cmp.Or(s.cfg.Feeds.Allowed(ctx, symbol), notLoaded(symbol, gran))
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
