package alpaca

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

func newLoop(d *sql.DB, s *service) (*Loop, *bytes.Buffer) {
	log := &bytes.Buffer{}
	return &Loop{DB: d, Log: slog.New(slog.NewTextHandler(log, nil)), Network: s, Latest: &Latest{}}, log
}

func connect(t *testing.T, d *sql.DB, id any) {
	t.Helper()
	patch := map[string]any{settings.AlpacaKeyID: nil, settings.AlpacaSecret: nil, settings.AlpacaAccount: nil}
	if id != nil {
		patch = map[string]any{settings.AlpacaKeyID: key.ID, settings.AlpacaSecret: key.Secret, settings.AlpacaAccount: map[string]any{"id": id, "number": "TEST12345"}}
	}
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, patch, nil); err != nil {
		t.Fatal(err)
	}
}

// connected is a database with a connected account and with Pushover on.
func connected(t *testing.T) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true, "consoleUrl": "https://console.example"}, nil); err != nil {
		t.Fatal(err)
	}
	connect(t, d, accountID)
	return d
}

func storeOrder(t *testing.T, d *sql.DB, state string) {
	t.Helper()
	change(t, d, `INSERT INTO alpaca_orders (id, account_id, kind, symbol, side, quantity, type, time_in_force, state, send_until)
		VALUES ('`+ownID+`', '`+accountID+`', 'test', 'SPY', 'buy', '1', 'market', 'day', '`+state+`', '2026-01-05T15:32:00.000000Z')`)
}

func change(t *testing.T, d *sql.DB, query string) {
	t.Helper()
	if _, err := d.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func look(t *testing.T, l *Loop) {
	t.Helper()
	if err := l.look(t.Context()); err != nil && !errors.Is(err, errDisconnected) {
		t.Fatal(err)
	}
}

// watch runs a loop for a time and waits for its end.
func watch(l *Loop, d time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); l.Run(ctx) }()
	time.Sleep(d)
	cancel()
	<-done
}

// stored checks the number of stops and messages.
func stored(t *testing.T, name string, d *sql.DB, stops, messages int) {
	t.Helper()
	var gotStops, gotMessages int
	if err := d.QueryRow(`SELECT (SELECT count(*) FROM alpaca_stops), (SELECT count(*) FROM alert_deliveries)`).Scan(&gotStops, &gotMessages); err != nil {
		t.Fatal(err)
	}
	if gotStops != stops || gotMessages != messages {
		t.Errorf("%s: %d stops and %d messages, want %d and %d", name, gotStops, gotMessages, stops, messages)
	}
}

func TestWithoutAnAccountTheLoopReadsOnlyTheSettings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "old.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		names, err := fs.Glob(migrations.SQLite, "*.sql")
		if err != nil {
			t.Fatal(err)
		}
		before := fstest.MapFS{} // an old database, still without the tables of this loop
		for _, name := range names[:13] {
			data, err := fs.ReadFile(migrations.SQLite, name)
			if err != nil {
				t.Fatal(err)
			}
			before[name] = &fstest.MapFile{Data: data}
		}
		for _, files := range []fs.FS{before, migrations.SQLite} {
			if err := db.MigrateSQLite(t.Context(), d, files); err != nil {
				t.Fatal(err)
			}
			s := newService()
			l, log := newLoop(d, s)
			watch(l, 10*time.Minute)
			if len(s.calls) != 0 || log.Len() != 0 {
				t.Fatalf("requests %v, log %q", s.calls, log)
			}
		}
		stored(t, "no account", d, 0, 0)
		var rows int
		if err := d.QueryRow(`SELECT (SELECT count(*) FROM alpaca_orders) + (SELECT count(*) FROM settings) + (SELECT count(*) FROM settings_revisions)`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("%d rows stored, %v", rows, err)
		}
	})
}

