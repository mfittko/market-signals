package rules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

const m5 = 5 * time.Minute

// at is a time of the test day, 2026-01-05.
func at(hour, minute int) time.Time { return time.Date(2026, 1, 5, hour, minute, 0, 0, time.UTC) }

// evalRig runs the hook on a store that watches A/USD and B/USD on M5. now is the clock of the rule writes.
type evalRig struct {
	t   *testing.T
	s   Store
	now time.Time
}

func newEvalRig(t *testing.T) *evalRig {
	t.Helper()
	r := &evalRig{t: t, now: at(10, 1)}
	r.s = Store{DB: testutil.DB(t), Now: func() time.Time { return r.now }}
	r.watch("A/USD|M5,B/USD|M5")
	return r
}

func (r *evalRig) watch(pairs string) {
	r.t.Helper()
	_, _, err := settings.Write(r.t.Context(), r.s.DB, settings.FromAPI, map[string]any{"watchers": pairs}, nil)
	check(r.t, err)
}

// flat is a bar around 100 with a true range of 2 that opens at open.
func flat(open time.Time, price float64) marketdata.Candle {
	return marketdata.Candle{Time: open, Open: 100, High: max(101, price), Low: min(99, price), Close: price, Volume: 1000, Complete: true}
}

// flats are n flat bars that close at 100; the last one opens at last.
func flats(n int, last time.Time) []marketdata.Candle {
	var cs []marketdata.Candle
	for i := range n {
		cs = append(cs, flat(last.Add(-time.Duration(n-1-i)*m5), 100))
	}
	return cs
}

func (r *evalRig) store(inst string, cs ...marketdata.Candle) {
	r.t.Helper()
	_, err := marketdata.Upsert(r.t.Context(), r.s.DB, inst, "M5", cs)
	check(r.t, err)
}

func (r *evalRig) exec(q string, args ...any) {
	r.t.Helper()
	_, err := r.s.DB.Exec(q, args...)
	check(r.t, err)
}

var above100 = domain.Condition{Kind: "close_beyond", Dir: "above", Level: 100}

func rule(inst, mode string, cooldown int, cs ...domain.Condition) domain.Rule {
	return domain.Rule{Version: 1, Instrument: inst, Timeframe: "M5", CooldownBars: cooldown, Mode: mode,
		ExpiresAt: at(0, 0).Add(10 * 24 * time.Hour), Conditions: cs}
}

func (r *evalRig) create(x domain.Rule) int64 {
	r.t.Helper()
	id, err := r.s.Create(r.t.Context(), x)
	check(r.t, err)
	return id
}

// cycle is the M5 cycle that starts at start, at its real tick time.
func cycle(start time.Time) scheduler.Cycle {
	return scheduler.Cycle{Granularity: "M5", Minutes: 5, Start: start, End: start.Add(m5), At: start.Add(110 * time.Second)}
}

func (r *evalRig) run(start time.Time) {
	r.t.Helper()
	check(r.t, Hook(r.s.DB).Run(r.t.Context(), cycle(start)))
}

// want compares every stored fire, written as "<rule id> <bar open>".
func (r *evalRig) want(fires ...string) {
	r.t.Helper()
	rows, err := r.s.DB.Query(`SELECT rule_id, bar_time FROM alert_rule_fires ORDER BY rule_id, bar_time`)
	check(r.t, err)
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var id int64
		var bar time.Time
		check(r.t, rows.Scan(&id, &bar))
		got = append(got, fmt.Sprintf("%d %s", id, bar.Format("15:04")))
	}
	check(r.t, rows.Err())
	if strings.Join(got, ", ") != strings.Join(fires, ", ") {
		r.t.Fatalf("fires %q, want %q", got, fires)
	}
}

func (r *evalRig) reason(id int64, want string) {
	r.t.Helper()
	list, err := r.s.List(r.t.Context())
	check(r.t, err)
	for _, x := range list {
		if x.ID == id {
			if x.Reason != want {
				r.t.Fatalf("rule %d: reason %q, want %q", id, x.Reason, want)
			}
			return
		}
	}
	r.t.Fatalf("no rule %d", id)
}

