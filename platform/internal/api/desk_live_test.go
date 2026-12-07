package api

import (
	"context"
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
	fake := httptest.NewServer(http.NotFoundHandler())
	defer fake.Close()
	feed := map[string]time.Time{"OLD|M5": now.Add(-16 * time.Minute), "NEW|M5": now.Add(-14 * time.Minute), "DAILY|D": now.Add(-30 * 24 * time.Hour)}

	s := &Server{st: queue.NewDB(testutil.DB(t)), eng: tools.NewEngine(fake.URL)}
	rows := []deskRow{
		{Symbol: "OLD", Granularity: []string{"M5"}},
		{Symbol: "NEW", Granularity: []string{"M5"}},
		{Symbol: "IMPORTED", Granularity: []string{"M5"}},
		// D does not convert to a bar length, so an old D candle never marks the row stale
		{Symbol: "DAILY", Granularity: []string{"D"}},
	}
	s.overlayLive(context.Background(), rows, feed)

	want := []struct{ live, stale bool }{{true, true}, {true, false}, {false, false}, {true, false}}
	for i, w := range want {
		if rows[i].Live != w.live || rows[i].Stale != w.stale {
			t.Errorf("%s: live=%v stale=%v, want live=%v stale=%v", rows[i].Symbol, rows[i].Live, rows[i].Stale, w.live, w.stale)
		}
	}
}

// The Desk freshness is the newest stored bar of each watched pair, whatever the candle owner flag, and the engine
// health call is not made.
func TestDeskFreshnessReadsTheStore(t *testing.T) {
	ctx := context.Background()
	var health atomic.Int32
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" {
			health.Add(1)
		}
		http.NotFound(w, r)
	}))
	defer eng.Close()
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
	for _, owner := range []string{"", "node"} {
		if owner != "" {
			if _, _, err := settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{settings.JobOwnerKey("candles"): owner}, nil); err != nil {
				t.Fatal(err)
			}
		}
		code, body := call(t, "GET", hs.URL+"/api/v1/desk", "", "", nil)
		if code != 200 {
			t.Fatalf("desk: %d %v", code, body)
		}
		rows := map[string]map[string]any{}
		for _, r := range body["instruments"].([]any) {
			rows[r.(map[string]any)["symbol"].(string)] = r.(map[string]any)
		}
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
				t.Errorf("owner %q %s: %v, want through %s live %v stale %v", owner, sym, r, w.through.Format(time.RFC3339), w.live, w.stale)
			}
		}
	}
	if health.Load() != 0 {
		t.Fatalf("the Desk needs no engine health call: %d calls", health.Load())
	}
}
