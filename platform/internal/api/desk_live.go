package api

import (
	"context"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/domain"
)

// The Desk shows how current the market data is now, not when the history was imported.
// The newest stored bar of each watched pair gives its freshness, and its newest stored signal gives the latest
// flip. The full chart payload is left to the instrument page.

// overlayLive replaces the imported freshness fields with feed, the newest candle time per watched pair, and reads
// each live row's latest signal from the store. M5 is preferred when it is watched, otherwise the first
// watched granularity. A live row is stale when its newest candle is more than three bars old.
func (s *Server) overlayLive(ctx context.Context, rows []deskRow, feed map[string]time.Time) {
	for i := range rows {
		d := &rows[i]
		gran := ""
		if _, ok := feed[d.Symbol+"|M5"]; ok {
			gran = "M5"
		} else {
			for _, g := range d.Granularity {
				if _, ok := feed[d.Symbol+"|"+g]; ok {
					gran = g
					break
				}
			}
		}
		if gran == "" {
			continue
		}
		through := feed[d.Symbol+"|"+gran]
		d.DataThrough, d.Live = &through, true
		// a granularity that does not convert never marks the row stale
		if bar, err := domain.GranularityDuration(gran); err == nil {
			d.Stale = time.Since(through) > 3*bar
		}
		// a failed read keeps the instrument's newest signal over all timeframes
		if sigs, err := alert.RecentSignals(ctx, s.st.DB, d.Symbol, gran, 1); err != nil {
			s.log.Warn("desk latest signal", "err", err)
		} else if len(sigs) > 0 {
			d.LastSignal, d.LastSignalAt = &sigs[0].Signal, &sigs[0].Time
		}
	}
}