func TestHookFiresOnTheBarThatClosesAtTheCycleStart(t *testing.T) {
	r := newEvalRig(t)
	id := r.create(rule("A/USD", "repeat", 0, above100))
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 102)) // the second bar closes after the cycle start
	r.run(at(10, 5))
	r.want()
	r.reason(id, "")
	r.run(at(10, 10))
	r.want("1 10:05")
	r.reason(id, "")
	if f := only(t, r.s).LastFire; f == nil || f.Close != 101 {
		t.Fatalf("last fire %+v", f)
	}
}

func TestHookWaitsForAMissingLastBarAndEvaluatesItsLaterArrival(t *testing.T) {
	r := newEvalRig(t)
	id := r.create(rule("A/USD", "repeat", 0, above100))
	r.run(at(10, 5)) // no bar at all
	r.reason(id, waiting)
	r.store("A/USD", flats(30, at(10, 0))...)
	r.run(at(10, 10))
	r.want()
	r.reason(id, waiting)
	r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 100))
	r.run(at(10, 15))
	r.want("1 10:05")
	r.reason(id, "")
}

// newH1Rig watches A/USD on H1, stores n flat H1 bars that end with the 08:00 bar, and creates a rule at now.
func newH1Rig(t *testing.T, now time.Time, n int) (*evalRig, int64) {
	t.Helper()
	r := newEvalRig(t)
	r.watch("A/USD|H1")
	r.now = now
	x := rule("A/USD", "repeat", 0, above100)
	x.Timeframe = "H1"
	id := r.create(x)
	for i := range n {
		r.storeH1(flat(at(8-i, 0), 100))
	}
	return r, id
}

func (r *evalRig) storeH1(c marketdata.Candle) {
	r.t.Helper()
	_, err := marketdata.Upsert(r.t.Context(), r.s.DB, "A/USD", "H1", []marketdata.Candle{c})
	check(r.t, err)
}

// runH1 runs the H1 cycle that starts at start, at the default cadence of 5 minutes.
func (r *evalRig) runH1(start time.Time) {
	r.t.Helper()
	c := cycle(start)
	c.Granularity = "H1"
	check(r.t, Hook(r.s.DB).Run(r.t.Context(), c))
}

func TestCycleInsideABarFindsTheLastClosedBar(t *testing.T) {
	r, id := newH1Rig(t, at(9, 30), 30)
	r.storeH1(flat(at(9, 0), 101))
	for _, m := range []int{0, 5} {
		r.runH1(at(10, m))
		r.want("1 09:00")
		r.reason(id, "")
	}
}

func TestLateBarFromBeforeTheRuleClearsTheWait(t *testing.T) {
	r, id := newH1Rig(t, at(10, 2), 30)
	r.runH1(at(10, 5))
	r.reason(id, waiting)
	r.storeH1(flat(at(9, 0), 101))
	r.runH1(at(10, 10))
	r.reason(id, "")
	r.want()
}

func TestShortHistoryWaitStaysInsideTheSameBar(t *testing.T) {
	r, id := newH1Rig(t, at(9, 30), 5)
	r.storeH1(flat(at(9, 0), 101))
	for _, m := range []int{0, 5} {
		r.runH1(at(10, m))
		r.reason(id, waiting)
		r.want()
	}
}

func TestHookSkipsABarThatOpenedMoreThanThreeBarsBeforeTheTick(t *testing.T) {
	for _, tc := range []struct {
		tick time.Time
		want []string
	}{
		{at(10, 30), []string{"1 10:15", "1 10:20", "1 10:25"}},
		{at(10, 30).Add(time.Microsecond), []string{"1 10:20", "1 10:25"}},
	} {
		r := newEvalRig(t)
		r.create(rule("A/USD", "repeat", 0, above100))
		r.store("A/USD", flats(30, at(10, 5))...)
		for m := 10; m <= 25; m += 5 {
			r.store("A/USD", flat(at(10, m), 101))
		}
		c := cycle(at(10, 30))
		c.At = tc.tick
		check(t, Hook(r.s.DB).Run(t.Context(), c))
		r.want(tc.want...)
	}
}

