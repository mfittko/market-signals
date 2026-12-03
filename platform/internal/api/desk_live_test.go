package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/tools"
)

// A live row is stale when its newest candle is more than three bars old; an unwatched row is neither live nor stale.
func TestOverlayLiveStale(t *testing.T) {
	now := time.Now()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		feed := []map[string]string{
			{"instrument": "OLD", "granularity": "M5", "lastCandleTime": now.Add(-16 * time.Minute).Format(time.RFC3339Nano)},
			{"instrument": "NEW", "granularity": "M5", "lastCandleTime": now.Add(-14 * time.Minute).Format(time.RFC3339Nano)},
			{"instrument": "DAILY", "granularity": "D", "lastCandleTime": now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"feed": feed})
	}))
	defer fake.Close()
	// the feed cache is keyed by engine URL, and a reused port could serve another test's feed
	freshMu.Lock()
	delete(feedByEng, fake.URL)
	freshMu.Unlock()

	s := &Server{eng: tools.NewEngine(fake.URL)}
	rows := []deskRow{
		{Symbol: "OLD", Granularity: []string{"M5"}},
		{Symbol: "NEW", Granularity: []string{"M5"}},
		{Symbol: "IMPORTED", Granularity: []string{"M5"}},
		// D does not convert to a bar length, so an old D candle never marks the row stale
		{Symbol: "DAILY", Granularity: []string{"D"}},
	}
	s.overlayLive(context.Background(), rows)

	want := []struct{ live, stale bool }{{true, true}, {true, false}, {false, false}, {true, false}}
	for i, w := range want {
		if rows[i].Live != w.live || rows[i].Stale != w.stale {
			t.Errorf("%s: live=%v stale=%v, want live=%v stale=%v", rows[i].Symbol, rows[i].Live, rows[i].Stale, w.live, w.stale)
		}
	}
}
