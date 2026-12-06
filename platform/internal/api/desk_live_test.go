package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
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
	s.overlayLive(context.Background(), rows, s.watchedFeed(context.Background()))

	want := []struct{ live, stale bool }{{true, true}, {true, false}, {false, false}, {true, false}}
	for i, w := range want {
		if rows[i].Live != w.live || rows[i].Stale != w.stale {
			t.Errorf("%s: live=%v stale=%v, want live=%v stale=%v", rows[i].Symbol, rows[i].Live, rows[i].Stale, w.live, w.stale)
		}
	}
}

// With Go owning candles the Desk freshness is the newest stored bar of each watched pair, and the engine health
// call is not made; with the flag unset the engine feed wins.
func TestDeskFreshnessReadsTheStoreWhenGoOwnsCandles(t *testing.T) {
	ctx := context.Background()
	var health atomic.Int32
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		health.Add(1)
		io.WriteString(w, `{"feed":[{"instrument":"WTICO/USD","granularity":"M5","lastCandleTime":"2026-01-01T10:05:00Z"}]}`)
	}))
	defer eng.Close()
	freshMu.Lock()
	delete(feedByEng, eng.URL)
	freshMu.Unlock()
	st := queue.NewDB(testutil.DB(t))
	hs := httptest.NewServer(New(Config{EngineURL: eng.URL}, st, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	defer hs.Close()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO instruments (symbol,name,market) VALUES
		('WTICO/USD','WTI','commodities'), ('BCO/USD','Brent','commodities'), ('XAU/USD','Gold','commodities'),
		('XAG/USD','Silver','commodities')`); err != nil {
		t.Fatal(err)
	}
	newest := time.Now().UTC().Truncate(time.Minute)
	for inst, at := range map[string]time.Time{"WTICO/USD": newest.Add(-5 * time.Minute), "BCO/USD": newest.Add(-20 * time.Minute), "XAU/USD": newest} {
		cs := []marketdata.Candle{{Time: at.Add(-5 * time.Minute), Complete: true}, {Time: at, Complete: true}}
		if _, err := marketdata.Upsert(ctx, st.DB, inst, "M5", cs); err != nil {
			t.Fatal(err)
		}
	}
	// XAG/USD is watched on M5 but the store holds only H1 bars
	silverH1 := newest.Truncate(time.Hour)
	if _, err := marketdata.Upsert(ctx, st.DB, "XAG/USD", "H1", []marketdata.Candle{{Time: silverH1.Add(-time.Hour), Complete: true}, {Time: silverH1, Complete: true}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,BCO/USD,XAG/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	desk := func() map[string]map[string]any {
		code, body := call(t, "GET", hs.URL+"/api/v1/desk", "", "", nil)
		if code != 200 {
			t.Fatalf("desk: %d %v", code, body)
		}
		out := map[string]map[string]any{}
		for _, r := range body["instruments"].([]any) {
			out[r.(map[string]any)["symbol"].(string)] = r.(map[string]any)
		}
		return out
	}

	if wti := desk()["WTICO/USD"]; wti["live"] != true || !sameTime(wti["dataThrough"], "2026-01-01T10:05:00Z") || health.Load() != 1 {
		t.Fatalf("with the flag unset the engine feed wins: %v, %d health calls", wti, health.Load())
	}

	if _, _, err := settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("candles"): "go"}, nil); err != nil {
		t.Fatal(err)
	}
	// the flag-unset call filled the feed cache; a warm cache would hide an engine health call
	freshMu.Lock()
	delete(feedByEng, eng.URL)
	freshMu.Unlock()
	rows := desk()
	for sym, w := range map[string]struct {
		through     time.Time
		live, stale bool
	}{
		"WTICO/USD": {newest.Add(-5 * time.Minute), true, false},
		"BCO/USD":   {newest.Add(-20 * time.Minute), true, true}, // a bare watcher is M5; 4 bars old is stale
		"XAU/USD":   {newest, false, false},                      // stored but unwatched: the imported time, not live
		"XAG/USD":   {silverH1, false, false},                    // watched M5 with no stored M5 bar: the imported time, not live
	} {
		r := rows[sym]
		if r["live"] != w.live || r["stale"] != w.stale || !sameTime(r["dataThrough"], w.through.Format(time.RFC3339)) {
			t.Errorf("%s: %v, want through %s live %v stale %v", sym, r, w.through.Format(time.RFC3339), w.live, w.stale)
		}
	}
	if health.Load() != 1 {
		t.Fatalf("an owned store needs no engine health call: %d calls", health.Load())
	}
}