func TestCatchUpCycleReadsTheLastBarOfItsOwnStart(t *testing.T) {
	r := newEvalRig(t)
	id := r.create(rule("A/USD", "repeat", 0, above100))
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101))
	c := cycle(at(10, 10))
	c.At = at(10, 16) // one bucket late, and the 10:10 bar is not stored
	check(t, Hook(r.s.DB).Run(t.Context(), c))
	r.want("1 10:05")
	r.reason(id, "")
}

func TestHookSkipsABarThatClosedBeforeTheRuleWasCreated(t *testing.T) {
	r := newEvalRig(t)
	r.now = at(10, 10) // the 10:05 bar closes exactly now
	r.create(rule("A/USD", "repeat", 0, above100))
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 101))
	r.run(at(10, 10))
	r.want()
	r.run(at(10, 15))
	r.want("1 10:10")
}

func TestHookSkipsUnwatchedPairsAndOtherTimeframes(t *testing.T) {
	r := newEvalRig(t)
	r.watch("B/USD|M5")
	r.create(rule("A/USD", "repeat", 0, above100))
	other := rule("B/USD", "repeat", 0, above100)
	other.Timeframe = "M15"
	r.create(other)
	for _, inst := range []string{"A/USD", "B/USD"} {
		r.store(inst, flats(30, at(10, 0))...)
		r.store(inst, flat(at(10, 5), 101))
	}
	r.run(at(10, 10))
	r.want()
	r.reason(1, "pair not watched")
}

// eventBars fall 0.25 a bar. Bar 499 jumps 5 and is a buy flip. Bars 499 and 500 carry an up impulse, whose event is
// bar 500. Bar 501 is quiet. Bar 0 opens at first.
func eventBars(first time.Time) []marketdata.Candle {
	price := 1000.0
	var cs []marketdata.Candle
	for i := range 502 {
		open, volume := price, 1.0
		switch {
		case i < 499:
			price -= 0.25
		case i == 499:
			price, volume = price+5, 10
		case i == 500:
			price, volume = price+1, 10
		}
		cs = append(cs, marketdata.Candle{Time: first.Add(time.Duration(i) * m5), Open: open, High: max(open, price) + 0.125,
			Low: min(open, price) - 0.125, Close: price, Volume: volume, Complete: true})
	}
	return cs
}

func TestHookFiresFlipAndImpulseOnTheEventBarOnly(t *testing.T) {
	r := newEvalRig(t)
	first := at(10, 5).Add(-499 * m5) // bar 499 opens at 10:05
	r.now = first
	flip := r.create(rule("A/USD", "repeat", 0, domain.Condition{Kind: "fresh_flip"}))
	impulse := r.create(rule("A/USD", "repeat", 0, domain.Condition{Kind: "impulse"}))
	r.store("A/USD", eventBars(first)...)
	r.run(at(10, 5)) // 499 bars through bar 498
	r.want()
	r.reason(flip, waiting)
	r.reason(impulse, waiting)
	for m := 10; m <= 20; m += 5 {
		r.run(at(10, m))
		r.reason(flip, "")
		r.reason(impulse, "")
	}
	r.want("1 10:05", "2 10:10")
}

func TestHookWaitsForDataWith499BarsAtTheEvent(t *testing.T) {
	r := newEvalRig(t)
	first := at(10, 5).Add(-499 * m5)
	r.now = first
	cs := eventBars(first)
	for _, k := range []struct {
		inst, kind string
		event      int
	}{{"A/USD", "fresh_flip", 499}, {"B/USD", "impulse", 500}} {
		id := r.create(rule(k.inst, "repeat", 0, domain.Condition{Kind: k.kind}))
		r.store(k.inst, cs[k.event-498:k.event+1]...)
		r.run(cs[k.event].Time.Add(m5))
		r.want()
		r.reason(id, waiting)
	}
}

