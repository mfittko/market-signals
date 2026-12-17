package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// The rehearsal's A/USD M5 bars. The price falls, jumps up at nodeFlip, drops at goFlip and jumps up at nextFlip.
// Bars nodeFlip and nodeImpulse carry ten times the volume: a buy impulse that closes at nodeImpulse.
const (
	nodeFlip    = 504
	nodeImpulse = 505 // the last bar Node handles before its stop
	goFlip      = 506 // closes after the stop
	nextFlip    = 512 // closes after the rollback
	lastBar     = 514
)

func handoverBars() []marketdata.Candle {
	var cs []marketdata.Candle
	price, step := 1000.0, -0.25
	for i := range lastBar + 1 {
		open := price
		switch i {
		case nodeFlip:
			price, step = price+5, 0.25
		case goFlip:
			price, step = price-15, -0.25
		case nextFlip:
			price, step = price+25, 0.25
		}
		price += step
		volume := 1.0
		if i == nodeFlip || i == nodeImpulse {
			volume = 10
		}
		cs = append(cs, marketdata.Candle{Time: m5(i), Open: open, High: max(open, price) + 0.125, Low: min(open, price) - 0.125,
			Close: price, Volume: volume, Complete: true})
	}
	return cs
}

// nodeEngine runs the engine's own alert code on its own store in dir, with the filter off and a fake notifier.
type nodeEngine struct {
	dir, script string
	delivered   []string // alert ids in delivery order
}

func newNodeEngine(t *testing.T, bars []marketdata.Candle) *nodeEngine {
	t.Helper()
	dir := t.TempDir()
	script, err := filepath.Abs("testdata/handover.mjs")
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, c := range bars {
		rows = append(rows, map[string]any{"time": c.Time.Format(marketdata.EngineTime), "open": c.Open, "high": c.High, "low": c.Low,
			"close": c.Close, "volume": c.Volume})
	}
	notifier := filepath.Join(dir, "notify.sh")
	// The sixth argument is the alert's deep link.
	if err := os.WriteFile(notifier, []byte("#!/bin/sh\necho \"$6\" >> \"$0.log\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"bars.json": rows, "settings.json": map[string]any{
		"provider": "none", "freshBars": 1, "consoleUrl": "https://desk.example", "notifierBin": notifier}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &nodeEngine{dir: dir, script: script}
}

// cycles runs the engine's cycle of each bar from..to and collects what reached the notifier.
func (n *nodeEngine) cycles(t *testing.T, from, to int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", n.script, strconv.Itoa(from), strconv.Itoa(to))
	cmd.Dir = n.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Node alert cycles need node:sqlite: %v %s", err, out)
	}
	log, err := os.ReadFile(filepath.Join(n.dir, "notify.sh.log"))
	if err != nil {
		t.Fatal(err)
	}
	n.delivered = nil
	for link := range strings.Lines(string(log)) {
		u, err := url.Parse(strings.TrimSpace(link))
		if err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, u.Query().Get("t"))
		if err != nil {
			t.Fatal(err)
		}
		kind := u.Query().Get("kind")
		if kind == "" {
			kind = "supertrend-flip"
		}
		n.delivered = append(n.delivered, Event{Kind: kind, Instrument: "A/USD", Timeframe: "M5", BarTime: at}.ID())
	}
}

