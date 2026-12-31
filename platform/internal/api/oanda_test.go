package api

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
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
			want := `{"checkedAt":"` + at + `","failing":` + c.wantFailing + `,"id":"oanda","instrumentUses":[{"symbol":"WTICO/USD","name":"WTI","uses":[]}],"instruments":1,"name":"OANDA","stale":` + c.wantStale + `,"state":"` + c.state + `"}`
			if code, body := get(); code != 200 || body != want {
				t.Errorf("%s: %d %s, want %s", c.name, code, body, want)
			}
		})
	}
}

func TestTheOandaStateIsUnknownUntilTheFirstSweepAfterAStart(t *testing.T) {
	const unknown = `{"checkedAt":null,"failing":[],"id":"oanda","instrumentUses":[{"symbol":"WTICO/USD","name":"WTI","uses":[]}],"instruments":1,"name":"OANDA","stale":[],"state":"unknown"}`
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

// oandaInstruments has WTI and gold of OANDA and a fund. WTI is watched.
func oandaInstruments(t *testing.T) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind) VALUES
		('WTICO/USD', 'WTI', 'commodities', 'oanda', NULL, 'cfd'), ('XAU/USD', 'Gold', 'metals', 'oanda', NULL, 'cfd'), ('ALP/SPY', 'Fund', 'funds', 'alpaca', 'SPY', 'etf')`); err != nil {
		t.Fatal(err)
	}
	testutil.StoreSettings(t, d, map[string]any{"watchers": "WTICO/USD|M5"})
	return d
}

func TestTheOandaRouteCountsOnlyTheInstrumentsOfOandaAndNamesTheirUses(t *testing.T) {
	const uses = `"instrumentUses":[{"symbol":"WTICO/USD","name":"WTI","uses":[{"symbol":"WTICO/USD","use":"Watched pair M5","recovery":"Stop watching the pair."}]},` +
		`{"symbol":"XAU/USD","name":"Gold","uses":[]}],"instruments":2`
	if code, body := oandaRoute(t, oandaInstruments(t), nil)(); code != 200 || !strings.Contains(body, uses) {
		t.Errorf("%d %s", code, body)
	}
}

func TestAHiddenInstrumentLeavesTheDeskUntilItHasAUse(t *testing.T) {
	d := oandaInstruments(t)
	start := func() *httptest.Server { // as after a start of the program
		hs := httptest.NewServer(New(Config{}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler())
		t.Cleanup(hs.Close)
		return hs
	}
	hs := start()
	desk := func(step string, gold bool) {
		t.Helper()
		_, out := call(t, "GET", hs.URL+"/api/v1/desk", "", "", nil)
		want, got := []string{"WTICO/USD", "ALP/SPY"}, []string{}
		if gold {
			want = append(want, "XAU/USD")
		}
		for _, r := range out["instruments"].([]any) {
			got = append(got, r.(map[string]any)["symbol"].(string))
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the Desk has %v, want %v", step, got, want)
		}
		if sums := [3]any{out["realized"], out["trades"], out["wins"]}; sums != [3]any{-45.0, 2.0, 1.0} {
			t.Errorf("%s: the sums of the closed trades are %v", step, sums)
		}
	}
	patch := func(body string, code int) map[string]any {
		t.Helper()
		got, out := call(t, "PATCH", hs.URL+"/api/v1/settings", "", body, nil)
		if got != code {
			t.Fatalf("%s: %d %v", body, got, out)
		}
		return out
	}
	exec := func(q string) {
		t.Helper()
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err, q)
		}
	}
	exec(`INSERT INTO trades (source_key,position_id,instrument,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason)
		VALUES ('t1',1,'WTICO/USD','long',100,1,1,'2026-01-01T00:00:00.000000Z',2,'2026-01-01T01:00:00.000000Z',20,5,'target'),
		('t2',2,'XAU/USD','long',100,1,1,'2026-01-01T00:00:00.000000Z',1,'2026-01-01T02:00:00.000000Z',20,-50,'stop')`)
	desk("at first", true)
	patch(`{"baseRevision":1,"oandaHidden":["XAU/USD"]}`, 200)
	desk("hidden", false)
	hs = start()
	desk("after a restart", false)

	for _, use := range [][2]string{
		{`INSERT INTO alert_rules (version,instrument,timeframe,conditions,cooldown_bars,mode,expires_at,evaluated_to)
			VALUES (1,'XAU/USD','M5','[]',5,'once','2099-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`, `DELETE FROM alert_rules`},
		{`INSERT INTO agents (id,name,instrument,granularity,runtime,allowed_tools) VALUES ('a','Trend','XAU/USD','M5','llm','[]')`, `UPDATE agents SET enabled=0`},
		{`INSERT INTO ledger_positions (instrument,side,notional,units,entry_price,entry_time,leverage,margin,stop,last_mark,last_mark_at)
			VALUES ('XAU/USD','long',100,1,1,'2026-01-01T09:00:00.000000Z',20,5,0.5,1,'2026-01-01T09:00:00.000000Z')`, `UPDATE ledger_positions SET closed_at='2026-01-02T09:00:00.000000Z'`},
	} {
		exec(use[0])
		desk(use[0], true)
		exec(use[1])
		desk(use[1], false)
	}
	patch(`{"baseRevision":2,"watchers":"WTICO/USD|M5,XAU/USD|H1"}`, 200)
	desk("watched", true)

	patch(`{"baseRevision":3,"oandaHidden":[]}`, 200)
	out := patch(`{"baseRevision":4,"oandaHidden":["XAU/USD"]}`, 409)
	want := []any{map[string]any{"symbol": "XAU/USD", "use": "Watched pair H1", "recovery": "Stop watching the pair."}}
	if out["code"] != "prices_in_use" || !reflect.DeepEqual(out["uses"], want) || out["error"] != "An instrument in use cannot be hidden. XAU/USD, Watched pair H1: Stop watching the pair." {
		t.Errorf("the refusal is %v", out)
	}
	patch(`{"baseRevision":4,"watchers":"WTICO/USD|M5"}`, 200)
	desk("not hidden any more", true)

	// a list of an older or changed store, together with a key that this version does not know
	testutil.StoreSettings(t, d, map[string]any{"oandaHidden": []any{"XAU/USD"}, "goneKey": true})
	desk("a list that the store holds already", false)
	patch(`{"baseRevision":6,"port":9000}`, 200)
	desk("after a write of another key", false)
	testutil.StoreSettings(t, d, map[string]any{"oandaHidden": "XAU/USD"})
	desk("a value of the wrong type", true)
}

