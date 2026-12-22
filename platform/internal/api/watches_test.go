package api

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/internal/watch"
)

func TestWatchReads(t *testing.T) {
	ctx := t.Context()
	d := testutil.DB(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 1, 5, 10, 6, 0, 0, time.UTC)
	for i, symbol := range []string{"EUR/USD", "GBP/USD", "USD/JPY"} {
		row := alert.Signal{Kind: "volume-impulse", Instrument: symbol, Granularity: "M1", Signal: "sell", Time: now.Add(-time.Minute)}
		check(watch.Impulse(ctx, d, now, &row))
		bars := []indicator.Candle{{Time: now.Format(time.RFC3339), Volume: float64(i + 1)}}
		check(watch.Tick(ctx, d, now.Add(time.Minute), symbol, bars))
	}
	check(watch.Tick(ctx, d, now.Add(5*time.Minute), "GBP/USD", nil))
	check(watch.Tick(ctx, d, now.Add(4*time.Hour), "USD/JPY", nil))
	inputs := `"inputs":{"judged":{"granularity":"M1","barTime":"2026-01-05T10:05:00Z","kind":"volume-impulse","signal":"sell"},` +
		`"line":null,"supertrend":null,"trend":null,"atr":null,"volumeRatio":2,"rsi":null,"extreme":null,"impulseOpen":null,"muted":"thin hour"}`
	bar := `"time":"2026-01-05T10:07:00Z","open":2,"high":2,"low":1,"close":1.5,"volume":9`
	_, err := d.Exec(`INSERT INTO watch_audit(watch_id,bar_time,candle,decision,inputs) VALUES(1,?,?,'confirmed',?)`,
		db.TS(now.Add(time.Minute)), "{"+bar+"}", strings.TrimPrefix(inputs, `"inputs":`))
	check(err)
	_, _, err = settings.Write(ctx, d, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true}, nil)
	check(err)
	check(db.Write(ctx, d, func(tx *sql.Tx) error {
		return alert.Enqueue(ctx, tx, alert.Event{Kind: "watch-1", Instrument: "EUR/USD", Timeframe: "M1", BarTime: now.Add(time.Minute)})
	}))
	d.SetMaxOpenConns(1)
	_, err = d.Exec("PRAGMA query_only=ON")
	check(err)
	s := New(Config{}, queue.NewDB(d), slog.Default())
	request := func(method, suffix string, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(method, "http://localhost/api/v1/watches"+suffix, nil))
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, suffix, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	var result struct {
		Watches []watch.Watch
		Audit   []watch.Entry
	}
	list := request("GET", "", 200)
	event := `"events":[{` + bar + `,"decision":"confirmed",` + inputs + `,"text":"EUR/USD DOWN confirmed @ 1.5: 20-bar low on 2.0x volume","delivery":"pending"}]`
	if !strings.Contains(string(list), event) || strings.Count(string(list), `"events":[]`) != 2 {
		t.Fatalf("list %s, want one %s and two empty event lists", list, event)
	}
	check(json.Unmarshal(list, &result))
	ws := result.Watches
	if len(ws) != 3 || ws[0].State != "open" || ws[1].State != "waiting for data" || ws[2].State != "discarded" ||
		ws[2].Outcome != "lifetime" || ws[2].Deadline != db.TS(now.Add(90*time.Minute)) || ws[2].HardDeadline != db.TS(now.Add(4*time.Hour)) ||
		len(ws[2].Triggers) != 1 || ws[2].Triggers[0].BarTime != db.TS(now.Add(-time.Minute)) || ws[2].Triggers[0].Signal != "sell" {
		t.Fatalf("watches: %+v", ws)
	}
	audit := request("GET", "/3/audit", 200)
	check(json.Unmarshal(audit, &result))
	if len(result.Audit) != 1 || result.Audit[0].Volume != 3 || result.Audit[0].Decision != "observe" {
		t.Fatalf("audit: %+v", result.Audit)
	}
	if want := `"inputs":{"judged":{"granularity":"M1","barTime":"2026-01-05T10:05:00Z","kind":"volume-impulse","signal":"sell"},` +
		`"line":null,"supertrend":null,"trend":null,"atr":null,"volumeRatio":null,"rsi":null,"extreme":null,"impulseOpen":null}`; !strings.Contains(string(audit), want) {
		t.Fatalf("audit %s, want %s", audit, want)
	}
	request("POST", "", 405)
	request("PUT", "/3/audit", 405)
	request("GET", "/bad/audit", 400)
	check(d.Close())
	request("GET", "", 500)
	request("GET", "/3/audit", 500)
}