// The owner's handover and rollback order on synthetic bars, with one store per stack. Each stack's deliveries are
// compared in full, so a lost, repeated or unexpected alert of either stack fails the test.
func TestAlertHandoverKeepsOneSender(t *testing.T) {
	flip := func(bar int) string {
		return Event{Kind: "supertrend-flip", Instrument: "A/USD", Timeframe: "M5", BarTime: m5(bar)}.ID()
	}
	impulse := Event{Kind: "volume-impulse", Instrument: "A/USD", Timeframe: "M5", BarTime: m5(nodeImpulse)}.ID()
	for _, c := range []struct {
		name             string
		noImport         bool
		first            int           // the newest closed bar at the first cycle after the api start
		offset           time.Duration // of that cycle from the bar's close
		back             int           // the newest closed bar when Node returns
		nodeSent, goSent []string
	}{
		{name: "restart before the next close", first: nodeImpulse, offset: 170 * time.Second, back: goFlip + 3,
			nodeSent: []string{flip(nodeFlip), impulse, flip(nextFlip)}, goSent: []string{flip(goFlip)}},
		{name: "a flip closes before the restart", first: goFlip, offset: 110 * time.Second, back: goFlip + 3,
			nodeSent: []string{flip(nodeFlip), impulse, flip(nextFlip)}, goSent: []string{flip(goFlip)}},
		{name: "control: no import repeats the Node alerts", noImport: true, first: nodeImpulse, offset: 170 * time.Second, back: goFlip + 3,
			nodeSent: []string{flip(nodeFlip), impulse, flip(nextFlip)}, goSent: []string{flip(nodeFlip), impulse, flip(goFlip)}},
		{name: "control: Node returns while the Go flip is fresh", first: nodeImpulse, offset: 170 * time.Second, back: goFlip + 1,
			nodeSent: []string{flip(nodeFlip), impulse, flip(goFlip), flip(nextFlip)}, goSent: []string{flip(goFlip)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bars := handoverBars()
			node := newNodeEngine(t, bars)
			d := testutil.DB(t)
			setFlipSettings(t, d, map[string]any{"watchers": "A/USD|M5", "freshBars": 1.0, "consoleUrl": "https://desk.example"})
			enablePushover(t, d, true)
			clk := &clock{}
			phone := &fakeAdapter{clk: clk}
			judge := &notifyJudge{}
			// tick stores the bars through bar, as the keeper does, then runs the cycle and the dispatcher.
			tick := func(bar int, offset time.Duration) {
				t.Helper()
				if _, err := marketdata.Upsert(t.Context(), d, "A/USD", "M5", bars[:bar+1]); err != nil {
					t.Fatal(err)
				}
				clk.t = m5(bar + 1).Add(offset)
				r := &scheduler.Runner{DB: d, Hooks: []scheduler.Hook{notifyHook(d, discard, judge)}, Log: discard, Now: clk.now}
				if err := r.Tick(t.Context(), clk.now()); err != nil {
					t.Fatal(err)
				}
				r.Wait()
				// Enqueue makes rows due at the wall clock, which is past the synthetic bars.
				mustExec(t, d, `UPDATE alert_deliveries SET next_attempt_at = ? WHERE status = 'pending'`, db.TS(clk.now()))
				if err := (&Dispatcher{DB: d, Adapters: []Adapter{phone}, Log: discard, Now: clk.now}).Tick(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			const inPhase = 110 * time.Second // the cycle of an M5 bar runs 50 s into the second minute after its close

			// Node owns alerts. The api stops after the cycle of bar 503, and the engine after the cycle of its last bar.
			tick(nodeFlip-1, inPhase)
			node.cycles(t, nodeFlip-1, nodeImpulse)
			if want := c.nodeSent[:2]; !slices.Equal(node.delivered, want) {
				t.Fatalf("Node delivered %q before the stop, want %q", node.delivered, want)
			}

			for _, dry := range []bool{true, false} {
				if c.noImport {
					break
				}
				r, err := legacy.Run(t.Context(), d, legacy.Options{SQLitePath: filepath.Join(node.dir, "node.db"),
					SettingsPath: filepath.Join(node.dir, "settings.json"), DryRun: dry})
				if err != nil {
					t.Fatal(err)
				}
				if !r.OK() || r.Committed == dry || r.Tables["signals"] != (legacy.TableReport{Source: 2, Inserted: 2, Destination: 2}) {
					t.Fatalf("import (dry=%t): %+v", dry, r)
				}
			}

			// The api starts with Go as the owner and keeps it until Node returns.
			setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go"})
			tick(c.first, c.offset)
			for bar := c.first + 1; bar <= c.back; bar++ {
				tick(bar, inPhase)
			}
			setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "node"})
			node.cycles(t, c.back, lastBar)
			for bar := c.back + 1; bar <= lastBar; bar++ {
				tick(bar, inPhase)
			}

			if !slices.Equal(node.delivered, c.nodeSent) {
				t.Errorf("Node delivered %q, want %q", node.delivered, c.nodeSent)
			}
			calls, ids := phone.sent()
			if !slices.Equal(ids, c.goSent) {
				t.Errorf("Go delivered %q, want %q", ids, c.goSent)
			}
			for i, id := range ids {
				at, err := time.Parse(time.RFC3339, strings.Split(id, "|")[2])
				if err != nil {
					t.Fatal(err)
				}
				if age := calls[i].Sub(at); age > 15*time.Minute {
					t.Errorf("%s sent %s after its bar opened, want at most 3 bars", id, age)
				}
			}
		})
	}
}