func TestHidingAnInstrumentChangesNoRequestAndOnlyItsSetting(t *testing.T) {
	d := oandaInstruments(t)
	at := time.Date(2026, 1, 5, 10, 2, 5, 0, time.UTC)
	for _, symbol := range []string{"WTICO/USD", "XAU/USD"} {
		if _, err := marketdata.Upsert(t.Context(), d, symbol, "M5", []marketdata.Candle{{Time: at.Add(-time.Hour).Truncate(5 * time.Minute), Complete: true}}); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String()) // the keeper asks one pair after the other
		io.WriteString(w, `{"candles":[]}`)
	}))
	defer up.Close()
	sweep := func() []string {
		asked = nil
		k := &marketdata.Keeper{Store: marketdata.PGStore{DB: d}, Feeds: oandaAt(d, up.URL), Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return at }, Pause: time.Nanosecond}
		if err := k.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		return asked
	}
	store := &actionServer{t: t, Server: New(Config{}, queue.NewDB(d), slog.New(slog.DiscardHandler))}
	requests, before := sweep(), store.database()
	if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{"oandaHidden": []any{"XAU/USD"}}, nil); err != nil {
		t.Fatal(err)
	}
	after := store.database()
	var changed []string
	for table, rows := range after {
		if was, ok := before[table]; !ok || was != rows {
			changed = append(changed, table)
		}
	}
	slices.Sort(changed)
	if !slices.Equal(changed, []string{"settings oandaHidden", "settings_revisions"}) || len(after) != len(before)+1 {
		t.Errorf("changed: %v", changed)
	}
	if again := sweep(); !slices.Equal(again, requests) || !strings.Contains(strings.Join(again, " "), "XAU") {
		t.Errorf("requests %v, before %v", again, requests)
	}
}