func TestEachDifferenceStoresOneStopAndOneMessage(t *testing.T) {
	const foreign = `{"id":"1","symbol":"AAPL","side":"sell","qty":"2","type":"limit","time_in_force":"gtc","status":"new","filled_qty":"0"}`
	for name, c := range map[string]struct {
		known             bool
		orders, positions string
		sides             string
	}{
		"unknown order":          {false, foreign, ``, "none in our record, sell 2 AAPL limit gtc at Alpaca"},
		"missing order":          {true, ``, ``, "buy 1 SPY market day in our record, none at Alpaca"},
		"other content":          {true, strings.Replace(noFill, "buy", "sell", 1), ``, "buy 1 SPY market day in our record, sell 1 SPY market day at Alpaca"},
		"two orders with our ID": {true, noFill + `,` + noFill, ``, "none in our record, buy 1 SPY market day at Alpaca"},
		"unknown position":       {false, ``, spy, "none in our record, long 1 at Alpaca"},
		"another quantity":       {true, filled, strings.Replace(spy, `"1"`, `"2"`, 1), "long 1 in our record, long 2 at Alpaca"},
	} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			if c.known {
				storeOrder(t, d, "known")
			}
			s := newService()
			s.orders, s.positions = `[`+c.orders+`]`, `[`+c.positions+`]`
			l, log := newLoop(d, s)
			watch(l, 11*time.Minute)
			if len(s.calls) < 30 || log.Len() != 0 {
				t.Errorf("%s: %d requests in ten rounds, log %q", name, len(s.calls), log)
			}
			for _, call := range s.calls {
				if !strings.HasPrefix(call, "GET ") {
					t.Errorf("%s: %s", name, call)
				}
			}
			stored(t, name, d, 1, 1)
			_, stop, err := Stored(t.Context(), d, accountID)
			if err != nil || stop == nil || !strings.Contains(stop.Difference, c.sides) {
				t.Fatalf("%s: stop %+v, %v", name, stop, err)
			}
			var event string
			if err := d.QueryRow(`SELECT event FROM alert_deliveries`).Scan(&event); err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{"No new order leaves.", StopRecovery, `"deepLink":"https://console.example/portfolio/alpaca"`} {
				if !strings.Contains(event, part) {
					t.Errorf("%s: the message %s has no %q", name, event, part)
				}
			}
			for _, part := range []string{"TEST12345", accountID, "SPY", "AAPL"} {
				if strings.Contains(event, part) {
					t.Errorf("%s: the message holds %s", name, part)
				}
			}
		})
	}
}

func TestAFillBetweenTheReadsCausesNoStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeOrder(t, d, "known")
		s := newService()
		s.orders = `[` + noFill + `]`
		s.during = func(path string) {
			if path == "/v2/positions" { // the order list left before the fill
				s.orders, s.positions = `[`+filled+`]`, `[`+spy+`]`
			}
		}
		l, _ := newLoop(d, s)
		look(t, l)
		if l.first == "" {
			t.Fatal("the first round did not see the fill")
		}
		watch(l, 5*time.Minute)
		stored(t, "a fill between the reads", d, 0, 0)
		if r, _, err := Stored(t.Context(), d, accountID); err != nil || r.Status != "filled" || l.first != "" {
			t.Fatalf("order %+v, first sight %q, %v", r, l.first, err)
		}
	})
}

func TestOnlyTwoEqualSightsWithFiveSecondsBetweenCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		s := newService()
		l, _ := newLoop(d, s)
		other := strings.Replace(spy, "SPY", "AAPL", 1)
		for i, step := range []struct {
			positions string
			status    int
			wait      time.Duration
			stops     int
		}{
			{spy, 200, 0, 0},
			{spy, 200, 4999 * time.Millisecond, 0}, // the second sight comes too early
			{other, 200, time.Second, 0},           // another difference starts again
			{``, 200, 5 * time.Second, 0},          // a clean round forgets it
			{other, 200, time.Minute, 0},
			{other, 500, 5 * time.Second, 0}, // an incomplete round is no sight
			{other, 200, 5 * time.Second, 1},
		} {
			time.Sleep(step.wait)
			s.positions, s.status, s.calls = `[`+step.positions+`]`, step.status, nil
			look(t, l)
			if len(s.calls) == 0 {
				t.Fatalf("step %d ran no round", i)
			}
			stored(t, fmt.Sprintf("step %d", i), d, step.stops, step.stops)
		}
	})
}

func TestThePaceOfTheRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		s := newService()
		var at []time.Time
		s.during = func(string) { at = append(at, time.Now()) }
		l, _ := newLoop(d, s)
		watch(l, 119*time.Second)
		if len(s.calls) != 6 || at[3].Sub(at[0]) != time.Minute {
			t.Fatalf("without an order: %v at %v", s.calls, at)
		}
		s.post = func(func() *http.Response) (*http.Response, error) { return reply(500, "", nil), nil }
		blocked := strings.Replace(s.account, "ACTIVE", "ACCOUNT_CLOSED", 1)
		for _, c := range []struct {
			state, orders, account string
			want                   int
		}{
			{"known", `[` + noFill + `]`, s.account, 36},
			{"waiting", `[]`, s.account, 12*4 + 2*2}, // two tries with an unclear answer, each with a second look at the account
			{"waiting", `[]`, blocked, 12 * 5},
		} {
			change(t, d, `DELETE FROM alpaca_orders`)
			storeOrder(t, d, c.state)
			s.orders, s.account, s.calls = c.orders, c.account, nil
			l, _ = newLoop(d, s)
			watch(l, 59*time.Second)
			if len(s.calls) != c.want || c.want > 120 {
				t.Fatalf("%d requests in a minute with a %s order, want %d", len(s.calls), c.state, c.want)
			}
		}
		s.status, s.calls, at = 429, nil, nil
		l, _ = newLoop(d, s)
		watch(l, 119*time.Second)
		if len(s.calls) != 2 || at[1].Sub(at[0]) != time.Minute {
			t.Fatalf("after 429: %v at %v", s.calls, at)
		}
	})
}

func TestAStopBelongsToItsAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeOrder(t, d, "known")
		s := newService()
		l, _ := newLoop(d, s)
		watch(l, 9*time.Second)
		stored(t, "the first account", d, 1, 1)
		old, stop, err := Stored(t.Context(), d, accountID)
		if err != nil || old == nil || stop == nil {
			t.Fatal(old, stop, err)
		}
		l, _ = newLoop(d, s)
		watch(l, 3*time.Minute)
		connect(t, d, nil)
		watch(l, time.Minute)
		connect(t, d, accountID)
		watch(l, 3*time.Minute)
		stored(t, "after a restart and a new connection", d, 1, 1)

		connect(t, d, nil)
		connect(t, d, thatID)
		s.account, s.orders, s.positions = strings.Replace(s.account, accountID, thatID, 1), `[]`, `[]`
		watch(l, 3*time.Minute)
		if r, stop, err := Stored(t.Context(), d, thatID); r != nil || stop != nil || err != nil || l.Latest.For(l.conn).LastRound == nil {
			t.Fatal("the new account:", r, stop, err)
		}
		s.orders = `[` + filled + `]` // our ID at another account
		watch(l, time.Minute+10*time.Second)
		stored(t, "a difference of the new account", d, 2, 2)
		now, again, err := Stored(t.Context(), d, accountID)
		if err != nil || *now != *old || *again != *stop {
			t.Fatalf("the rows of the old account changed: %+v, %+v, %v", now, again, err)
		}
	})
}

func TestACrashDuringTheComparisonLosesAndDoublesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		s := newService()
		s.positions = `[` + spy + `]`
		l, _ := newLoop(d, s)
		look(t, l) // the program ends after the first sight
		stored(t, "the first sight", d, 0, 0)

		// the stop and its message are stored together or not at all
		change(t, d, `CREATE TRIGGER refuse_message BEFORE INSERT ON alert_deliveries BEGIN SELECT RAISE(ABORT, 'store refused'); END`)
		l, log := newLoop(d, s)
		watch(l, 9*time.Second)
		stored(t, "a refused message", d, 0, 0)
		if !strings.Contains(log.String(), "store refused") || strings.Contains(log.String(), key.Secret) {
			t.Fatalf("log %q", log)
		}
		change(t, d, `DROP TRIGGER refuse_message`)
		l, _ = newLoop(d, s)
		watch(l, 9*time.Second)
		stored(t, "after the restart", d, 1, 1)
		l, _ = newLoop(d, s) // the program ended after the stop was stored
		watch(l, 5*time.Minute)
		stored(t, "after the second restart", d, 1, 1)
	})
}

func TestADisconnectDuringTheRoundWritesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeOrder(t, d, "known")
		s := newService()
		s.orders, s.positions = `[`+filled+`]`, `[]` // the share is missing
		s.during = func(path string) {
			if path == "/v2/positions" {
				connect(t, d, nil)
			}
		}
		l, log := newLoop(d, s)
		conn := Connection{key, accountID}
		look(t, l)
		s.during = nil
		connect(t, d, accountID)
		if r, _, err := Stored(t.Context(), d, accountID); err != nil || r.Status != "" || l.first != "" || l.Latest.For(conn).LastRound != nil || log.Len() != 0 {
			t.Fatalf("order %+v, %v, first sight %q, log %q", r, err, l.first, log)
		}
		look(t, l)
		if l.first == "" || l.Latest.For(conn).LastRound == nil {
			t.Fatal("the new connection ran no round")
		}
		connect(t, d, nil)
		look(t, l)
		if l.first != "" || l.Latest.For(conn).LastRound != nil {
			t.Fatal("the values stay after a disconnect")
		}
	})
}
