package watch

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const wti = "WTICO/USD"

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	check(t, err)
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	check(t, err)
	return rows[1:]
}

func number(t *testing.T, s string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(s, 64)
	check(t, err)
	return v
}

func barTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, s)
	check(t, err)
	return at
}

// wtiBars are the 682 WTICO/USD M1 bars from 2026-09-30T19:00Z through 2026-10-01T07:28Z, unchanged from the candle
// export wtico-usd-m1-m5-2026-10-01.csv (sha256 d04c0f00a0b13160f20e5fe9bc34a1e060e42f723d8ff24b92bfd72e6dfe3ecf).
// The export has gaps, which stay open: no bar between 20:58Z and 22:00Z (daily break) and no bar on 2026-09-30 at
// 22:21, 22:55, 23:27, 23:29, 23:39 and 23:52.
func wtiBars(t *testing.T) []indicator.Candle {
	t.Helper()
	var bars []indicator.Candle
	for _, r := range readCSV(t, "testdata/wti-2026-10-01-m1.csv") {
		bars = append(bars, indicator.Candle{Time: r[2], Open: number(t, r[3]), High: number(t, r[4]),
			Low: number(t, r[5]), Close: number(t, r[6]), Volume: number(t, r[7])})
	}
	return bars
}

// wtiSignals are the stored M1 flips and M1 and M5 impulses from 05:38 through 07:05, unchanged from the signal export.
func wtiSignals(t *testing.T) []alert.Signal {
	t.Helper()
	var out []alert.Signal
	for _, r := range readCSV(t, "testdata/wti-2026-10-01-signals.csv") {
		price, notified := number(t, r[5]), 0
		if r[9] == "1" {
			notified = 1
		}
		out = append(out, alert.Signal{Instrument: r[0], Granularity: r[1], Time: barTime(t, r[2]), Kind: r[3], Signal: r[4],
			Price: &price, Notified: notified})
	}
	return out
}

