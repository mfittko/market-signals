package watch

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

var start = time.Date(2026, 1, 5, 10, 6, 0, 0, time.UTC)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func reopen(t *testing.T, path string) *sql.DB {
	d, err := db.Open(t.Context(), path)
	check(t, err)
	t.Cleanup(func() { d.Close() })
	check(t, db.MigrateSQLite(t.Context(), d, migrations.SQLite))
	return d
}

func impulse(at time.Time) alert.Signal {
	return alert.Signal{Instrument: "EUR_USD", Granularity: "M1", Kind: "volume-impulse", Signal: "buy", Time: at.Add(-time.Minute), Notified: 1}
}

// confirmation is a window whose last bar closes one minute after the opening and confirms the move.
func confirmation() []indicator.Candle {
	var bars []indicator.Candle
	for i := range 20 {
		bars = append(bars, bar(start.Add(time.Duration(i-19)*time.Minute)))
	}
	last := bar(start.Add(time.Minute))
	last.High, last.Volume = 4, 63
	return append(bars, last)
}

func bar(at time.Time) indicator.Candle {
	return indicator.Candle{Time: at.Add(-time.Minute).Format(time.RFC3339), Open: 1, High: 3, Low: 1, Close: 2, Volume: 42}
}

func TestArrivalOrder(t *testing.T) {
	ctx := t.Context()
	d := testutil.DB(t)
	incomplete := impulse(start.Add(time.Minute))
	if Impulse(ctx, d, start, &incomplete) == nil {
		t.Fatal("forming impulse accepted")
	}
	directionless := impulse(start)
	directionless.Signal = ""
	if Impulse(ctx, d, start, &directionless) == nil {
		t.Fatal("impulse without buy or sell accepted")
	}
	check(t, Impulse(ctx, d, start, nil))
	other := impulse(start)
	other.Kind = "flip"
	check(t, Impulse(ctx, d, start, &other))
	ws, err := List(ctx, d)
	check(t, err)
	if len(ws) != 0 {
		t.Fatalf("unexpected watch without a completed impulse: %+v", ws)
	}
	var folded alert.Signal
	check(t, json.Unmarshal([]byte(`{"Instrument":"EUR_USD","Granularity":"M5","Time":"2026-01-05T10:00:00Z","Kind":"volume-impulse","Signal":"buy","Price":1.17,"Notified":0,"Reason":"impulse alert already sent on M1"}`), &folded))
	for _, pair := range [][2]alert.Signal{{folded, impulse(start)}, {impulse(start), folded}} {
		d := testutil.DB(t)
		check(t, Impulse(ctx, d, start, &pair[0]))
		check(t, Impulse(ctx, d, start.Add(time.Minute), &pair[0]))
		ws, err := List(ctx, d)
		check(t, err)
		if len(ws) != 1 || ws[0].State != "open" || ws[0].OpenedAt != db.TS(start) || ws[0].Deadline != db.TS(start.Add(90*time.Minute)) ||
			ws[0].HardDeadline != db.TS(start.Add(4*time.Hour)) || len(ws[0].Triggers) != 1 || ws[0].Triggers[0].BarTime != db.TS(pair[0].Time) {
			t.Fatalf("opening: %+v", ws)
		}
		join := start.Add(2 * time.Minute)
		check(t, Tick(ctx, d, join, folded.Instrument, nil))
		check(t, Impulse(ctx, d, join, &pair[1]))
		other := impulse(join)
		other.Instrument = "GBP/USD"
		check(t, Impulse(ctx, d, join, &other))
		ws, err = List(ctx, d)
		check(t, err)
		if len(ws) != 2 || ws[0].State != "waiting for data" || ws[0].Deadline != db.TS(join.Add(90*time.Minute)) ||
			len(ws[0].Triggers) != 2 || ws[0].Triggers[1].ArrivedAt != db.TS(join) || ws[0].Triggers[1].Granularity != pair[1].Granularity || ws[1].Instrument != other.Instrument {
			t.Fatalf("join: %+v", ws)
		}
	}
}

func TestAuditRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "watch.db")
	d := reopen(t, path)
	s := impulse(start)
	check(t, Impulse(ctx, d, start, &s))
	now := start.Add(2 * time.Minute)
	bars := []indicator.Candle{bar(start), bar(start.Add(time.Minute)), bar(now), bar(now.Add(time.Minute)), bar(now.Add(2 * time.Minute))}
	bars[3].Forming = true
	if Tick(ctx, d, now, s.Instrument, append(bars, indicator.Candle{Time: "bad"})) == nil {
		t.Fatal("invalid bar accepted")
	}
	rows, err := Audit(ctx, d, 1)
	check(t, err)
	if len(rows) != 0 {
		t.Fatal("partial tick")
	}
	check(t, Tick(ctx, d, now.Add(time.Minute), s.Instrument, bars))
	check(t, d.Close())
	d = reopen(t, path)
	check(t, Impulse(ctx, d, now.Add(time.Minute), &s))
	ws, err := List(ctx, d)
	check(t, err)
	if len(ws) != 1 || len(ws[0].Triggers) != 1 || ws[0].Deadline != db.TS(start.Add(90*time.Minute)) {
		t.Fatalf("replayed impulse: %+v", ws)
	}
	bars[1].Volume++
	check(t, Tick(ctx, d, now.Add(time.Minute), s.Instrument, bars))
	rows, err = Audit(ctx, d, 1)
	check(t, err)
	if len(rows) != 2 || rows[0].Volume != 42 || rows[1].Candle != bars[2] || rows[1].Decision != "observe" {
		t.Fatalf("audit: %+v", rows)
	}
}

func TestLifetime(t *testing.T) {
	ctx := t.Context()
	d := testutil.DB(t)
	s := impulse(start)
	check(t, Impulse(ctx, d, start, &s))
	tick := func(minutes int, state string, bars ...indicator.Candle) {
		t.Helper()
		check(t, Tick(ctx, d, start.Add(time.Duration(minutes)*time.Minute), s.Instrument, bars))
		ws, err := List(ctx, d)
		check(t, err)
		if ws[0].State != state || (state == "discarded") != (ws[0].Outcome == "lifetime") {
			t.Fatalf("minute %d: %+v", minutes, ws)
		}
	}
	first := confirmation()
	tick(1, "open", first...)
	tick(2, "open", first...)
	tick(3, "waiting for data", first...)
	tick(4, "open", bar(start.Add(4*time.Minute)))
	tick(90, "open", bar(start.Add(90*time.Minute)))
	tick(91, "discarded", bar(start.Add(91*time.Minute)))
	var alerts int
	check(t, d.QueryRow("SELECT (SELECT count(*) FROM signals) + (SELECT count(*) FROM alert_deliveries)").Scan(&alerts))
	if alerts != 0 {
		t.Fatal("expiry generated an alert")
	}
	s = impulse(start.Add(92 * time.Minute))
	check(t, Impulse(ctx, d, start.Add(92*time.Minute), &s))
	ws, err := List(ctx, d)
	check(t, err)
	if len(ws) != 2 || ws[1].State != "open" {
		t.Fatalf("replacement: %+v", ws)
	}
}

func TestWaitingExpiry(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"outage", "recovery", "joins"} {
		d := testutil.DB(t)
		s := impulse(start)
		check(t, Impulse(ctx, d, start, &s))
		check(t, Tick(ctx, d, start.Add(time.Minute), s.Instrument, confirmation()))
		for _, minute := range []int{90, 150, 210, 239, 240} {
			now := start.Add(time.Duration(minute) * time.Minute)
			var bars []indicator.Candle
			want := "waiting for data"
			if minute == 240 {
				want = "discarded"
			}
			if mode == "recovery" && minute > 90 {
				want, bars = "discarded", []indicator.Candle{bar(now)}
			}
			check(t, Tick(ctx, d, now, s.Instrument, bars))
			ws, err := List(ctx, d)
			check(t, err)
			if ws[0].State != want || (want == "discarded") != (ws[0].Outcome == "lifetime") || ws[0].HardDeadline != db.TS(start.Add(4*time.Hour)) {
				t.Fatalf("minute %d: %+v", minute, ws)
			}
			if mode == "joins" && minute < 239 {
				s = impulse(now)
				check(t, Impulse(ctx, d, now, &s))
				ws, err = List(ctx, d)
				check(t, err)
				if len(ws) != 1 || ws[0].Deadline != db.TS(start.Add(time.Duration(min(minute+90, 240))*time.Minute)) {
					t.Fatalf("minute %d: %+v", minute, ws)
				}
			}
		}
	}
}

func TestGraceJoinAtCapacityAfterRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "watch.db")
	d := reopen(t, path)
	for i := range 10 {
		s := impulse(start)
		s.Instrument = fmt.Sprintf("SYM%d", i)
		check(t, Impulse(ctx, d, start, &s))
	}
	check(t, Tick(ctx, d, start.Add(time.Minute), "SYM0", confirmation()))
	now := start.Add(91 * time.Minute)
	check(t, Tick(ctx, d, now, "SYM0", []indicator.Candle{bar(now.Add(-time.Minute))}))
	check(t, d.Close())
	d = reopen(t, path)
	join := now.Add(5 * time.Second)
	s := impulse(now)
	s.Instrument = "SYM0"
	check(t, Impulse(ctx, d, join, &s))
	ws, err := List(ctx, d)
	check(t, err)
	if len(ws) != 10 || ws[0].State != "open" || len(ws[0].Triggers) != 2 || ws[0].Deadline != db.TS(join.Add(90*time.Minute)) {
		t.Fatalf("join during grace: %+v", ws[0])
	}
}

