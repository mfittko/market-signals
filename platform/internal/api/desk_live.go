package api

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/domain"
)

// The Desk shows how current the market data is now, not when the history was imported.
// The newest stored bar of each watched pair gives its freshness, and one small engine
// signals call per instrument gives its latest flip, or the Go store when Go owns alerts. The full chart payload is left to the
// instrument page.

const freshTTL = 10 * time.Second

type sigCache struct {
	at     time.Time
	signal *string
	sigAt  *time.Time
}

var (
	freshMu  sync.Mutex
	sigByKey = map[string]sigCache{}
)

// latestSignal reads the newest flip for one instrument and granularity.
func (s *Server) latestSignal(ctx context.Context, symbol, gran string) (*string, *time.Time) {
	key := s.eng.BaseURL + "|" + symbol + "|" + gran
	freshMu.Lock()
	c, ok := sigByKey[key]
	freshMu.Unlock()
	if ok {
		if time.Since(c.at) >= freshTTL {
			// serve the last answer now; the bumped time keeps other requests from refetching
			freshMu.Lock()
			c.at = time.Now().Add(-freshTTL + time.Second)
			sigByKey[key] = c
			freshMu.Unlock()
			go s.fetchSignal(context.Background(), key, symbol, gran)
		}
		return c.signal, c.sigAt
	}
	return s.fetchSignal(ctx, key, symbol, gran)
}

func (s *Server) fetchSignal(ctx context.Context, key, symbol, gran string) (*string, *time.Time) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var raw struct {
		Signals []liveSignal `json:"signals"`
	}
	// when Go owns alerts the newest stored row answers; a failed read gives no signal, as an engine error does
	var err error
	if alert.GoOwnsAlerts(cctx, s.st.DB) {
		raw.Signals, err = s.storedRecentSignals(cctx, symbol, gran, 1)
	} else {
		err = s.eng.Get(cctx, "/api/signals", url.Values{"instrument": {symbol}, "granularity": {gran}, "limit": {"1"}}, &raw)
	}
	if err != nil {
		return nil, nil
	}
	c := sigCache{at: time.Now()}
	// take the newest by time, so the source's ordering does not matter
	for i := range raw.Signals {
		if t, err := time.Parse(time.RFC3339Nano, raw.Signals[i].Time); err == nil && (c.sigAt == nil || t.After(*c.sigAt)) {
			c.signal, c.sigAt = &raw.Signals[i].Signal, &t
		}
	}
	freshMu.Lock()
	sigByKey[key] = c
	freshMu.Unlock()
	return c.signal, c.sigAt
}

// overlayLive replaces the imported freshness fields with feed, the newest candle time per watched pair, and asks
// the signal source (the engine, or the Go store when Go owns alerts) for each live row's latest signal, in parallel. M5 is preferred when it is watched, otherwise the first
// watched granularity. A live row is stale when its newest candle is more than three bars old.
func (s *Server) overlayLive(ctx context.Context, rows []deskRow, feed map[string]time.Time) {
	if len(feed) == 0 {
		return
	}
	var wg sync.WaitGroup
	for i := range rows {
		gran := ""
		if _, ok := feed[rows[i].Symbol+"|M5"]; ok {
			gran = "M5"
		} else {
			for _, g := range rows[i].Granularity {
				if _, ok := feed[rows[i].Symbol+"|"+g]; ok {
					gran = g
					break
				}
			}
		}
		if gran == "" {
			continue
		}
		through := feed[rows[i].Symbol+"|"+gran]
		wg.Add(1)
		go func(d *deskRow, gran string, through time.Time) {
			defer wg.Done()
			d.DataThrough, d.Live = &through, true
			// a granularity that does not convert never marks the row stale
			if bar, err := domain.GranularityDuration(gran); err == nil {
				d.Stale = time.Since(through) > 3*bar
			}
			if sig, at := s.latestSignal(ctx, d.Symbol, gran); sig != nil {
				d.LastSignal, d.LastSignalAt = sig, at
			}
		}(&rows[i], gran, through)
	}
	wg.Wait()
}
