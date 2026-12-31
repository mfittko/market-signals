package api

import (
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const aapl = "ALP/AAPL"

// The settings refuse a pair without signals, so these tests write watched pairs, bots and positions into the store.
func removalSettings() map[string]any {
	off := map[string]any{"enabled": false}
	return map[string]any{
		"watchers": "WTICO/USD|H1,ALP/AAPL|M5, ALP/SPY|M5,ALP/AAPL|M15", "mutedPairs": "ALP/AAPL|M5,ALP/SPY|M5", "instrument": aapl,
		"bot": map[string]any{"riskPct": 2.0, "bots": map[string]any{"ALP/AAPL|M5": off, "ALP/SPY|M5": off},
			"leverage": map[string]any{aapl: 2.0, "ALP/SPY": 3.0}, "watchers": "ALP/AAPL|M5,ALP/SPY|M5"},
	}
}

func openPaper(t *testing.T, d *sql.DB, key, symbol string, gran *string) {
	t.Helper()
	in := ledger.OpenInput{Instrument: symbol, Granularity: gran, Side: "long", Notional: 10, Price: 180, Leverage: 1, Stop: 90}
	if _, err := ledger.Open(t.Context(), d, key, in, testNow()); err != nil {
		t.Fatal(err)
	}
}

func execAll(t *testing.T, d *sql.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err, q)
		}
	}
}