func storeSignal(t *testing.T, d *sql.DB, s alert.Signal) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO signals(instrument,granularity,time,kind,signal,price,notified) VALUES(?,?,?,?,?,?,?)`,
		s.Instrument, s.Granularity, db.TS(s.Time), s.Kind, s.Signal, s.Price, s.Notified)
	check(t, err)
}

// replayWTI plays the bars that close after from and at or before to, one tick per bar. The signals of a close are
// stored before its tick, and its impulses follow the tick.
func replayWTI(t *testing.T, d *sql.DB, bars []indicator.Candle, signals []alert.Signal, from, to time.Time) {
	t.Helper()
	for i, b := range bars {
		now := barTime(t, b.Time).Add(time.Minute)
		if !now.After(from) || now.After(to) {
			continue
		}
		var arrived []alert.Signal
		for _, s := range signals {
			duration, err := domain.GranularityDuration(s.Granularity)
			check(t, err)
			if s.Time.Add(duration).Equal(now) {
				storeSignal(t, d, s)
				arrived = append(arrived, s)
			}
		}
		check(t, Tick(t.Context(), d, now, wti, bars[:i+1]))
		for _, s := range arrived {
			check(t, Impulse(t.Context(), d, now, &s))
		}
	}
}

func clock(hour, minute int) time.Time { return time.Date(2026, 10, 1, hour, minute, 0, 0, time.UTC) }

var windowStart, windowEnd = clock(5, 38), clock(7, 29)

// stored returns every watch and its rows.
func stored(t *testing.T, d *sql.DB) ([]Watch, [][]Entry) {
	t.Helper()
	ws, err := List(t.Context(), d)
	check(t, err)
	var audits [][]Entry
	for _, w := range ws {
		rows, err := Audit(t.Context(), d, w.ID)
		check(t, err)
		audits = append(audits, rows)
	}
	return ws, audits
}

func TestWTIFixtureMatchesTheEngine(t *testing.T) {
	bars := wtiBars(t)
	var flips, impulses []string
	for i, b := range bars {
		at := barTime(t, b.Time)
		if at.Before(windowStart) || i+1 < marketdata.SignalWindow {
			continue
		}
		window := bars[i+1-marketdata.SignalWindow : i+1]
		st, err := indicator.Supertrend(window, 10, 3)
		check(t, err)
		if found := indicator.Flips(window, st); len(found) > 0 && found[len(found)-1].Index == len(window)-1 {
			flips = append(flips, at.Format("15:04 ")+found[len(found)-1].Signal)
		}
	}
	// The engine defaults: two bars of twice the mean volume of 20 bars, then a cooldown of 10 bars.
	for _, hit := range indicator.Impulses(bars, 2, 20, 10) {
		if at := barTime(t, hit.Time); !at.Before(windowStart) {
			impulses = append(impulses, at.Format("15:04 ")+hit.Direction)
		}
	}
	if want := []string{"05:38 buy", "06:01 sell", "06:03 buy"}; !slices.Equal(flips, want) {
		t.Errorf("flips %v, want %v", flips, want)
	}
	if want := []string{"05:39 up", "06:01 down", "07:01 up"}; !slices.Equal(impulses, want) {
		t.Errorf("impulses %v, want %v", impulses, want)
	}
}

func TestWTIReplay(t *testing.T) {
	d := testutil.DB(t)
	replayWTI(t, d, wtiBars(t), wtiSignals(t), windowStart, windowEnd)
	ws, audits := stored(t, d)

	var got, messages []string
	invalidated := 0
	for i, w := range ws {
		var triggers []string
		for _, tr := range w.Triggers {
			triggers = append(triggers, tr.Granularity+" "+tr.BarTime[11:16]+" "+tr.Signal)
		}
		got = append(got, fmt.Sprintf("%s [%s] %s/%s", w.OpenedAt[11:16], strings.Join(triggers, ", "), w.State, w.Outcome))
		updates, conclusions := 0, 0
		for _, e := range audits[i] {
			in := e.Inputs
			if in.Line == nil || in.Supertrend == nil || in.Trend == nil || in.ATR == nil || in.VolumeRatio == nil || in.RSI == nil ||
				in.Extreme == nil || in.ImpulseOpen == nil {
				t.Errorf("%s %s has a missing input: %+v", e.Time, e.Decision, in)
			}
			switch e.Decision {
			case "confirmed", "pullback":
				updates++
			case "reversal", "exhausted":
				conclusions++
				if e.Decision == "reversal" && in.Judged.Granularity == "M1" && in.Judged.BarTime.Equal(clock(6, 1)) && in.Judged.Signal == "sell" {
					invalidated++
				}
			}
			if m := Message(w, e); m != "" {
				messages = append(messages, e.Time[11:16]+" "+m)
			}
		}
		if updates > 3 || conclusions > 1 {
			t.Errorf("watch %d: %d updates, %d conclusions", w.ID, updates, conclusions)
		}
	}
	if want := []string{
		"05:40 [M1 05:39 buy, M5 05:40 buy, M1 06:01 sell] concluded/reversal",
		"07:02 [M1 07:01 buy] discarded/retraced",
		"07:10 [M5 07:05 buy] open/",
	}; !slices.Equal(got, want) {
		t.Errorf("watches:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if invalidated != 1 {
		t.Errorf("%d reversal rows name the 06:01 sell, want 1", invalidated)
	}
	if want := []string{
		"05:40 WTICO/USD UP confirmed @ 91.68: 20-bar high on 2.5x volume",
		"05:42 WTICO/USD UP confirmed @ 91.648: 20-bar high on 1.7x volume",
		"06:08 WTICO/USD UP again @ 92.182: M1 sell flip of 06:01 UTC invalidated, 0.38 ATR beyond 92.14588",
		"07:14 WTICO/USD UP confirmed @ 94.056: 20-bar high on 1.5x volume",
		"07:19 WTICO/USD UP confirmed @ 94.339: 20-bar high on 1.6x volume",
	}; !slices.Equal(messages, want) {
		t.Errorf("messages:\n%s\nwant:\n%s", strings.Join(messages, "\n"), strings.Join(want, "\n"))
	}
	// The sent sell flip is judged from its own bar on.
	flip := Alert{"M1", clock(6, 1), "supertrend-flip", "sell"}
	if i := slices.IndexFunc(audits[0], func(e Entry) bool { return barTime(t, e.Time).Equal(flip.BarTime) }); i < 0 || audits[0][i].Inputs.Judged != flip {
		t.Errorf("the 06:01 row (index %d) does not judge the 06:01 sell flip", i)
	}
}

func TestWTIReplayQueuesOneMessagePerDecisionWithAText(t *testing.T) {
	bars, signals := wtiBars(t), wtiSignals(t)
	run := func(owner string, pushover, gate bool) ([][]Entry, map[string]string, map[string]alert.Event) {
		t.Helper()
		d := testutil.DB(t)
		configure(t, d, owner, map[string]any{"PUSHOVER_ENABLED": pushover, "noTradeGateEnabled": gate, "consoleUrl": "https://console.example/"})
		replayWTI(t, d, bars, signals, windowStart, windowEnd)
		ws, audits := stored(t, d)
		texts := map[string]string{} // by alert id
		for i, w := range ws {
			for _, e := range audits[i] {
				if m := Message(w, e); m != "" {
					texts[fmt.Sprintf("%s|M1|%s|watch-%d", wti, barTime(t, e.Time).Format(time.RFC3339), w.ID)] = m
				}
			}
		}
		return audits, texts, queued(t, d)
	}

	open, texts, events := run("go", true, false)
	if len(texts) != 5 || len(events) != len(texts) {
		t.Fatalf("%d texts, %d messages", len(texts), len(events))
	}
	for id, text := range texts {
		if events[id].Message != text {
			t.Errorf("%s: %+v, want %q", id, events[id], text)
		}
	}
	if want := (alert.Event{Kind: "watch-1", Instrument: wti, Timeframe: "M1", BarTime: clock(6, 8),
		Message:  "WTICO/USD UP again @ 92.182: M1 sell flip of 06:01 UTC invalidated, 0.38 ATR beyond 92.14588",
		DeepLink: "https://console.example/instruments/wtico-usd?granularity=M1&t=2026-10-01T06%3A08%3A00Z"}); events[reversalID] != want {
		t.Errorf("reversal %+v, want %+v", events[reversalID], want)
	}

	gated, _, events := run("go", true, true)
	var muted []string
	for _, audit := range gated {
		for i := range audit {
			if in := &audit[i].Inputs; in.Muted != "" {
				muted = append(muted, audit[i].Time[11:16]+" "+in.Muted)
				in.Muted = ""
			}
		}
	}
	if !slices.Equal(muted, []string{"05:40 thin hour", "05:42 thin hour"}) || !reflect.DeepEqual(gated, open) {
		t.Errorf("the gate mutes %q, decisions:\n%+v\nwant:\n%+v", muted, gated, open)
	}
	if _, ok := events[reversalID]; !ok || len(events) != 3 {
		t.Errorf("messages with the gate on: %+v", events)
	}

	for _, tc := range []struct {
		owner    string
		pushover bool
	}{{"go", false}, {"node", true}} {
		if audits, _, events := run(tc.owner, tc.pushover, false); len(events) != 0 || !reflect.DeepEqual(audits, open) {
			t.Errorf("%+v: messages %+v", tc, events)
		}
	}
}

func TestListReturnsTheEventsOfTheNewestWatches(t *testing.T) {
	d := testutil.DB(t)
	configure(t, d, "go", map[string]any{"PUSHOVER_ENABLED": true, "noTradeGateEnabled": true})
	replayWTI(t, d, wtiBars(t), wtiSignals(t), windowStart, windowEnd)
	for bar, status := range map[string]string{"06:08": "sent", "07:14": "failed"} {
		r, err := d.Exec(`UPDATE alert_deliveries SET status=? WHERE alert_id LIKE ?`, status, "%T"+bar+":00Z|%")
		check(t, err)
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("%s: %d delivery rows, %v", bar, n, err)
		}
	}
	ws, audits := stored(t, d)
	var got []string
	for i, w := range ws {
		var entries []Entry
		for _, e := range w.Events {
			got = append(got, fmt.Sprintf("%d %s %s %q %q", w.ID, e.Time[11:16], e.Decision, e.Delivery, e.Inputs.Muted))
			entries = append(entries, e.Entry)
			if e.Text != Message(w, e.Entry) || (e.Text == "") != (e.Decision == "retraced") {
				t.Errorf("%s: text %q", e.Time, e.Text)
			}
		}
		want := slices.DeleteFunc(slices.Clone(audits[i]), func(e Entry) bool { return e.Decision == "observe" })
		if !reflect.DeepEqual(entries, want) {
			t.Errorf("events of watch %d:\n%+v\nwant:\n%+v", w.ID, entries, want)
		}
	}
	if want := []string{
		`1 05:40 confirmed "" "thin hour"`,
		`1 05:42 confirmed "" "thin hour"`,
		`1 06:08 reversal "sent" ""`,
		`2 07:03 retraced "" ""`,
		`3 07:14 confirmed "failed" ""`,
		`3 07:19 confirmed "pending" ""`,
	}; !slices.Equal(got, want) {
		t.Errorf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Each impulse of another instrument on a later day opens one more watch.
	open := func(n int) {
		at := windowEnd.AddDate(0, 0, n)
		check(t, Impulse(t.Context(), d, at, &alert.Signal{Kind: "volume-impulse", Instrument: fmt.Sprintf("W%d/USD", n), Granularity: "M1", Signal: "buy", Time: at.Add(-time.Minute)}))
	}
	for n := 1; n <= 17; n++ {
		open(n)
	}
	if ws, err := List(t.Context(), d); err != nil || len(ws) != 20 || ws[0].ID != 1 || len(ws[0].Events) != 3 {
		t.Fatalf("20 watches: %d, %v", len(ws), err)
	}
	open(18)
	if ws, err := List(t.Context(), d); err != nil || len(ws) != 20 || ws[0].ID != 2 || len(ws[0].Events) != 1 || ws[19].ID != 21 {
		t.Fatalf("21 watches: %d, %v", len(ws), err)
	}
}

func TestSpreadMutesAMessage(t *testing.T) {
	d := testutil.DB(t)
	storeWTI(t, d)
	configure(t, d, "go", map[string]any{"PUSHOVER_ENABLED": true})
	_, err := d.Exec(`INSERT INTO candle_spreads VALUES (?, 'M1', ?, 1)`, wti, db.TS(clock(6, 8)))
	check(t, err)
	check(t, Impulse(t.Context(), d, clock(5, 40), &wtiSignals(t)[1]))
	check(t, Tick(t.Context(), d, windowEnd, wti, wtiBars(t)))
	_, audits := stored(t, d)
	if last := audits[0][len(audits[0])-1]; last.Decision != "reversal" || last.Inputs.Muted != "spread wide" || len(queued(t, d)) != 0 {
		t.Fatalf("%+v, messages %+v", last, queued(t, d))
	}
}

func TestWTIReplaySurvivesARestart(t *testing.T) {
	bars, signals := wtiBars(t), wtiSignals(t)
	whole := testutil.DB(t)
	replayWTI(t, whole, bars, signals, windowStart, windowEnd)
	ws, audits := stored(t, whole)

	path := filepath.Join(t.TempDir(), "watch.db")
	d := reopen(t, path)
	middle := clock(6, 5)
	replayWTI(t, d, bars, signals, windowStart, middle)
	check(t, d.Close())
	d = reopen(t, path)
	check(t, Tick(t.Context(), d, middle, wti, bars))
	replayWTI(t, d, bars, signals, middle, windowEnd)
	if gotWs, gotAudits := stored(t, d); !reflect.DeepEqual(gotWs, ws) || !reflect.DeepEqual(gotAudits, audits) {
		t.Fatalf("after a restart:\n%+v\n%+v\nwant:\n%+v\n%+v", gotWs, gotAudits, ws, audits)
	}
}

func TestWTIDecisionsDoNotDependOnLaterBarsOrOtherTriggers(t *testing.T) {
	bars, signals := wtiBars(t), wtiSignals(t)
	perBar := testutil.DB(t)
	replayWTI(t, perBar, bars, signals, windowStart, windowEnd)
	_, want := stored(t, perBar)

	t.Run("one tick over all bars", func(t *testing.T) {
		d := testutil.DB(t)
		for _, s := range signals {
			storeSignal(t, d, s)
		}
		check(t, Impulse(t.Context(), d, clock(5, 40), &signals[1]))
		check(t, Tick(t.Context(), d, windowEnd, wti, bars))
		if _, got := stored(t, d); len(got) != 1 || !reflect.DeepEqual(got[0], want[0]) {
			t.Fatalf("rows:\n%+v\nwant:\n%+v", got, want[0])
		}
	})
	t.Run("without the M5 impulse of the move", func(t *testing.T) {
		d := testutil.DB(t)
		m1 := slices.DeleteFunc(slices.Clone(signals), func(s alert.Signal) bool { return s.Granularity == "M5" })
		replayWTI(t, d, bars, m1, windowStart, windowEnd)
		if ws, got := stored(t, d); len(ws[0].Triggers) != 2 || !reflect.DeepEqual(got[0], want[0]) {
			t.Fatalf("triggers %+v, rows:\n%+v\nwant:\n%+v", ws[0].Triggers, got[0], want[0])
		}
	})
	t.Run("an unsent counter flip is not judged", func(t *testing.T) {
		d := testutil.DB(t)
		unsent := slices.Clone(signals)
		for i := range unsent {
			if unsent[i].Kind == "supertrend-flip" {
				unsent[i].Notified = 0
			}
		}
		replayWTI(t, d, bars, unsent, windowStart, windowEnd)
		_, got := stored(t, d)
		for _, e := range got[0] {
			if !e.Inputs.Judged.BarTime.Equal(clock(5, 39)) {
				t.Fatalf("%s judges %+v", e.Time, e.Inputs.Judged)
			}
		}
	})
	t.Run("with a sent flip in the watch direction", func(t *testing.T) {
		d := testutil.DB(t)
		sent := slices.Clone(signals)
		for i := range sent {
			if sent[i].Time.Equal(clock(6, 3)) {
				sent[i].Notified = 1
			}
		}
		replayWTI(t, d, bars, sent, windowStart, windowEnd)
		if _, got := stored(t, d); !reflect.DeepEqual(got, want) {
			t.Fatalf("rows:\n%+v\nwant:\n%+v", got, want)
		}
	})
}