func TestExpiryRequiresFinalTick(t *testing.T) {
	ctx := t.Context()
	for _, lifetime := range []time.Duration{91 * time.Minute, 4 * time.Hour} {
		d := testutil.DB(t)
		s := impulse(start)
		check(t, Impulse(ctx, d, start, &s))
		check(t, Tick(ctx, d, start.Add(time.Minute), s.Instrument, confirmation()))
		now := start.Add(lifetime)
		if lifetime == 4*time.Hour {
			check(t, Tick(ctx, d, now.Add(-time.Minute), s.Instrument, nil))
		}
		s = impulse(now)
		if err := Impulse(ctx, d, now, &s); err != ErrTickRequired {
			t.Fatalf("want final tick request, got %v", err)
		}
		check(t, Tick(ctx, d, now, s.Instrument, []indicator.Candle{bar(now)}))
		check(t, Impulse(ctx, d, now, &s))
		ws, err := List(ctx, d)
		check(t, err)
		rows, err := Audit(ctx, d, 1)
		check(t, err)
		if len(ws) != 2 || ws[0].State != "discarded" || ws[0].Outcome != "lifetime" || ws[1].OpenedAt != db.TS(now) || len(rows) != 2 || rows[1].Candle != bar(now) {
			t.Fatalf("final tick: %+v, %+v", ws, rows)
		}
	}
}

// The replay has a sent M1 sell flip at 06:01 that the 06:08 bar judges. A muted pair stores the same flips unsent.
func TestMutedFlipChangesTheWatchLikeASentOne(t *testing.T) {
	run := func(verdict string, notified int, mutedPairs string) ([]Watch, [][]Entry, map[string]alert.Event) {
		t.Helper()
		d := testutil.DB(t)
		liveWTI(t, d, "go")
		configure(t, d, "go", map[string]any{"mutedPairs": mutedPairs})
		_, err := d.Exec(`UPDATE signals SET verdict=?, notified=? WHERE granularity='M1' AND kind='supertrend-flip' AND notified=1`, verdict, notified)
		check(t, err)
		runHooks(t, d, windowStart, windowEnd)
		ws, audits := stored(t, d)
		return ws, audits, queued(t, d)
	}
	ws, audits, events := run("alert", 1, "")
	if ev := events[reversalID]; !strings.Contains(ev.Message, "M1 sell flip of 06:01 UTC invalidated") {
		t.Fatalf("the sent flip changes no decision, so this test proves nothing: %+v", events)
	}
	for _, verdict := range []string{"alert", "unfiltered"} {
		if w, a, e := run(verdict, 0, wti+"|M1"); !reflect.DeepEqual(w, ws) || !reflect.DeepEqual(a, audits) || !reflect.DeepEqual(e, events) {
			t.Errorf("muted, %s:\n%+v\n%+v\n%+v\nwant:\n%+v\n%+v\n%+v", verdict, w, a, e, ws, audits, events)
		}
	}
	for _, verdict := range []string{"suppress", "muted", "duplicate"} {
		if _, a, _ := run(verdict, 0, ""); reflect.DeepEqual(a, audits) {
			t.Errorf("an unsent flip with the verdict %s counts", verdict)
		}
	}
}

func TestUTCBudget(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "watch.db")
	d := reopen(t, path)
	now := start.Add(13*time.Hour + 53*time.Minute).In(time.FixedZone("east", 3600))
	s := impulse(now)
	for i := range 10 {
		s.Instrument = fmt.Sprintf("SYM%d", i)
		check(t, Impulse(ctx, d, now, &s))
	}
	check(t, d.Close())
	d = reopen(t, path)
	s.Time = s.Time.Add(-time.Minute)
	check(t, Impulse(ctx, d, now, &s))
	s.Instrument = "EXTRA"
	check(t, Impulse(ctx, d, now, &s))
	var count int
	check(t, d.QueryRow("SELECT count(*) FROM watch_triggers WHERE watch_id IS NULL").Scan(&count))
	if count != 1 {
		t.Fatalf("over budget: %d", count)
	}
	now = now.Add(time.Minute)
	check(t, Impulse(ctx, d, now, &s))
	s.Time = now.Add(-time.Minute)
	check(t, Impulse(ctx, d, now, &s))
	ws, err := List(ctx, d)
	check(t, err)
	if len(ws) != 11 || len(ws[9].Triggers) != 2 || len(ws[10].Triggers) != 1 || ws[10].OpenedAt != db.TS(now) {
		t.Fatalf("rollover: %+v", ws)
	}
}
