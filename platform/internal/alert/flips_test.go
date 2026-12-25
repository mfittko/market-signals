package alert

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var flipT0 = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)

func m5(i int) time.Time { return flipT0.Add(time.Duration(i) * 5 * time.Minute) }

// storeSeries stores M5 bars from..to (inclusive) of a series that falls 0.25 a bar and jumps 5 up at bar jump,
// which the supertrend reads as a buy flip on that bar. The steps are exact in binary, so the prices are too.
func storeSeries(t *testing.T, d *sql.DB, inst string, from, to, jump int) {
	t.Helper()
	var cs []marketdata.Candle
	price := 1000.0
	for i := 0; i <= to; i++ {
		open := price
		price -= 0.25
		if i == jump {
			price += 5.25
		}
		if i >= from {
			cs = append(cs, marketdata.Candle{Time: m5(i), Open: open, High: max(open, price) + 0.125, Low: min(open, price) - 0.125,
				Close: price, Volume: 1, Complete: true})
		}
	}
	if _, err := marketdata.Upsert(context.Background(), d, inst, "M5", cs); err != nil {
		t.Fatal(err)
	}
}

func setFlipSettings(t *testing.T, d *sql.DB, patch map[string]any) {
	t.Helper()
	for k, v := range patch {
		o := settings.FromAPI
		if strings.HasPrefix(k, "jobOwner.") {
			o = settings.FromOperator // only the operator route writes job owner flags
		}
		if _, _, err := settings.Write(context.Background(), d, o, map[string]any{k: v}, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// runFlips runs the hook for the M5 cycle that starts when bar i closes.
func runFlips(t *testing.T, d *sql.DB, i int) {
	t.Helper()
	start := m5(i + 1)
	c := scheduler.Cycle{Granularity: "M5", Minutes: 5, Bucket: scheduler.Bucket(start, 5), Start: start, End: start.Add(5 * time.Minute)}
	if err := FlipHook(d, slog.New(slog.NewTextHandler(io.Discard, nil)), nil).Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

// flipRows lists the stored rows of inst as "time signal price winRate verdict reason notified".
func flipRows(t *testing.T, d *sql.DB, inst string) []string {
	t.Helper()
	rows, err := RecentSignals(context.Background(), d, inst, "M5", 100)
	if err != nil {
		t.Fatal(err)
	}
	str := func(p *string) string {
		if p == nil {
			return "null"
		}
		return *p
	}
	num := func(p *float64) string {
		if p == nil {
			return "null"
		}
		return fmt.Sprint(*p)
	}
	var out []string
	for _, s := range rows {
		out = append(out, fmt.Sprintf("%s %s %s %s %s %s %s %d", s.Time.Format("01-02T15:04"), s.Kind, s.Signal, num(s.Price),
			num(s.WinRate), str(s.Verdict), str(s.Reason), s.Notified))
	}
	return out
}

func wantRows(t *testing.T, got []string, want ...string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows\n%q\nwant\n%q", got, want)
	}
}

// The series' last flip is the buy on the jump bar, and its window has a closed sell before it.
func TestFlipSeriesHasItsBuyFlipOnTheJumpBar(t *testing.T) {
	d := testutil.DB(t)
	storeSeries(t, d, "A/USD", 0, 499, 499)
	cs, err := marketdata.Recent(context.Background(), d, "A/USD", "M5", 500)
	if err != nil {
		t.Fatal(err)
	}
	bars, err := indicator.Supertrend(marketdata.IndicatorCandles(cs), 10, 3)
	if err != nil {
		t.Fatal(err)
	}
	flips := indicator.Flips(marketdata.IndicatorCandles(cs), bars)
	if last := flips[len(flips)-1]; last.Index != 499 || last.Signal != "buy" || len(flips) < 2 {
		t.Fatalf("flips %+v", flips)
	}
}

func TestFlipHookRecordsAFreshFlipOnce(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5,OLD/USD|M5"})
	storeSeries(t, d, "A/USD", 0, 499, 499)
	storeSeries(t, d, "OLD/USD", 0, 499, 497) // two bars back: older than freshBars 1
	runFlips(t, d, 499)
	want := "01-06T17:35 supertrend-flip buy 880.25 100 null null 0"
	wantRows(t, flipRows(t, d, "A/USD"), want)
	wantRows(t, flipRows(t, d, "OLD/USD"))

	// the next cycle sees the flip one bar back, still fresh, and writes nothing new
	storeSeries(t, d, "A/USD", 500, 500, 499)
	runFlips(t, d, 500)
	wantRows(t, flipRows(t, d, "A/USD"), want)

	// freshBars from the settings: 2 makes the older flip fresh
	setFlipSettings(t, d, map[string]any{"freshBars": 2.0})
	runFlips(t, d, 499)
	wantRows(t, flipRows(t, d, "OLD/USD"), "01-06T17:25 supertrend-flip buy 880.75 100 null null 0")
}

func TestFlipHookStopsAtCycleCutoff(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5"})
	storeSeries(t, d, "A/USD", 0, 500, 500)
	runFlips(t, d, 499)
	wantRows(t, flipRows(t, d, "A/USD"))
	runFlips(t, d, 500)
	wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:40 supertrend-flip buy 880 100 null null 0")
}

func TestFlipHookRechecksOwnerBetweenPairs(t *testing.T) {
	for name, change := range map[string]string{
		"node":  `UPDATE settings SET value = '"node"' WHERE key = 'jobOwner.alerts'`,
		"unset": `DELETE FROM settings WHERE key = 'jobOwner.alerts'`,
	} {
		t.Run(name, func(t *testing.T) {
			d := testutil.DB(t)
			setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5,B/USD|M5"})
			storeSeries(t, d, "A/USD", 0, 499, 499)
			storeSeries(t, d, "B/USD", 0, 499, 499)
			if _, err := d.Exec(`CREATE TRIGGER switch_owner AFTER INSERT ON signals BEGIN ` + change + `; END`); err != nil {
				t.Fatal(err)
			}
			runFlips(t, d, 499)
			wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:35 supertrend-flip buy 880.25 100 null null 0")
			wantRows(t, flipRows(t, d, "B/USD"))
		})
	}
}

func TestFlipHookLogsOnlyCommittedInserts(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5"})
	storeSeries(t, d, "A/USD", 0, 499, 499)
	if _, err := d.Exec(`INSERT INTO signals (instrument, granularity, time, kind, signal, price)
		VALUES ('A/USD', 'M5', $1, 'supertrend-flip', 'buy', 1)`, db.TS(m5(498))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TRIGGER fail_mark BEFORE UPDATE ON signals BEGIN SELECT RAISE(ABORT, 'mark failed'); END`); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	h := FlipHook(d, slog.New(slog.NewTextHandler(&logs, nil)), nil)
	c := scheduler.Cycle{Granularity: "M5", Start: m5(500)}
	if err := h.Run(t.Context(), c); err == nil || !strings.Contains(err.Error(), "mark failed") || strings.Contains(logs.String(), "flip recorded") {
		t.Fatalf("rollback: err %v, logs %q", err, logs.String())
	}
	if _, err := d.Exec("DROP TRIGGER fail_mark"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.Run(t.Context(), c); err != nil || strings.Count(logs.String(), "flip recorded") != 1 {
			t.Fatalf("commit and replay: err %v, logs %q", err, logs.String())
		}
	}
}

func TestFlipHookRunsTheNextPairAfterAnError(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5,B/USD|M5"})
	storeSeries(t, d, "A/USD", 0, 499, 499)
	storeSeries(t, d, "B/USD", 0, 499, 499)
	if _, err := d.Exec(`CREATE TRIGGER fail_a BEFORE INSERT ON signals WHEN NEW.instrument='A/USD'
		BEGIN SELECT RAISE(ABORT, 'insert failed'); END`); err != nil {
		t.Fatal(err)
	}
	err := FlipHook(d, slog.New(slog.NewTextHandler(io.Discard, nil)), nil).Run(t.Context(), scheduler.Cycle{Granularity: "M5", Start: m5(500)})
	if err == nil || !strings.Contains(err.Error(), "A/USD|M5: ") || !strings.Contains(err.Error(), "insert failed") || strings.Contains(err.Error(), "B/USD") {
		t.Fatalf("err %v, want the failure of A/USD|M5 only", err)
	}
	wantRows(t, flipRows(t, d, "A/USD"))
	wantRows(t, flipRows(t, d, "B/USD"), "01-06T17:35 supertrend-flip buy 880.25 100 null null 0")
}

// The context ends while the first pair is judged.
func TestFlipHookStartsNoPairAfterTheContextEnds(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5,B/USD|M5,C/USD|M5"})
	for _, inst := range []string{"A/USD", "B/USD", "C/USD"} {
		storeSeries(t, d, inst, 0, 499, 499)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var judged []string
	judge := func(_ context.Context, inst, _ string, _ []marketdata.Candle) (FlipDecision, error) {
		judged = append(judged, inst)
		cancel()
		return FlipDecision{}, nil
	}
	err := FlipHook(d, slog.New(slog.NewTextHandler(io.Discard, nil)), &Notify{Judge: judge, Location: time.UTC}).
		Run(ctx, scheduler.Cycle{Granularity: "M5", Start: m5(500)})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "B/USD|M5: ") || strings.Contains(err.Error(), "C/USD") {
		t.Fatalf("err %v, want a cancel that stops at B/USD|M5", err)
	}
	if fmt.Sprint(judged) != "[A/USD]" {
		t.Fatalf("judged %v, want A/USD only", judged)
	}
}

func TestFlipHookReturnsSettingsReadErrors(t *testing.T) {
	d := testutil.DB(t)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := FlipHook(d, slog.Default(), nil).Run(t.Context(), scheduler.Cycle{Granularity: "M1"}); err == nil {
		t.Fatal("settings read failure reported as a successful cycle")
	}
}

func TestFlipRunnerSeesConsecutiveM1BarsStoredAfterKeeperStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testutil.DB(t)
		setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M1", "freshBars": 0.0})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// At the keeper tick the newest stored bar is already two minutes old.
		var bars []marketdata.Candle
		for n := 500; n > 0; n-- {
			price := float64(1000 + n)
			at := time.Now().Add(-time.Duration(n+1) * time.Minute)
			bars = append(bars, marketdata.Candle{Time: at, Open: price + 1, High: price + 1, Low: price, Close: price, Complete: true})
		}
		if _, err := marketdata.Upsert(ctx, d, "A/USD", "M1", bars); err != nil {
			t.Fatal(err)
		}
		r := scheduler.Runner{DB: d, Hooks: []scheduler.Hook{FlipHook(d, slog.Default(), nil)}, Log: slog.Default()}
		go r.Run(ctx)
		for i, signal := range []string{"buy", "sell"} {
			// A later pair in the keeper's sequential sweep is stored 35 seconds into the minute.
			time.Sleep(35 * time.Second)
			at := time.Now().Truncate(time.Minute).Add(-time.Minute)
			price := []float64{1020, 980}[i]
			bar := marketdata.Candle{Time: at, Open: 1001, High: 1020, Low: 980, Close: price, Complete: true}
			if _, err := marketdata.Upsert(ctx, d, "A/USD", "M1", []marketdata.Candle{bar}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(25 * time.Second)
			synctest.Wait()
			got, err := RecentSignals(ctx, d, "A/USD", "M1", 2)
			if err != nil || len(got) != i+1 || got[0].Signal != signal || !got[0].Time.Equal(at) {
				t.Fatalf("want %s at %s, got %+v, err %v", signal, at, got, err)
			}
		}
	})
}

func TestFlipHookMarksARedetectionWithinThreeBars(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "NEAR/USD|M5,FAR/USD|M5,OTHER/USD|M5"})
	stored := func(inst string, bar int, signal string) {
		if _, err := d.Exec(`INSERT INTO signals (instrument, granularity, time, kind, signal, price) VALUES ($1, 'M5', $2, 'supertrend-flip', $3, 1)`,
			inst, db.TS(m5(bar)), signal); err != nil {
			t.Fatal(err)
		}
	}
	for _, inst := range []string{"NEAR/USD", "FAR/USD", "OTHER/USD"} {
		storeSeries(t, d, inst, 0, 499, 499)
	}
	stored("NEAR/USD", 496, "buy")
	stored("FAR/USD", 495, "buy")
	stored("OTHER/USD", 498, "sell") // another signal never matches
	runFlips(t, d, 499)
	runFlips(t, d, 499) // a re-run of the bucket: no second row, no second mark
	wantRows(t, flipRows(t, d, "NEAR/USD"),
		"01-06T17:35 supertrend-flip buy 880.25 100 duplicate re-detection of 2026-01-06T17:20:00.000000000Z 0",
		"01-06T17:20 supertrend-flip buy 1 null null null 0")
	wantRows(t, flipRows(t, d, "FAR/USD"),
		"01-06T17:35 supertrend-flip buy 880.25 100 null null 0",
		"01-06T17:15 supertrend-flip buy 1 null null null 0")
	wantRows(t, flipRows(t, d, "OTHER/USD"),
		"01-06T17:35 supertrend-flip buy 880.25 100 null null 0",
		"01-06T17:30 supertrend-flip sell 1 null null null 0")
}

// Run a keeper repair just before the hook begins its transaction, without timing a race.
type repairConnector struct {
	*sql.DB
	path   string
	repair func()
}

func (c repairConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return repairConn{conn, c.repair}, nil
}

type repairConn struct {
	driver.Conn
	repair func()
}

func (c repairConn) Begin() (driver.Tx, error) {
	c.repair()
	return c.Conn.Begin()
}

func TestFlipHookReadsRepairedEarlierBarBeforeDetection(t *testing.T) {
	const inst = "WTICO/USD"
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": inst + "|M5"})
	storeSeries(t, d, inst, 0, 500, 499)
	at := db.TS(m5(499))
	if _, err := d.Exec(`INSERT INTO candle_spreads VALUES (?, 'M5', ?, 1)`, inst, at); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := d.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	hookDB := sql.OpenDB(repairConnector{d, path, func() {
		// Remove the jump and replace its wide quote with a narrow one.
		if _, err := d.Exec(`UPDATE candles SET open=875, high=875.125, low=874.625, close=874.75 WHERE time>=?`, at); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO candle_spreads VALUES (?, 'M5', ?, 0.01)`, inst, at); err != nil {
			t.Fatal(err)
		}
	}})
	defer hookDB.Close()
	runFlips(t, hookDB, 500)
	wantRows(t, flipRows(t, d, inst))
}