// storeBar stores one closed bar with a spread.
func storeBar(t *testing.T, d *sql.DB, symbol, gran string, at time.Time, price float64) {
	t.Helper()
	bar := marketdata.Candle{Time: at, Open: price, High: price, Low: price, Close: price, Spread: 0.1, Complete: true}
	if n, err := marketdata.Upsert(t.Context(), d, symbol, gran, []marketdata.Candle{bar}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

// removalStore holds AAPL and SPY, each with two bars, a signal, its snapshot and recheck, a decision, a watched pair, a
// bot that is off and an open position. The last stored close of both is 187.2.
func removalStore(t *testing.T, stored map[string]any) *sql.DB {
	t.Helper()
	d, m5 := testutil.DB(t), "M5"
	seedAccount(t, queue.NewDB(d))
	testutil.StoreSettings(t, d, stored)
	for ticker, kind := range map[string]string{"AAPL": "stock", "SPY": "etf"} {
		storedStock(t, d, ticker, kind)
		symbol := "ALP/" + ticker
		storeBar(t, d, symbol, "M5", time.Date(2026, 9, 30, 15, 0, 0, 0, time.UTC), 185)
		storeBar(t, d, symbol, "M5", time.Date(2026, 9, 30, 15, 5, 0, 0, time.UTC), 187.2)
		openPaper(t, d, "open "+ticker, symbol, &m5)
		execAll(t, d,
			`INSERT INTO signals (instrument, granularity, time, kind, signal) VALUES ('`+symbol+`', 'M5', '2026-09-30T15:05:00.000000Z', 'supertrend-flip', 'buy')`,
			`INSERT INTO signal_snapshots (instrument, granularity, time, schema_version, snapshot) VALUES ('`+symbol+`', 'M5', '2026-09-30T15:05:00.000000Z', 1, '{}')`,
			`INSERT INTO rechecks (source_key, instrument, granularity, signal_time, at, verdict) VALUES ('`+symbol+`', '`+symbol+`', 'M5', '2026-09-30T15:05:00.000000Z', '2026-09-30T15:06:00.000000Z', 'yes')`,
			`INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest) VALUES ('`+symbol+`', '`+symbol+`', 'M5', 'flip', 'engine', '{}', 'd')`)
	}
	return d
}

// priceTables are the tables whose rows of an instrument go with it.
var priceTables = []string{"instruments", "candles", "candle_spreads", "signals", "signal_snapshots", "rechecks"}

// instrumentRows holds the rows of an instrument by table, without the tables that have none.
func instrumentRows(t *testing.T, d *sql.DB, symbol string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, table := range append([]string{"snapshots", "ledger_positions", "ledger_trades"}, priceTables...) {
		column := "instrument"
		if table == "instruments" {
			column = "symbol"
		}
		rows, err := d.Query(`SELECT * FROM `+table+` WHERE `+column+`=? ORDER BY 1, 2, 3`, symbol)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			row, into := make([]any, len(cols)), make([]any, len(cols))
			for i := range row {
				into[i] = &row[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			out[table] += fmt.Sprintln(row...)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return out
}

func pricesIn(rows map[string]string) map[string]string {
	rows = maps.Clone(rows)
	for _, table := range []string{"snapshots", "ledger_positions", "ledger_trades"} {
		delete(rows, table)
	}
	return rows
}

func storedValues(t *testing.T, d *sql.DB) map[string]any {
	t.Helper()
	snap, err := settings.Load(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	return snap.Values
}

// closedAt lists the trades of AAPL.
func closedAt(t *testing.T, d *sql.DB) (out string) {
	t.Helper()
	if err := d.QueryRow(`SELECT coalesce(group_concat(close_reason || ' ' || close_price, ', ' ORDER BY id), '') FROM ledger_trades WHERE instrument='ALP/AAPL'`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestARemovalTakesEverythingOfOneInstrument(t *testing.T) {
	d := removalStore(t, removalSettings())
	s, other, before := stockServer(d, newStocks(), io.Discard), instrumentRows(t, d, "ALP/SPY"), instrumentRows(t, d, aapl)
	if len(pricesIn(before)) != len(priceTables) {
		t.Fatalf("the store holds only %v", before)
	}
	if got := want(t, s, "GET", "/api/v1/sources", "", "200"); !strings.Contains(got, `"ticker":"AAPL","closing":[187.2]`) {
		t.Errorf("the closing price: %s", got)
	}
	if got := want(t, s, "DELETE", addRoute+"/AAPL", "", "200"); strings.Contains(got, "AAPL") || !strings.Contains(got, `"ticker":"SPY"`) {
		t.Errorf("removed: %s", got)
	}
	left := instrumentRows(t, d, aapl)
	if prices := pricesIn(left); len(prices) != 0 || left["snapshots"] != before["snapshots"] || left["ledger_positions"] == "" || closedAt(t, d) != "removed 187.2" {
		t.Errorf("left %v, trades %q", left, closedAt(t, d))
	}
	if now := instrumentRows(t, d, "ALP/SPY"); !reflect.DeepEqual(now, other) {
		t.Errorf("SPY changed: %v, was %v", now, other)
	}
	wanted := map[string]any{"watchers": "WTICO/USD|H1, ALP/SPY|M5", "mutedPairs": "ALP/SPY|M5",
		"bot": map[string]any{"riskPct": 2.0, "bots": map[string]any{"ALP/SPY|M5": map[string]any{"enabled": false}},
			"leverage": map[string]any{"ALP/SPY": 3.0}, "watchers": "ALP/SPY|M5"}}
	if got := storedValues(t, d); !reflect.DeepEqual(got, wanted) {
		t.Errorf("settings %v, want %v", got, wanted)
	}
}

func TestARemovalLeavesAUsableBotBlock(t *testing.T) {
	for name, c := range map[string]struct{ stored, want map[string]any }{
		// the schema refuses a null entry, so a write of this block would fail
		"a bad value of another instrument": {map[string]any{"bots": map[string]any{"ALP/SPY|M5": nil}}, map[string]any{"bots": map[string]any{"ALP/SPY|M5": nil}}},
		// a blank list without a map of bots means every pair
		"a flat bot of this instrument only": {map[string]any{"enabled": false, "watchers": "ALP/AAPL|M5"}, map[string]any{"enabled": false, "watchers": "", "bots": map[string]any{}}},
		"a flat bot of every pair": {map[string]any{"enabled": false, "watchers": "", "leverage": map[string]any{aapl: 2.0}},
			map[string]any{"enabled": false, "watchers": "", "leverage": map[string]any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			stored := removalSettings()
			stored["bot"] = c.stored
			d := removalStore(t, stored)
			want(t, stockServer(d, newStocks(), io.Discard), "DELETE", addRoute+"/AAPL", "", "200")
			if got := storedValues(t, d)["bot"]; !reflect.DeepEqual(got, any(c.want)) {
				t.Errorf("bot %v, want %v", got, c.want)
			}
		})
	}
}

// A position without a timeframe closes at the newest bar of all pairs, and one whose pair has no bar at its last mark. A
// pair does not need to be watched.
func TestEachPositionClosesAtTheLastStoredPriceOfItsPair(t *testing.T) {
	d, m30 := removalStore(t, removalSettings()), "M30"
	storeBar(t, d, aapl, "M15", time.Date(2026, 9, 30, 15, 15, 0, 0, time.UTC), 188)
	openPaper(t, d, "no timeframe", aapl, nil)
	openPaper(t, d, "no bar", aapl, &m30)
	s := stockServer(d, newStocks(), io.Discard)
	if got := want(t, s, "GET", "/api/v1/sources", "", "200"); !strings.Contains(got, `"closing":[187.2,188,180]`) {
		t.Errorf("the closing prices: %s", got)
	}
	want(t, s, "DELETE", addRoute+"/AAPL", "", "200")
	if got := closedAt(t, d); got != "removed 187.2, removed 188.0, removed 180.0" {
		t.Errorf("trades %q", got)
	}
}

func TestARemovalIsRefusedWhileTheInstrumentIsNeeded(t *testing.T) {
	const botOff, watchOther = "Switch the bot off.", "Watch another pair first."
	with := func(changes map[string]any) map[string]any {
		all := removalSettings()
		maps.Copy(all, changes)
		return all
	}
	for name, c := range map[string]struct {
		stored map[string]any
		text   string
	}{
		"a bot":                  {with(map[string]any{"bot": map[string]any{"bots": map[string]any{"ALP/AAPL|M5": map[string]any{"enabled": true}}}}), "Paper bot M5: " + botOff},
		"a flat bot":             {with(map[string]any{"bot": map[string]any{"enabled": true}}), "Paper bot M15: " + botOff},
		"the only watched pairs": {with(map[string]any{"watchers": "ALP/AAPL|M5,ALP/AAPL|M15"}), watchOther},
		"the default pair":       {with(map[string]any{"watchers": ""}), watchOther},
	} {
		t.Run(name, func(t *testing.T) {
			d := removalStore(t, c.stored)
			rows, values := instrumentRows(t, d, aapl), storedValues(t, d)
			if got := want(t, stockServer(d, newStocks(), io.Discard), "DELETE", addRoute+"/AAPL", "", "409 instrument_in_use"); !strings.Contains(got, c.text) {
				t.Errorf("no recovery in %s", got)
			}
			if now := instrumentRows(t, d, aapl); !reflect.DeepEqual(now, rows) || !reflect.DeepEqual(storedValues(t, d), values) {
				t.Errorf("a refusal changed the store: %v, was %v", now, rows)
			}
		})
	}
}

// The trigger runs with the first closing, so between the first check and the transaction that deletes.
func TestAChangeAfterTheClosingRefusesTheRemoval(t *testing.T) {
	for name, c := range map[string]struct{ change, text, recovery, trades string }{
		"a bot is switched on": {`UPDATE settings SET value=json_set(value, '$.bots."ALP/AAPL|M5".enabled', json('true')) WHERE key='bot';`, "Paper bot M5: Switch the bot off.",
			`UPDATE settings SET value=json_set(value, '$.bots."ALP/AAPL|M5".enabled', json('false')) WHERE key='bot'`, "removed 187.2"},
		"a position is opened": {`INSERT INTO ledger_positions (instrument, side, notional, units, entry_price, entry_time, leverage, margin, stop, last_mark, last_mark_at, granularity)
			SELECT instrument, side, notional, units, entry_price, entry_time, leverage, margin, stop, last_mark, last_mark_at, 'M30' FROM ledger_positions WHERE id=NEW.position_id;`,
			"Open paper position M30: Remove the instrument again.", `SELECT 1`, "removed 187.2, removed 180.0"},
	} {
		t.Run(name, func(t *testing.T) {
			d := removalStore(t, removalSettings())
			s, prices := stockServer(d, newStocks(), io.Discard), pricesIn(instrumentRows(t, d, aapl))
			execAll(t, d, `CREATE TRIGGER change AFTER INSERT ON ledger_trades BEGIN `+c.change+` END`)
			if got := want(t, s, "DELETE", addRoute+"/AAPL", "", "409 instrument_in_use"); !strings.Contains(got, c.text) {
				t.Errorf("no recovery in %s", got)
			}
			if now := pricesIn(instrumentRows(t, d, aapl)); !reflect.DeepEqual(now, prices) || storedValues(t, d)["watchers"] != removalSettings()["watchers"] {
				t.Errorf("a refusal deleted something: %v, was %v", now, prices)
			}
			execAll(t, d, `DROP TRIGGER change`, c.recovery)
			want(t, s, "DELETE", addRoute+"/AAPL", "", "200")
			if got := closedAt(t, d); got != c.trades || len(pricesIn(instrumentRows(t, d, aapl))) != 0 {
				t.Errorf("trades %q, want %q", got, c.trades)
			}
		})
	}
}

// The trigger closes the second position at its stop while the removal closes the first one.
func TestARemovalContinuesWhenAStopClosesAPositionFirst(t *testing.T) {
	d, m30 := removalStore(t, removalSettings()), "M30"
	openPaper(t, d, "second", aapl, &m30)
	execAll(t, d, `CREATE TRIGGER stop AFTER INSERT ON ledger_trades WHEN NEW.close_reason='removed' BEGIN
		INSERT INTO ledger_trades (position_id, instrument, side, notional, units, entry_price, entry_time, close_price, close_time, leverage, realized, close_reason, granularity)
			SELECT id, instrument, side, notional, units, entry_price, entry_time, stop, NEW.close_time, leverage, 0, 'stop', granularity
			FROM ledger_positions WHERE instrument=NEW.instrument AND id<>NEW.position_id;
		UPDATE ledger_positions SET closed_at=NEW.close_time WHERE instrument=NEW.instrument AND id<>NEW.position_id; END`)
	want(t, stockServer(d, newStocks(), io.Discard), "DELETE", addRoute+"/AAPL", "", "200")
	if got, left := closedAt(t, d), pricesIn(instrumentRows(t, d, aapl)); got != "removed 187.2, stop 90.0" || len(left) != 0 {
		t.Errorf("trades %q, left %v", got, left)
	}
}

// Each trigger stops the work after the closing:before the first write of the deletion, and inside its transaction.
func TestASecondRemovalFinishesTheWorkAfterAStop(t *testing.T) {
	for name, at := range map[string]string{"before the deletion": "INSERT ON settings_revisions", "inside the deletion": "DELETE ON signals"} {
		t.Run(name, func(t *testing.T) {
			d := removalStore(t, removalSettings())
			prices, values := pricesIn(instrumentRows(t, d, aapl)), storedValues(t, d)
			execAll(t, d, `CREATE TRIGGER stop BEFORE `+at+` BEGIN SELECT RAISE(ABORT, 'stop'); END`)
			for range 2 { // the closing happens once, also when the second try stops
				want(t, stockServer(d, newStocks(), io.Discard), "DELETE", addRoute+"/AAPL", "", "500")
				if now := pricesIn(instrumentRows(t, d, aapl)); closedAt(t, d) != "removed 187.2" || !reflect.DeepEqual(now, prices) || !reflect.DeepEqual(storedValues(t, d), values) {
					t.Errorf("after the stop: trades %q, rows %v, want %v", closedAt(t, d), now, prices)
				}
			}
			execAll(t, d, `DROP TRIGGER stop`)
			want(t, stockServer(d, newStocks(), io.Discard), "DELETE", addRoute+"/AAPL", "", "200")
			if left := pricesIn(instrumentRows(t, d, aapl)); closedAt(t, d) != "removed 187.2" || len(left) != 0 {
				t.Errorf("after the second click: trades %q, left %v", closedAt(t, d), left)
			}
		})
	}
}

func TestASweepBringsNothingOfARemovedInstrumentBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, n := testutil.DB(t), newStocks()
		connectStocks(t, d)
		s := stockServer(d, n, io.Discard)
		keeper := &marketdata.Keeper{Store: marketdata.PGStore{DB: d}, Feeds: s.cfg.Feeds, Log: slog.New(slog.DiscardHandler), NewSources: true, Health: &marketdata.FeedHealth{}}
		sweep := func() {
			if err := keeper.Tick(t.Context()); err != nil {
				t.Error(err)
			}
		}
		watch := func() {
			testutil.StoreSettings(t, d, map[string]any{"watchers": "WTICO/USD|M5,ALP/AAPL|M5"})
		}
		sleepUntil(15, 0, 10)
		storedStock(t, d, "AAPL", "stock")
		for _, again := range []bool{false, true} {
			watch()
			n.delay = 2 * time.Second
			asked, _ := n.count()
			var running sync.WaitGroup
			running.Go(sweep)
			synctest.Wait()
			if bars, _ := n.count(); bars != asked+1 {
				t.Fatalf("%d requests for bars, want one that still runs", bars-asked)
			}
			want(t, s, "DELETE", addRoute+"/AAPL", "", "200")
			if again {
				want(t, s, "POST", addRoute, addBody("AAPL", true), "200")
			}
			running.Wait()
			if left := instrumentRows(t, d, aapl); left["candles"] != "" || (left["instruments"] != "") != again {
				t.Fatalf("added again %v: the sweep stored %.300v", again, left)
			}
			if !again {
				storedStock(t, d, "AAPL", "stock")
			}
		}
		n.delay = 0
		watch()
		sweep()
		if left := instrumentRows(t, d, aapl); left["candles"] == "" || left["signals"] != "" {
			t.Errorf("after the next sweep: %.300v", left)
		}
	})
}
