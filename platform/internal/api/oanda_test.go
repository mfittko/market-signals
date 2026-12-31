package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func oandaRoute(t *testing.T, d *sql.DB, health *marketdata.FeedHealth, sources ...marketdata.Source) func() (int, string) {
	t.Helper()
	h := New(Config{Feeds: marketdata.NewFeeds(d, sources...), FeedHealth: health}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler()
	return func() (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/sources/oanda", nil))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
}

// wtiOnly is a store whose only instrument is WTI of OANDA.
func wtiOnly(t *testing.T) *sql.DB {
	t.Helper()
	d := testutil.RowDB(func(q string, args []driver.NamedValue) []driver.Value {
		if strings.Contains(q, "FROM instruments WHERE source=$1") && args[0].Value == marketdata.SourceOanda {
			return []driver.Value{"WTICO/USD", "WTI", "WTICO/USD"}
		}
		return nil
	})
	t.Cleanup(func() { d.Close() })
	return d
}

func TestTheOandaRouteNamesEachStateOfTheNewestSweep(t *testing.T) {
	const (
		wti  = `[{"symbol":"WTICO/USD","name":"WTI","granularity":"M1"}]`
		gold = `[{"symbol":"XAU/USD","name":"XAU/USD","granularity":"H1"}]` // no stored name
	)
	for _, c := range []struct {
		name           string
		age            time.Duration
		failing, stale []string
		state          string
		wantFailing    string
		wantStale      string
	}{
		{"nothing wrong", 0, nil, nil, "ok", "[]", "[]"},
		{"a failing pair", 0, []string{"WTICO/USD|M1"}, nil, "fault", wti, "[]"},
		{"a late pair", 0, nil, []string{"WTICO/USD|M1"}, "fault", "[]", wti},
		{"a failing and a late pair", 0, []string{"WTICO/USD|M1"}, []string{"XAU/USD|H1"}, "fault", wti, gold},
		{"pairs of another source", 0, []string{"ALP/SPY|M5"}, []string{"ALP/QQQ|M5"}, "ok", "[]", "[]"},
		{"pairs of both sources", 0, []string{"ALP/SPY|M5", "WTICO/USD|M1"}, nil, "fault", wti, "[]"},
		{"a sweep of 5 minutes ago", 5 * time.Minute, nil, nil, "ok", "[]", "[]"},
		{"an older sweep", 5*time.Minute + time.Second, nil, nil, "unknown", "[]", "[]"},
		{"an older sweep with a fault", 6 * time.Minute, []string{"WTICO/USD|M1"}, nil, "unknown", wti, "[]"},
	} {
		synctest.Test(t, func(t *testing.T) {
			health := &marketdata.FeedHealth{}
			get := oandaRoute(t, wtiOnly(t), health)
			health.Store(marketdata.FeedSnapshot{At: time.Now(), Failing: c.failing, Stale: c.stale})
			at := time.Now().UTC().Format(time.RFC3339Nano)
			time.Sleep(c.age)
			want := `{"checkedAt":"` + at + `","failing":` + c.wantFailing + `,"id":"oanda","instruments":1,"name":"OANDA","stale":` + c.wantStale + `,"state":"` + c.state + `"}`
			if code, body := get(); code != 200 || body != want {
				t.Errorf("%s: %d %s, want %s", c.name, code, body, want)
			}
		})
	}
}

func TestTheOandaStateIsUnknownUntilTheFirstSweepAfterAStart(t *testing.T) {
	const unknown = `{"checkedAt":null,"failing":[],"id":"oanda","instruments":1,"name":"OANDA","stale":[],"state":"unknown"}`
	health := &marketdata.FeedHealth{}
	get := oandaRoute(t, wtiOnly(t), health)
	if code, body := get(); code != 200 || body != unknown {
		t.Errorf("after a start: %d %s", code, body)
	}
	health.Store(marketdata.FeedSnapshot{At: time.Now()})
	if code, body := get(); code != 200 || !strings.Contains(body, `"state":"ok"`) || strings.Contains(body, `"checkedAt":null`) {
		t.Errorf("after the first sweep: %d %s", code, body)
	}
	if code, body := oandaRoute(t, wtiOnly(t), nil)(); code != 200 || body != unknown {
		t.Errorf("a program without a keeper: %d %s", code, body)
	}
}

func TestTheOandaRouteAsksNoProviderWhileAlpacaHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, oanda, health := &dataService{}, &clockSource{id: marketdata.SourceOanda}, &marketdata.FeedHealth{}
		get := oandaRoute(t, wtiOnly(t), health, oanda, dataSource(service))
		health.Store(marketdata.FeedSnapshot{At: time.Now()})
		start := time.Now()
		if code, body := get(); code != 200 || !strings.Contains(body, `"state":"ok"`) || time.Since(start) != 0 {
			t.Errorf("%d %s after %s", code, body, time.Since(start))
		}
		if bars, prices := service.count(); bars+prices != 0 || oanda.bars.Load()+oanda.quotes.Load() != 0 {
			t.Errorf("%d requests to Alpaca and %d to OANDA, want none", bars+prices, oanda.bars.Load()+oanda.quotes.Load())
		}
	})
}

type brokenStore struct{}

func (brokenStore) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("store down")
}
func (brokenStore) Driver() driver.Driver { return nil }

func TestTheOandaRouteAnswersAFailedReadWithoutAState(t *testing.T) {
	d := sql.OpenDB(brokenStore{})
	defer d.Close()
	health := &marketdata.FeedHealth{}
	health.Store(marketdata.FeedSnapshot{At: time.Now()})
	if code, body := oandaRoute(t, d, health)(); code != 500 || body != `{"error":"internal error"}` {
		t.Errorf("%d %s", code, body)
	}
}

func TestTheOandaRouteCountsOnlyTheInstrumentsOfOanda(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind) VALUES
		('WTICO/USD', 'WTI', 'commodities', 'oanda', NULL, 'cfd'), ('XAU/USD', 'Gold', 'metals', 'oanda', NULL, 'cfd'), ('ALP/SPY', 'Fund', 'funds', 'alpaca', 'SPY', 'etf')`); err != nil {
		t.Fatal(err)
	}
	if code, body := oandaRoute(t, d, nil)(); code != 200 || !strings.Contains(body, `"instruments":2`) {
		t.Errorf("%d %s", code, body)
	}
}