func TestFlipHookSkipsAPairWithMissingBars(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "FEW/USD|M5,LATE/USD|M5,OK/USD|M5"})
	storeSeries(t, d, "FEW/USD", 2, 500, 499)  // 499 bars
	storeSeries(t, d, "LATE/USD", 0, 499, 499) // bar 500, which closes at the cycle start, is not stored
	storeSeries(t, d, "OK/USD", 0, 500, 499)
	runFlips(t, d, 500)
	wantRows(t, flipRows(t, d, "FEW/USD"))
	wantRows(t, flipRows(t, d, "LATE/USD"))
	wantRows(t, flipRows(t, d, "OK/USD"), "01-06T17:35 supertrend-flip buy 880.25 100 null null 0")
}

func TestFlipHookIdlesWhileNodeOwnsAlerts(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{"watchers": "A/USD|M5"})
	storeSeries(t, d, "A/USD", 0, 499, 499)
	runFlips(t, d, 499)
	wantRows(t, flipRows(t, d, "A/USD"))
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "node"})
	runFlips(t, d, 499)
	wantRows(t, flipRows(t, d, "A/USD"))
}

// A later step that fills the verdict owns the row; a re-run of the bucket leaves it alone.
func TestFlipHookRerunKeepsALaterVerdict(t *testing.T) {
	d := testutil.DB(t)
	setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": "A/USD|M5"})
	storeSeries(t, d, "A/USD", 0, 499, 499)
	runFlips(t, d, 499)
	if _, err := d.Exec(`UPDATE signals SET verdict = 'pass', reason = 'filter', notified = 1`); err != nil {
		t.Fatal(err)
	}
	runFlips(t, d, 499)
	wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:35 supertrend-flip buy 880.25 100 pass filter 1")
}

