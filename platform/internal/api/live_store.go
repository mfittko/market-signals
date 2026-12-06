package api

import (
	"context"
	"math"
	"net/http"
	"slices"
	"sort"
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
// replaced server starts empty and its first poll reads the provider. The zero value is ready to use.
type tailCache struct {
	url string           // "" means marketdata.Endpoint
	now func() time.Time // nil means time.Now; tests inject a clock

	mu sync.Mutex
	m  map[string]*tailEntry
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

// get returns the newest 3 provider bars, oldest first, read at most once per tailTTL. A failed read is kept as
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
	bars, err := marketdata.Fetch(fctx, http.DefaultClient, url, instrument, granularity, 3, time.Time{})
	if err != nil {
		bars = nil
	}
	e.at, e.bars = c.clock(), bars
	return bars
}

// liveFromStore answers the live window from the Go candle store when Go owns candles and the newest stored bar
// opened less than 3 bars ago, else nil. It writes nothing: closed bars the keeper has not stored yet and the
// forming bar come from the cached provider read and are only merged into the answer.
func (s *Server) liveFromStore(ctx context.Context, symbol, gran string) (map[string]any, error) {
	if s.st == nil {
		return nil, nil
	}
	stored := marketdata.Owned(ctx, s.st.DB, symbol, gran, liveWindow, 3)
	if stored == nil {
		return nil, nil
	}
	// the merge needs the tail oldest first; sort a copy, since concurrent viewers share the cached slice
	tail := slices.Clone(s.tails.get(ctx, symbol, gran))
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
	last := stored[len(stored)-1].Time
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
	st := indicator.SupertrendSeries(engineBars(done))

	// the quote covers the newest day of stored bars, which for M1 is more than the window holds
	dur, _ := domain.GranularityDuration(gran) // Owned has accepted the granularity
	day := int(math.Ceil(float64(24*time.Hour) / float64(dur)))
	recent := slices.Clip(stored[max(0, len(stored)-day):])
	if day > liveWindow {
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
	q := indicator.Quote(engineBars(recent))
	if c := marketdata.Change24h(ctx, s.st.DB, symbol, forming, time.Now()); c != nil {
		q.Change24hPct = c
	}

	sigs, err := s.storeSignals(ctx, symbol, gran, win[0].Time)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"source": "store", "symbol": symbol, "granularity": gran, "fetchedAt": time.Now().UTC().Format(time.RFC3339),
		"candles": candles, "supertrend": st, "signals": sigs, "quote": q,
	}, nil
}

// engineBars gives the indicator ports their input, with times in the engine form.
func engineBars(cs []marketdata.Candle) []indicator.Candle {
	out := make([]indicator.Candle, len(cs))
	for i, c := range cs {
		out[i] = indicator.Candle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
	}
	return out
}

// storeSignals is the timeframe's stored signals plus the engine overlay from one bar time on, newest first, in
// the engine time form so the console matches each to its candle. The engine's row wins for the same bar and kind.
func (s *Server) storeSignals(ctx context.Context, symbol, gran string, from time.Time) ([]liveSignal, error) {
	byKey := map[string]liveSignal{}
	rs, err := s.st.DB.QueryContext(ctx, `SELECT time, kind, signal, price, verdict, reason FROM signals
		WHERE instrument = $1 AND granularity = $2 AND time >= $3`, symbol, gran, db.TS(from))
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
		byKey[signalKey(gran, t, g.Kind)] = g
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	for _, g := range s.engineSignals(ctx, symbol, []string{gran}, 5*time.Second) {
		t, err := time.Parse(time.RFC3339Nano, g.Time)
		if err != nil || g.Granularity != gran || t.Before(from) {
			continue
		}
		g.Time = t.UTC().Format(marketdata.EngineTime)
		byKey[signalKey(gran, t, g.Kind)] = g
	}
	out := make([]liveSignal, 0, len(byKey))
	for _, g := range byKey {
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time > out[j].Time
		}
		return out[i].Kind < out[j].Kind
	})
	return out, nil
}