func TestImpulseWindowLongerThanTheStoredHistoryIsTheReason(t *testing.T) {
	r := newEvalRig(t)
	first := at(10, 10).Add(-500 * m5) // bar 500, the impulse event, opens at 10:10 and has 499 bars before the pair
	r.now = at(10, 11)
	impulse := r.create(rule("A/USD", "repeat", 0, domain.Condition{Kind: "impulse"}))
	mixed := r.create(rule("A/USD", "repeat", 0, above100, domain.Condition{Kind: "impulse"}))
	flip := r.create(rule("A/USD", "repeat", 0, domain.Condition{Kind: "fresh_flip"}))
	cs := eventBars(first)
	r.store("A/USD", cs[:501]...)
	window := func(bars float64) {
		t.Helper()
		_, _, err := settings.Write(t.Context(), r.s.DB, settings.FromAPI, map[string]any{"impulseVolWindow": bars}, nil)
		check(t, err)
	}
	window(500)
	r.run(at(10, 15))
	r.want()
	r.reason(impulse, shortStore)
	r.reason(mixed, shortStore)
	r.reason(flip, "")
	r.exec(`UPDATE alert_rules SET evaluated_to = ?`, db.TS(r.now)) // evaluates the same bar again
	window(499)
	r.run(at(10, 15))
	r.want("1 10:10", "2 10:10")
	r.reason(impulse, "")
	r.reason(mixed, "")
}

func TestHookComparesUnroundedValues(t *testing.T) {
	last := func(c marketdata.Candle) []marketdata.Candle { return append(flats(30, at(10, 0)), c) }
	volume := func(v float64) []marketdata.Candle {
		c := flat(at(10, 5), 100)
		c.Volume = v
		return last(c)
	}
	// Every true range is 2, so ATR14 is 2 and the window runs from 99 to 101.
	ratio := domain.Condition{Kind: "volume_ratio", Threshold: 1.5}
	high := domain.Condition{Kind: "extreme_distance", Reference: "high", Threshold: 0.5}
	low := domain.Condition{Kind: "extreme_distance", Reference: "low", Threshold: 0.5}
	fx := flats(31, at(10, 5))
	for i := range fx {
		fx[i].Open, fx[i].High, fx[i].Low, fx[i].Close = 1.1, 1.10001, 1.09999, 1.1
	}
	// The EMAs and the VWAP are below the last close of 99.99999, and each one rounds to 100.
	average := flats(210, at(10, 5))
	for i := range average {
		average[i].Close = 99.99996
	}
	average[len(average)-1].Close = 99.99999
	aboveEMA := func(ref string) domain.Condition {
		return domain.Condition{Kind: "ema_position", Dir: "above", Reference: ref}
	}
	for name, tc := range map[string]struct {
		cond domain.Condition
		bars []marketdata.Candle
		fire bool
	}{
		"ratio 1.496": {ratio, volume(1496), false},
		"ratio 1.5":   {ratio, volume(1500), true},
		"high 0.504":  {high, last(flat(at(10, 5), 99.992)), false},
		"high 0.5":    {high, last(flat(at(10, 5), 100)), true},
		"low 0.504":   {low, last(flat(at(10, 5), 100.008)), false},
		"low 0.5":     {low, last(flat(at(10, 5), 100)), true},
		// 0.0002 above the level is 10 ATR of 0.00002
		"fx atr": {domain.Condition{Kind: "atr_distance", Reference: "level", Level: 1.0998, Comparator: ">=", Threshold: 9.9}, fx, true},
		// a loss of 1.4 and then a gain of 1.298 on a flat series
		"rsi 49.96": {domain.Condition{Kind: "rsi", Comparator: ">=", Threshold: 50},
			append(flats(29, at(9, 55)), flat(at(10, 0), 98.6), flat(at(10, 5), 99.898)), false},
		"ema20":  {aboveEMA("ema20"), average, true},
		"ema50":  {aboveEMA("ema50"), average, true},
		"ema200": {aboveEMA("ema200"), average, true},
		"vwap":   {domain.Condition{Kind: "vwap_distance", Comparator: ">=", Threshold: 0}, average, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newEvalRig(t)
			r.now = at(10, 6) // after the 10:00 bar, which matches some of the conditions too
			id := r.create(rule("A/USD", "repeat", 0, tc.cond))
			r.store("A/USD", tc.bars...)
			r.run(at(10, 10))
			r.reason(id, "")
			if tc.fire {
				r.want("1 10:05")
			} else {
				r.want()
			}
		})
	}
}