func TestMutedPairStoresItsFlipWithoutAMessage(t *testing.T) {
	const unsentFlip = "01-06T17:35 supertrend-flip buy 880.25 100 alert looks good 0"
	for _, c := range []struct {
		name  string
		value string // the stored JSON of mutedPairs, "" when it is absent
		muted bool
	}{
		{"the pair", `"B/USD|H1, A/USD | M5"`, true},
		{"the pair without a timeframe", `"A/USD"`, true},
		{"absent", "", false},
		{"empty", `""`, false},
		{"only separators", `" , |"`, false},
		{"a number", `5`, false},
		{"a list", `["A/USD|M5"]`, false},
		{"another timeframe and another instrument", `"A/USD|M1,B/USD|M5"`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := notifyStore(t)
			spike(t, d, 499)
			if c.value != "" {
				mustExec(t, d, `INSERT INTO settings (key, value, revision) SELECT 'mutedPairs', ?, max(revision) FROM settings_revisions`, c.value)
			}
			if err := runNotify(t.Context(), d, discard, &notifyJudge{}, 499); err != nil {
				t.Fatal(err)
			}
			wantRows(t, snapshots(t, d), flipSnapshot)
			if c.muted {
				wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:35 volume-impulse buy 880.25 null null recorded (notify off) 0", unsentFlip)
				wantRows(t, outbox(t, d))
				return
			}
			wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:35 volume-impulse buy 880.25 null null flip alert already sent 0", sentFlip)
			wantRows(t, outbox(t, d), flipID+" pushover pending 0")
		})
	}
}

// The judge can take seconds. The settings of the commit decide, so a mute during that time stops the message.
func TestMuteDuringTheJudgeStopsTheFlipMessage(t *testing.T) {
	d := notifyStore(t)
	j := &notifyJudge{before: func(ctx context.Context, _ int) error {
		_, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"mutedPairs": "A/USD|M5"}, nil)
		return err
	}}
	if err := runNotify(t.Context(), d, discard, j, 499); err != nil {
		t.Fatal(err)
	}
	wantRows(t, flipRows(t, d, "A/USD"), "01-06T17:35 supertrend-flip buy 880.25 100 alert looks good 0")
	wantRows(t, outbox(t, d))
}