// Measures how long after its close an M1 flip is stored by the running cycle loop on a fake clock. READY is stored
// 5 s after each close and LAST 35 s after, as the last pair of a sweep. SLOW misses the first tick by 5 s.
func TestFlipRecordDelayAtTheCycleOffset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testutil.DB(t)
		setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "freshBars": 1.0,
			"watchers": "READY/USD|M1,LAST/USD|M1,SLOW/USD|M1"})
		start := time.Now() // a whole minute: the close of bar 0
		store := func(inst string, bar int, price float64) {
			t.Helper()
			if _, err := marketdata.Upsert(t.Context(), d, inst, "M1", []marketdata.Candle{{Time: start.Add(time.Duration(bar-1) * time.Minute),
				Open: 1001, High: 1020, Low: 980, Close: price, Complete: true}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, inst := range []string{"READY/USD", "LAST/USD", "SLOW/USD"} {
			var history []marketdata.Candle // 500 falling bars before bar 0
			for n := 500; n > 0; n-- {
				price := float64(1000 + n)
				history = append(history, marketdata.Candle{Time: start.Add(-time.Duration(n+1) * time.Minute), Open: price + 1, High: price + 1,
					Low: price, Close: price, Complete: true})
			}
			if _, err := marketdata.Upsert(t.Context(), d, inst, "M1", history); err != nil {
				t.Fatal(err)
			}
		}

		var got []string
		seen := map[string]bool{}
		measure := scheduler.Hook{Name: "measure", Run: func(ctx context.Context, _ scheduler.Cycle) error {
			for _, inst := range []string{"READY/USD", "LAST/USD", "SLOW/USD"} {
				rows, err := RecentSignals(ctx, d, inst, "M1", 10)
				if err != nil {
					return err
				}
				for _, s := range slices.Backward(rows) {
					closed := s.Time.Add(time.Minute)
					key := fmt.Sprintf("%s bar %d %s", inst, int(closed.Sub(start)/time.Minute), s.Signal)
					if !seen[key] {
						seen[key] = true
						got = append(got, key+" "+time.Since(closed).String())
					}
				}
			}
			return nil
		}}
		ctx, cancel := context.WithCancel(t.Context())
		r := &scheduler.Runner{DB: d, Hooks: []scheduler.Hook{notifyHook(d, discard, &notifyJudge{}), measure}, Log: discard}
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		for _, s := range []struct {
			at    time.Duration
			inst  string
			bar   int
			price float64
		}{
			{5 * time.Second, "READY/USD", 0, 1020},
			{35 * time.Second, "LAST/USD", 0, 1020},
			{55 * time.Second, "SLOW/USD", 0, 1020}, // after the tick at 50 s
			{65 * time.Second, "READY/USD", 1, 980},
			{65 * time.Second, "SLOW/USD", 1, 1020},
			{95 * time.Second, "LAST/USD", 1, 980},
		} {
			time.Sleep(time.Until(start.Add(s.at)))
			store(s.inst, s.bar, s.price)
		}
		time.Sleep(time.Until(start.Add(2 * time.Minute)))
		cancel()
		<-done

		for _, line := range got {
			t.Log("close to stored row:", line)
		}
		want := []string{"READY/USD bar 0 buy 50s", "LAST/USD bar 0 buy 50s",
			"READY/USD bar 1 sell 50s", "LAST/USD bar 1 sell 50s", "SLOW/USD bar 0 buy 1m50s"}
		if !slices.Equal(got, want) {
			t.Fatalf("delays %q, want %q", got, want)
		}
	})
}