func TestHookWaitsForTheWholeUTCDayOfAVWAP(t *testing.T) {
	r := newEvalRig(t)
	r.now = at(0, 1)
	id := r.create(rule("A/USD", "repeat", 0, domain.Condition{Kind: "vwap_distance", Comparator: ">=", Threshold: -10}))
	r.store("A/USD", flats(30, at(2, 25))...) // from 00:00
	r.run(at(2, 30))
	r.want()
	r.reason(id, waiting)
	r.store("A/USD", flat(at(0, 0).Add(-m5), 100), flat(at(2, 30), 100))
	r.run(at(2, 35))
	r.want("1 02:30")
	r.reason(id, "")
}

func TestHookReadsAWholeUTCDayOfM1BarsForAVWAP(t *testing.T) {
	r := newEvalRig(t)
	r.watch("A/USD|M1")
	r.now = at(23, 59)
	x := rule("A/USD", "repeat", 0, domain.Condition{Kind: "vwap_distance", Comparator: ">=", Threshold: -10})
	x.Timeframe = "M1"
	id := r.create(x)
	var cs []marketdata.Candle
	for i := range 1441 { // from 23:59 of the day before
		cs = append(cs, flat(at(0, i-1), 100))
	}
	_, err := marketdata.Upsert(t.Context(), r.s.DB, "A/USD", "M1", cs)
	check(t, err)
	start := at(24, 0)
	check(t, Hook(r.s.DB).Run(t.Context(), scheduler.Cycle{Granularity: "M1", Minutes: 1, Start: start,
		End: start.Add(time.Minute), At: start.Add(50 * time.Second)}))
	r.reason(id, "")
	r.want("1 23:59")
}

func TestFireAndStateCommitTogetherOncePerRuleAndBar(t *testing.T) {
	r := newEvalRig(t)
	r.create(rule("A/USD", "repeat", 0, above100))
	r.create(rule("A/USD", "once", 0, above100))
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101))
	r.exec(`CREATE TRIGGER boom BEFORE UPDATE ON alert_rules WHEN NEW.id = 2 BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	if err := Hook(r.s.DB).Run(t.Context(), cycle(at(10, 10))); err == nil || !strings.Contains(err.Error(), "A/USD: ") {
		t.Fatalf("error %v", err)
	}
	r.want()
	r.exec(`DROP TRIGGER boom`)
	for range 2 {
		r.run(at(10, 10))
		r.want("1 10:05", "2 10:05")
	}
}

func TestReopenedDatabaseContinuesWithTheNextBar(t *testing.T) {
	r := newEvalRig(t)
	path := filepath.Join(t.TempDir(), "rules.db")
	open := func() {
		d, err := db.Open(t.Context(), path)
		check(t, err)
		t.Cleanup(func() { d.Close() })
		check(t, db.MigrateSQLite(t.Context(), d, migrations.SQLite))
		r.s.DB = d
	}
	open()
	r.watch("A/USD|M5")
	r.create(rule("A/USD", "repeat", 0, above100))
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 101))
	r.run(at(10, 10))
	check(t, r.s.DB.Close())
	open()
	r.run(at(10, 15))
	r.want("1 10:05", "1 10:10")
}

func TestCooldownKeepsARepeatRuleSilent(t *testing.T) {
	r := newEvalRig(t)
	r.create(rule("A/USD", "repeat", 2, above100))
	r.store("A/USD", flats(30, at(10, 0))...)
	for m := 5; m <= 20; m += 5 {
		r.store("A/USD", flat(at(10, m), 101))
	}
	r.run(at(10, 10))
	r.run(at(10, 15))
	r.run(at(10, 20)) // the 10:15 bar is the last silent one
	r.want("1 10:05")
	r.run(at(10, 25))
	r.want("1 10:05", "1 10:20")
}

func TestOneShotFiresOnceAndStartsAgainAfterAnEdit(t *testing.T) {
	r := newEvalRig(t)
	x := rule("A/USD", "once", 0, above100)
	id := r.create(x)
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 101), flat(at(10, 15), 101), flat(at(10, 20), 101))
	r.run(at(10, 15)) // both the 10:05 and the 10:10 bar match
	r.want("1 10:05")
	r.now = cycle(at(10, 15)).At
	if got := only(t, r.s); got.State != "expired" || !got.ExpiresAt.Equal(r.now) {
		t.Fatalf("after the fire: %+v", got)
	}
	r.run(at(10, 20))
	r.want("1 10:05")
	r.now = at(10, 21)
	check(t, r.s.Replace(t.Context(), id, x))
	r.run(at(10, 20))
	r.want("1 10:05")
	r.run(at(10, 25))
	r.want("1 10:05", "1 10:20")
}

func TestHookSkipsARuleAtItsExpiry(t *testing.T) {
	r := newEvalRig(t)
	tick := cycle(at(10, 10)).At
	for _, expiry := range []time.Time{tick, tick.Add(time.Microsecond)} {
		x := rule("A/USD", "repeat", 0, above100)
		x.ExpiresAt = expiry
		r.create(x)
	}
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101))
	r.run(at(10, 10))
	r.want("2 10:05")
}

func TestChangedMutedOrDeletedRuleNeverFiresFromItsOldText(t *testing.T) {
	for name, change := range map[string]func(r *evalRig, id int64) error{
		"change": func(r *evalRig, id int64) error {
			return r.s.Replace(r.t.Context(), id, rule("A/USD", "repeat", 0, domain.Condition{Kind: "close_beyond", Dir: "above", Level: 200}))
		},
		"mute":   func(r *evalRig, id int64) error { return r.s.SetMuted(r.t.Context(), id, true) },
		"delete": func(r *evalRig, id int64) error { return r.s.Delete(r.t.Context(), id) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newEvalRig(t)
			id := r.create(rule("A/USD", "repeat", 0, above100))
			// an active rule that never matches keeps the instrument in the evaluation
			r.create(rule("A/USD", "repeat", 0, domain.Condition{Kind: "close_beyond", Dir: "above", Level: 900}))
			r.store("A/USD", flats(30, at(10, 0))...)
			r.run(at(10, 10)) // the matching bar is not stored yet
			r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 101))
			r.now = at(10, 12)
			check(t, change(r, id))
			r.run(at(10, 10))
			r.run(at(10, 15))
			r.want()
		})
	}
}

func TestUnmutedRuleSkipsTheBarsOfTheMutedTime(t *testing.T) {
	r := newEvalRig(t)
	id := r.create(rule("A/USD", "repeat", 0, above100))
	check(t, r.s.SetMuted(t.Context(), id, true))
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101), flat(at(10, 10), 101), flat(at(10, 15), 101))
	r.now = at(10, 16)
	check(t, r.s.SetMuted(t.Context(), id, false))
	r.run(at(10, 15))
	r.want()
	r.run(at(10, 20))
	r.want("1 10:15")
}

func TestStoredCooldownOverTheLimitNeverFiresAndShowsTheReason(t *testing.T) {
	r := newEvalRig(t)
	x := rule("A/USD", "repeat", 10_001, above100)
	if _, err := r.s.Create(t.Context(), x); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "cooldownBars") {
		t.Fatalf("create: %v", err)
	}
	x.CooldownBars = 10_000
	for _, stored := range []int{10_000, 10_001, math.MaxInt64} {
		id := r.create(x)
		r.exec(`UPDATE alert_rules SET cooldown_bars = ? WHERE id = ?`, stored, id)
	}
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101))
	r.run(at(10, 10))
	r.want("1 10:05")
	r.reason(2, "cooldownBars: must be at most 10000")
	r.reason(3, "cooldownBars: must be at most 10000")
}

func TestLargestCooldownDoesNotOverflowOnTheLongestTimeframe(t *testing.T) {
	r := newEvalRig(t)
	r.watch("A/USD|H99")
	const bar = 99 * time.Hour
	x := rule("A/USD", "repeat", 10_000, above100)
	x.Timeframe = "H99"
	r.create(x)
	var cs []marketdata.Candle
	for i := range 32 {
		cs = append(cs, flat(at(10, 0).Add(time.Duration(i-31)*bar), 101))
	}
	_, err := marketdata.Upsert(t.Context(), r.s.DB, "A/USD", "H99", cs)
	check(t, err)
	r.exec(`UPDATE alert_rules SET evaluated_to = ?`, db.TS(cs[30].Time)) // bars 30 and 31 are due
	start := cs[31].Time.Add(bar)
	check(t, Hook(r.s.DB).Run(t.Context(), scheduler.Cycle{Granularity: "H99", Minutes: 5, Start: start, End: start.Add(m5), At: start}))
	r.want("1 " + cs[30].Time.Format("15:04"))
}

func TestUnreadableRuleDoesNotStopTheOtherRulesOfItsInstrument(t *testing.T) {
	r := newEvalRig(t)
	for range 3 {
		r.create(rule("A/USD", "repeat", 0, above100))
	}
	r.exec(`UPDATE alert_rules SET conditions = '{}' WHERE id = 1`)
	r.exec(`UPDATE alert_rules SET expires_at = '9999-99-99T00:00:00.000000Z' WHERE id = 2`)
	r.store("A/USD", flats(30, at(10, 0))...)
	r.store("A/USD", flat(at(10, 5), 101))
	err := Hook(r.s.DB).Run(t.Context(), cycle(at(10, 10)))
	if err == nil || !strings.Contains(err.Error(), "rule 1: ") || !strings.Contains(err.Error(), "rule 2: ") {
		t.Fatalf("error %v", err)
	}
	r.want("3 10:05")
}

func TestBoundedReturnsAPanicAsAnError(t *testing.T) {
	if err := bounded(t.Context(), func() error { panic("boom") }); err == nil || err.Error() != "panic: boom" {
		t.Fatalf("error %v", err)
	}
}

// A hook before the rules takes the write lock and the stand-in for the bot frees it.
func TestBlockedRulesHookLeavesTheDeadlineToTheLaterHooks(t *testing.T) {
	for name, lock := range map[string]func(*testing.T, *sql.DB) func(){
		"lock of this process": func(t *testing.T, d *sql.DB) func() {
			held, free, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				if err := db.Write(context.Background(), d, func(*sql.Tx) error { close(held); <-free; return nil }); err != nil {
					t.Error(err)
				}
			}()
			<-held
			return func() { close(free); <-done }
		},
		"lock of another connection": func(t *testing.T, d *sql.DB) func() {
			tx, err := d.BeginTx(context.Background(), nil)
			check(t, err)
			return func() { check(t, tx.Rollback()) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newEvalRig(t)
			r.create(rule("A/USD", "repeat", 0, above100))
			r.create(rule("B/USD", "repeat", 0, above100))
			r.store("A/USD", flats(30, at(10, 0))...)
			r.store("A/USD", flat(at(10, 5), 101))
			var free func()
			left := map[string]time.Duration{}
			later := func(name string, then func()) scheduler.Hook {
				return scheduler.Hook{Name: name, Run: func(ctx context.Context, _ scheduler.Cycle) error {
					end, _ := ctx.Deadline()
					left[name] = time.Until(end)
					then()
					return ctx.Err()
				}}
			}
			runner := scheduler.Runner{DB: r.s.DB, Log: slog.New(slog.DiscardHandler), Hooks: []scheduler.Hook{
				{Name: "lock", Run: func(context.Context, scheduler.Cycle) error { free = lock(t, r.s.DB); return nil }},
				hook(r.s.DB, 100*time.Millisecond), later("flips", func() {}), later("bot", func() { free() })}}
			check(t, runner.Tick(t.Context(), cycle(at(10, 10)).At))
			runner.Wait()
			// the cycle deadline is 4m45s
			if left["flips"] < 4*time.Minute || left["bot"] < 4*time.Minute {
				t.Fatalf("time left %v", left)
			}
			var outcome, detail string
			check(t, r.s.DB.QueryRow(`SELECT outcome, detail FROM cycle_cursor`).Scan(&outcome, &detail))
			if outcome != "hook_error" || detail != "rules" {
				t.Fatalf("outcome %s %s", outcome, detail)
			}
			r.want()
			r.run(at(10, 10)) // the next evaluation gets the lock
			r.want("1 10:05")
		})
	}
}
