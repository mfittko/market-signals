package marketdata

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// fundDay runs a keeper on ALP/SPY with a fake clock. Its source knows every bar from half an hour before the open to
// half an hour after the close, the forming one included.
type fundDay struct {
	t      *testing.T
	gran   string
	bar    time.Duration
	clock  time.Time
	store  *closeStore
	keeper *Keeper
	asked  []time.Time          // the time of each request
	none   func(time.Time) bool // the bars that the source does not have; nil means that it has all
	price  float64              // the close of each bar that the source sends now
	most   int                  // the most bars of one answer; 0 is no limit
	err    error                // the answer of the source when set
	delay  time.Duration

	factor func(at time.Time) float64 // changes the price of the bar at this time; nil changes none
}

// closeStore also keeps the close of each stored bar.
type closeStore struct {
	*fakeStore
	closes map[int64]float64
}

func (s *closeStore) Upsert(ctx context.Context, inst, gran string, cs []Candle) (int, error) {
	for _, c := range cs {
		s.closes[c.Time.Unix()] = c.Close
	}
	return s.fakeStore.Upsert(ctx, inst, gran, cs)
}

func (s *closeStore) Recent(ctx context.Context, inst, gran string, n int) ([]Candle, error) {
	cs, err := s.fakeStore.Recent(ctx, inst, gran, n)
	for i := range cs {
		cs[i].Close = s.closes[cs[i].Time.Unix()]
	}
	return cs, err
}

func (s *fakeStore) Recent(_ context.Context, inst, gran string, n int) (out []Candle, _ error) {
	ts := s.bars[inst+"|"+gran]
	for _, at := range ts[max(0, len(ts)-n):] {
		out = append(out, Candle{Time: at, Complete: true})
	}
	return out, nil
}

func newFundDay(t *testing.T, gran string, delay time.Duration, start string) *fundDay {
	bar, err := barLength("etf", gran)
	if err != nil {
		t.Fatal(err)
	}
	d := &fundDay{t: t, gran: gran, bar: bar, clock: utc(t, start), price: 500, delay: delay,
		store: &closeStore{newStore(map[string]any{"watchers": "ALP/SPY|" + gran}), map[int64]float64{}}}
	d.restart()
	return d
}

// restart replaces the keeper and keeps the store.
func (d *fundDay) restart() {
	source := fund{delay: d.delay, bars: func(_ context.Context, _ int, from time.Time) (out []Candle, _ error) {
		d.asked = append(d.asked, d.clock)
		if d.err != nil {
			return nil, d.err
		}
		for at := from; !at.After(d.clock); at = at.Add(d.bar) {
			open, end, ok := session(at)
			if !ok || at.Before(open.Add(-30*time.Minute)) || at.After(end.Add(30*time.Minute)) || d.none != nil && d.none(at) {
				continue
			}
			price := d.price
			if d.factor != nil {
				price *= d.factor(at)
			}
			if out = append(out, Candle{Time: at, Open: price, High: price, Low: price, Close: price}); len(out) == d.most {
				break
			}
		}
		return out, nil
	}}
	d.keeper = &Keeper{Store: d.store, Feeds: fundFeeds(d.t, source), Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return d.clock }, Pause: time.Nanosecond, Health: &FeedHealth{}}
}

// keep stores every session bar from from on that ended by to.
func (d *fundDay) keep(from, to string) {
	for _, at := range d.sessionBars(utc(d.t, from), utc(d.t, to)) {
		d.store.bars["ALP/SPY|"+d.gran] = append(d.store.bars["ALP/SPY|"+d.gran], at)
		d.store.closes[at.Unix()] = d.price
	}
}

func (d *fundDay) sessionBars(from, to time.Time) (out []time.Time) {
	for at := from; !at.Add(d.bar).After(to); at = at.Add(d.bar) {
		if inSession("etf", d.bar, at) && (d.none == nil || !d.none(at)) {
			out = append(out, at)
		}
	}
	return out
}

func (d *fundDay) stored() []time.Time { return d.store.bars["ALP/SPY|"+d.gran] }

// run ticks 5 s after each minute from the clock on, the minute to included, and returns the times of the requests.
func (d *fundDay) run(to string, check func()) []string {
	d.t.Helper()
	d.asked = nil
	for end := utc(d.t, to).Add(5 * time.Second); ; {
		d.clock = nextTick(d.clock)
		if d.clock.After(end) {
			break
		}
		tick(d.t, d.keeper)
		if check != nil {
			check()
		}
	}
	d.clock = utc(d.t, to).Add(30 * time.Second)
	return minutes(d.asked)
}

func minutes(ts []time.Time) (out []string) {
	for _, at := range ts {
		out = append(out, at.Format("01-02 15:04"))
	}
	return out
}

func (d *fundDay) want(name string, got []string, want ...string) {
	d.t.Helper()
	if !slices.Equal(got, want) {
		d.t.Errorf("%s: requests %v, want %v", name, got, want)
	}
}

// complete checks that the store holds exactly the session bars from from on that ended by to.
func (d *fundDay) complete(name string, from, to time.Time) {
	d.t.Helper()
	if want := d.sessionBars(from, to); len(want) == 0 || !slices.Equal(stamps(d.stored()), stamps(want)) {
		d.t.Errorf("%s: %d stored bars, want %d", name, len(d.stored()), len(want))
	}
}

func TestAFundIsAskedOnlyWhenABarIsDueInAThanksgivingWeek(t *testing.T) {
	for _, c := range []struct {
		gran  string
		delay time.Duration
	}{{"M1", 0}, {"M5", 0}, {"M30", 0}, {"M5", 16 * time.Minute}} {
		d := newFundDay(t, c.gran, c.delay, "2026-11-23 12:00:00")
		d.keep("2026-11-20 14:30:00", "2026-11-20 21:00:00")
		d.want("the start "+c.gran, d.run("2026-11-23 12:01:00", nil), "11-23 12:00")

		var want []time.Time
		for _, day := range []string{"23 21", "24 21", "25 21", "27 18", "30 21"} { // the hour of each close
			end := utc(t, "2026-11-"+day+":00:00")
			for at := utc(t, "2026-11-"+day[:2]+" 14:30:00").Add(d.bar); !at.After(end); at = at.Add(d.bar) {
				want = append(want, at.Add(c.delay))
			}
			want = append(want, end.Add(15*time.Minute+c.delay))
		}
		got := d.run("2026-12-01 03:00:00", func() {
			bars, ended := d.stored(), d.clock.Add(-c.delay)
			// each bar arrives within a minute of its end and the delay, and none before
			if newest := bars[len(bars)-1]; !newest.Equal(barsBack("etf", d.bar, 1, ended)) {
				t.Fatalf("%s, delay %s: the newest bar at %s is %s", c.gran, c.delay, d.clock, newest)
			}
			if h := d.keeper.Health.Load(); len(h.Failing)+len(h.Stale) != 0 {
				t.Fatalf("%s: health at %s: %+v", c.gran, d.clock, h)
			}
		})
		d.want(c.gran, got, minutes(want)...)
		d.complete(c.gran, utc(t, "2026-11-20 14:30:00"), d.clock)
	}
}

func TestNoBarOfAFundStaysMissing(t *testing.T) {
	seed := newFundDay(t, "M5", 0, "2026-12-15 16:00:00")
	seed.want("the first load", seed.run("2026-12-15 16:01:00", nil), "12-15 16:00")
	seed.complete("the first load", barsBack("etf", seed.bar, sessionSeed, seed.clock), seed.clock)
	if n := len(seed.stored()); n != sessionSeed {
		t.Errorf("the first load brings %d bars", n)
	}

	night := newFundDay(t, "M1", 0, "2026-12-16 03:00:00")
	night.keep("2026-12-15 14:30:00", "2026-12-15 17:00:00")
	night.want("a start in the night", night.run("2026-12-16 14:30:00", nil), "12-16 03:00")
	night.complete("a start in the night", utc(t, "2026-12-15 14:30:00"), night.clock)

	outage := newFundDay(t, "M5", 0, "2026-12-15 21:16:00")
	outage.keep("2026-12-15 14:30:00", "2026-12-15 21:00:00")
	outage.run("2026-12-16 14:34:00", nil)
	outage.err = errors.New("down")
	if n := len(outage.run("2026-12-16 23:00:00", func() {
		if h := outage.keeper.Health.Load(); outage.clock.Hour() > 14 && !slices.Equal(h.Failing, []string{"ALP/SPY|M5"}) {
			t.Fatalf("health at %s: %+v", outage.clock, h)
		}
	})); n != 8*60+26 {
		t.Errorf("%d requests during the outage, want one per minute", n)
	}
	outage.err = nil
	outage.want("after the outage", outage.run("2026-12-17 14:34:00", nil), "12-16 23:01")
	outage.complete("an outage of one day", utc(t, "2026-12-15 14:30:00"), outage.clock)

	for most, want := range map[int][]string{0: {"12-16 03:00"}, maxBars: {"12-16 03:00", "12-16 03:01"}} {
		long := newFundDay(t, "M1", 0, "2026-12-16 03:00:00")
		long.keep("2026-12-04 14:30:00", "2026-12-04 21:00:00")
		long.most = most
		long.want("a long outage", long.run("2026-12-16 14:30:00", nil), want...)
		long.complete("a long outage", utc(t, "2026-12-04 14:30:00"), long.clock)
		if n := len(long.stored()) - 390; n <= maxBars {
			t.Errorf("the outage has only %d bars", n)
		}
	}
}

func TestAnIntervalWithoutATradeIsAskedOnceMore(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 15:00:00")
	quiet := map[string]bool{"15:10": true, "20:55": true}
	d.none = func(at time.Time) bool { return quiet[at.UTC().Format("15:04")] }
	d.run("2026-12-15 15:11:00", nil)
	d.want("one empty interval", d.run("2026-12-15 15:24:00", nil), "12-15 15:15", "12-15 15:16", "12-15 15:20")
	d.run("2026-12-15 20:59:00", nil)
	d.want("an empty last interval", d.run("2026-12-16 14:34:00", nil), "12-15 21:00", "12-15 21:01", "12-15 21:15")

	// a bar that comes a minute late is stored in the next round
	late := newFundDay(t, "M5", 0, "2026-12-15 15:11:00")
	late.none = func(at time.Time) bool {
		return at.Equal(utc(t, "2026-12-15 15:10:00")) && late.clock.Before(utc(t, "2026-12-15 15:16:00"))
	}
	late.run("2026-12-15 15:16:00", nil)
	if bars := late.stored(); !bars[len(bars)-1].Equal(utc(t, "2026-12-15 15:10:00")) {
		t.Errorf("the late bar is missing, the newest one is %s", bars[len(bars)-1])
	}

	m1 := newFundDay(t, "M1", 0, "2026-12-15 15:00:00")
	m1.none = func(at time.Time) bool { return at.Minute()%10 != 0 } // one trade in ten minutes
	if n := len(m1.run("2026-12-15 20:59:00", nil)); n != 360 {
		t.Errorf("%d requests for thin M1 bars, want one per minute", n)
	}
	m1.want("the night after thin M1 bars", m1.run("2026-12-16 14:30:00", nil), "12-15 21:00", "12-15 21:01", "12-15 21:15")
}

func TestALateCorrectionOfAFundIsStored(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
	d.run("2026-12-15 20:36:00", nil)
	closes := func(name string, want map[string]float64) {
		t.Helper()
		for at, price := range want {
			if got := d.store.closes[utc(t, "2026-12-15 "+at+":00").Unix()]; got != price {
				t.Errorf("%s: the bar of %s closes at %v, want %v", name, at, got, price)
			}
		}
	}
	d.price = 504 // less than 1% away, so no other price basis
	d.run("2026-12-15 20:40:00", nil)
	closes("the next request", map[string]float64{"20:15": 500, "20:20": 504, "20:25": 504, "20:30": 504, "20:35": 504})
	d.run("2026-12-15 21:00:00", nil)
	d.price = 508
	d.run("2026-12-15 21:14:00", nil)
	closes("before the last request", map[string]float64{"20:55": 504})
	d.run("2026-12-15 21:15:00", nil)
	closes("the last request", map[string]float64{"20:40": 504, "20:45": 508, "20:50": 508, "20:55": 508})
}

func TestARestartAsksForAFundAtMostOnceMore(t *testing.T) {
	for _, c := range []struct{ name, start, next, quiet string }{
		{"by day", "2026-12-15 16:02:00", "2026-12-15 16:04:00", ""},
		{"by night", "2026-12-16 03:00:00", "2026-12-16 14:34:00", ""},
		{"by night after an empty last interval", "2026-12-16 03:00:00", "2026-12-16 14:34:00", "20:55"},
	} {
		d := newFundDay(t, "M5", 0, "2026-12-15 14:00:00")
		d.none = func(at time.Time) bool { return at.UTC().Format("15:04") == c.quiet }
		d.run(c.start, nil)
		before := stamps(d.stored())
		d.restart()
		if got := d.run(c.next, nil); len(got) != 1 {
			t.Errorf("%s: requests %v, want one", c.name, got)
		}
		if after := stamps(d.stored()); !slices.Equal(after, before) {
			t.Errorf("%s: %d stored bars before, %d after", c.name, len(before), len(after))
		}
	}
}

// Closed time does not count. A fund is stale while more than three of the newest bars of the running session are missing.
func TestAFundIsStaleByTradingTime(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
	quiet := utc(t, "2026-12-16 14:40:00")
	d.none = func(at time.Time) bool { return !at.Before(quiet) }
	d.run("2026-12-16 15:00:00", func() {
		want := d.clock.After(quiet.Add(20 * time.Minute)) // 14:35 is stored, and the bars of 14:40, 14:45, 14:50 and 14:55 ended
		if got := len(d.keeper.Health.Load().Stale) == 1; got != want {
			t.Errorf("stale at %s: %t", d.clock, got)
		}
	})
}

// The last four intervals of a session and the first three of the next one have no trade.
func TestAQuietEndOfASessionIsNoFault(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
	d.none = func(at time.Time) bool {
		return !at.Before(utc(t, "2026-12-15 20:40:00")) && at.Before(utc(t, "2026-12-16 14:45:00"))
	}
	d.run("2026-12-16 15:00:00", func() {
		if h := d.keeper.Health.Load(); len(h.Failing)+len(h.Stale) != 0 {
			t.Errorf("health at %s: %+v", d.clock, h)
		}
	})
}

func TestTheFirstLoadOfAThinFundFillsTheSignalWindow(t *testing.T) {
	for _, gran := range Timeframes("etf") {
		d := newFundDay(t, gran, 0, "2026-12-15 20:00:00")
		d.none = func(at time.Time) bool { return at.Unix()/int64(d.bar/time.Second)%2 == 0 }
		d.run("2026-12-15 20:01:00", nil)
		if n := len(d.stored()); n < SignalWindow {
			t.Errorf("%s: %d stored bars, want at least %d", gran, n, SignalWindow)
		}
	}
}

func TestAFundThatComesBackAfterTheCloseLoadsAtOnce(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
	d.run("2026-12-15 22:00:00", nil)
	d.store.vals["watchers"] = "ALP/SPY|M15"
	delete(d.store.bars, "ALP/SPY|M5")
	d.run("2026-12-15 22:01:00", nil) // one sweep between the removal and the return
	d.store.vals["watchers"] = "ALP/SPY|M5"
	d.want("the return", d.run("2026-12-16 14:30:00", nil), "12-15 22:02")
	d.complete("the return", barsBack("etf", d.bar, sessionSeed, d.clock), d.clock)
}

// The operator can remove a fund, add it and watch it again between two sweeps.
func TestAFundThatReturnsBetweenTwoSweepsKeepsNoMark(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
	d.run("2026-12-15 21:14:00", nil)
	d.price = 250 // the source applies a split
	d.run("2026-12-15 22:00:00", nil)
	if h := d.keeper.Health.Load(); !slices.Equal(h.Changed, []string{"ALP/SPY|M5"}) {
		t.Fatalf("health before the removal: %+v", h)
	}
	delete(d.store.bars, "ALP/SPY|M5")
	d.want("the return", d.run("2026-12-16 14:30:00", nil), "12-15 22:01")
	if h := d.keeper.Health.Load(); len(h.Changed) != 0 {
		t.Errorf("health after the return: %+v", h)
	}
	d.complete("the return", barsBack("etf", d.bar, sessionSeed, d.clock), d.clock)

	empty := newFundDay(t, "M5", 0, "2026-12-15 22:00:00")
	empty.none = func(time.Time) bool { return true }
	empty.want("a fund that never had a bar", empty.run("2026-12-16 14:30:00", nil), "12-15 22:00")
}

// No bar of the new basis is stored, whether the source changes its old bars before the session or late in it.
func TestASplitStoresNoBarOnTheNewBasis(t *testing.T) {
	open, night := utc(t, "2026-12-16 14:30:00"), utc(t, "2026-12-16 09:00:00")
	oneBar := func(at time.Time) bool {
		return !at.Before(utc(t, "2026-12-15 20:40:00")) && at.Before(utc(t, "2026-12-15 20:55:00"))
	}
	for _, factor := range []float64{0.5, 8} {
		for _, c := range []struct {
			name    string
			none    func(time.Time) bool
			applied time.Time // when the source also changes the bars before the split
		}{{"three common bars", nil, night}, {"one common bar", oneBar, night}, {"only new bars", nil, open.Add(4 * time.Hour)}} {
			for _, restarts := range []bool{false, true} {
				d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
				d.none = c.none
				d.factor = func(at time.Time) float64 {
					if at.Before(open) && d.clock.Before(c.applied) {
						return 1
					}
					return factor
				}
				d.run("2026-12-17 03:00:00", func() {
					for at, price := range d.store.closes {
						if price != 500 {
							t.Fatalf("%s, factor %v, restarts %t: the bar of %s is stored with %v", c.name, factor, restarts, time.Unix(at, 0).UTC(), price)
						}
					}
					h := d.keeper.Health.Load()
					if want := !d.clock.Before(open.Add(5*time.Minute)) && d.clock.After(c.applied); want && !slices.Equal(h.Changed, []string{"ALP/SPY|M5"}) || len(h.Failing) != 0 {
						t.Fatalf("%s, factor %v, restarts %t: health at %s: %+v", c.name, factor, restarts, d.clock, h)
					}
					if restarts && d.clock.Minute()%20 == 7 {
						d.restart()
					}
				})
				if newest := d.stored()[len(d.stored())-1]; !newest.Equal(utc(t, "2026-12-15 20:55:00")) {
					t.Errorf("%s, factor %v, restarts %t: the newest bar is %s", c.name, factor, restarts, newest)
				}
			}
		}
	}
}

func TestARealPriceChangeIsStored(t *testing.T) {
	open, corrected := utc(t, "2026-12-16 14:30:00"), utc(t, "2026-12-15 20:50:00")
	for _, c := range []struct {
		name          string
		old, new      float64 // the factors of one corrected bar and of each bar of the new session
		stored        string  // when the first bar of the session is stored
		before, after string  // the newest bar before and at that time
	}{
		{"a correction of one bar", 1.1, 1, "14:35", "12-15 20:55", "12-16 14:30"},
		{"a dividend", 1, 0.98, "14:35", "12-15 20:55", "12-16 14:30"},
		{"a gap of 20%", 1, 0.8, "14:35", "12-15 20:55", "12-16 14:30"},
		{"a jump of 40% down", 1, 0.6, "21:00", "12-15 20:55", "12-16 20:55"},
		{"a jump of 40% up", 1, 1.4, "21:00", "12-15 20:55", "12-16 20:55"},
	} {
		d := newFundDay(t, "M5", 0, "2026-12-15 20:00:00")
		d.factor = func(at time.Time) float64 {
			switch {
			case !at.Before(open):
				return c.new
			case at.Equal(corrected) && d.clock.After(open):
				return c.old
			}
			return 1
		}
		due := utc(t, "2026-12-16 "+c.stored+":00")
		newest := func() string { return d.stored()[len(d.stored())-1].UTC().Format("01-02 15:04") }
		d.run(due.Add(-time.Minute).Format(time.DateTime), nil)
		if got := newest(); got != c.before {
			t.Errorf("%s: the newest bar before %s is %s, want %s", c.name, c.stored, got, c.before)
		}
		d.run(due.Format(time.DateTime), nil)
		if got := newest(); got != c.after || d.store.closes[open.Unix()] != 500*c.new || d.store.closes[corrected.Unix()] != 500*c.old {
			t.Errorf("%s: the newest bar at %s is %s, want %s", c.name, c.stored, got, c.after)
		}
		if h := d.keeper.Health.Load(); len(h.Changed)+len(h.Failing) != 0 {
			t.Errorf("%s: health %+v", c.name, h)
		}
	}
}

// After an outage, the answer also holds a whole session on the old basis.
func TestASplitAfterAnOutageStoresNoBar(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-16 16:00:00")
	d.keep("2026-12-14 14:30:00", "2026-12-14 21:00:00")
	d.factor = func(at time.Time) float64 {
		if at.Before(utc(t, "2026-12-16 14:30:00")) {
			return 1
		}
		return 0.5
	}
	d.run("2026-12-16 20:59:00", nil)
	d.complete("the split day", utc(t, "2026-12-14 14:30:00"), utc(t, "2026-12-14 21:00:00"))
}

func TestTheBasisChangesByOneCommonFactor(t *testing.T) {
	for _, c := range []struct {
		factors []float64
		want    bool
	}{
		{nil, false}, {[]float64{1.39}, false}, {[]float64{1.4}, true}, {[]float64{0.72}, false}, {[]float64{0.71}, true},
		{[]float64{1.009, 1.009}, false}, {[]float64{1.011, 1.011}, true}, {[]float64{0.991, 0.991}, false}, {[]float64{0.989, 0.989}, true},
		{[]float64{0.5, 0.502, 0.501}, true}, {[]float64{0.5, 0.503, 0.5}, true}, {[]float64{0.5, 1}, false},
		{[]float64{8, 8.1, 7.9}, true}, {[]float64{1.2, 1.21}, false},
	} {
		stored, rows := []Candle{flat(bar(-1))}, []Candle{flat(bar(9))} // neither is a common bar
		for i, f := range c.factors {
			old := flat(bar(i))
			stored = append(stored, old)
			old.Close *= f
			rows = append(rows, old)
		}
		if got := basisChanged(stored, rows); got != c.want {
			t.Errorf("%v: %t, want %t", c.factors, got, c.want)
		}
	}
}

// slowSource answers each request after the time took, or never when it is 0. It writes the instrument into asked.
type slowSource struct {
	id    string
	took  time.Duration
	asked *[]string
}

func (s slowSource) Info() SourceInfo                 { return SourceInfo{ID: s.id} }
func (slowSource) Delay(string) (time.Duration, bool) { return 0, true }
func (s slowSource) Bars(ctx context.Context, in Instrument, _ string, _ int, _ time.Time) ([]Candle, error) {
	*s.asked = append(*s.asked, in.Symbol)
	var answer <-chan time.Time
	if s.took > 0 {
		answer = time.After(s.took)
	}
	select {
	case <-answer:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (slowSource) Quote(context.Context, Instrument) (Price, error) { return Price{}, nil }

// minuteSource is oanda with a fault after the time took, so the keeper asks it in each tick. It keeps the times.
type minuteSource struct {
	took time.Duration
	at   *[]string
}

func (minuteSource) Info() SourceInfo                   { return SourceInfo{ID: SourceOanda} }
func (minuteSource) Delay(string) (time.Duration, bool) { return 0, true }
func (s minuteSource) Bars(context.Context, Instrument, string, int, time.Time) ([]Candle, error) {
	*s.at = append(*s.at, time.Now().UTC().Format("15:04:05"))
	time.Sleep(s.took)
	return nil, errors.New("down")
}
func (minuteSource) Quote(context.Context, Instrument) (Price, error) { return Price{}, nil }

func TestSlowNewSourcesNeverHoldUpOanda(t *testing.T) {
	for _, took := range []time.Duration{0, 31 * time.Second} {
		t.Run("oanda takes "+took.String(), func(t *testing.T) { slowNewSources(t, took) })
	}
}

func slowNewSources(t *testing.T, took time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		watched, slow := []string{"XAU/USD|M1"}, []string{"XAU/USD|M1"}
		for i := range 10 {
			watched = append(watched, fmt.Sprintf("ALP/X%d|M1", i), fmt.Sprintf("MAS/X%d|M1", i))
			slow = append(slow, fmt.Sprintf("ALP/X%d|M1", i))
		}
		d := testutil.RowDB(func(q string, args []driver.NamedValue) []driver.Value {
			if len(args) == 0 { // the read of the switch of oanda
				return nil
			}
			switch symbol, _ := args[0].Value.(string); symbol[:3] {
			case "ALP":
				return []driver.Value{SourceAlpaca, symbol, "etf"}
			case "MAS":
				return []driver.Value{SourceMassive, symbol, "stock"}
			}
			return nil
		})
		defer d.Close()
		var ticks, asked []string
		k := &Keeper{Store: newStore(map[string]any{"watchers": strings.Join(watched, ",")}), Log: slog.New(slog.DiscardHandler), Health: &FeedHealth{},
			// three answers of 9.6 s fit into 30 s, but after 31 s of oanda they would end after the next tick is due
			Feeds: NewFeeds(d, minuteSource{took, &ticks}, slowSource{SourceAlpaca, 0, &asked}, slowSource{SourceMassive, 9600 * time.Millisecond, &asked})}
		time.Sleep(time.Until(time.Date(2000, 1, 3, 15, 0, 0, 0, time.UTC))) // a session
		ctx, cancel := context.WithCancel(t.Context())
		go k.Run(ctx)
		var want []string
		for i := range 12 {
			want = append(want, fmt.Sprintf("15:%02d:05", i))
			time.Sleep(time.Minute)
			if h := k.Health.Load(); h.At.Sub(h.Started) > min(took+newSourcesTime, newSourcesEnd) {
				t.Errorf("the sweep of %s took %s", h.Started, h.At.Sub(h.Started))
			}
		}
		h := k.Health.Load()
		cancel()
		synctest.Wait()
		if !slices.Equal(ticks, want) {
			t.Errorf("oanda is asked at %v, want %v", ticks, want)
		}
		if len(asked) < 20 {
			t.Fatalf("%d requests to the new sources, want each of the 20 pairs", len(asked))
		}
		if first := slices.Compact(slices.Sorted(slices.Values(asked[:20]))); len(first) != 20 {
			t.Errorf("a pair is asked again before each one had its turn: %v", asked)
		}
		// a pair that waits keeps its fault
		if got := slices.Sorted(slices.Values(h.Failing)); !slices.Equal(got, slices.Sorted(slices.Values(slow))) {
			t.Errorf("failing %v, want %v", got, slow)
		}
	})
}

// brokenFund is a store that cannot read the newest bar of a fund.
type brokenFund struct{ *fakeStore }

func (s brokenFund) Newest(ctx context.Context, inst, gran string) (time.Time, bool, error) {
	if strings.HasPrefix(inst, "ALP/") {
		return time.Time{}, false, errors.New("no read")
	}
	return s.fakeStore.Newest(ctx, inst, gran)
}

// oanda takes 50 s of each tick, so no new source gets a request.
func TestAFundThatWaitsInEveryTickBecomesStale(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testutil.RowDB(func(_ string, args []driver.NamedValue) []driver.Value {
			if len(args) > 0 && args[0].Value == "ALP/SPY" {
				return []driver.Value{SourceAlpaca, "SPY", "etf"}
			}
			return nil
		})
		defer d.Close()
		var ticks []string
		feeds := NewFeeds(d, minuteSource{50 * time.Second, &ticks}, fund{bars: func(context.Context, int, time.Time) ([]Candle, error) {
			t.Error("the fund is asked")
			return nil, nil
		}})
		store := newStore(map[string]any{"watchers": "XAU/USD|M1,ALP/SPY|M5"})
		store.bars["ALP/SPY|M5"] = []time.Time{time.Date(2000, 1, 3, 14, 30, 0, 0, time.UTC)}
		newKeeper := func(s Store) *Keeper {
			return &Keeper{Store: s, Feeds: feeds, Log: slog.New(slog.DiscardHandler), Health: &FeedHealth{}}
		}
		k := newKeeper(store)
		check := func(name string, k *Keeper, hour, minute int, failing, stale []string) {
			t.Helper()
			time.Sleep(time.Until(time.Date(2000, 1, 3, hour, minute, 5, 0, time.UTC)))
			tick(t, k)
			if h := k.Health.Load(); !slices.Equal(h.Failing, append([]string{"XAU/USD|M1"}, failing...)) || !slices.Equal(h.Stale, stale) {
				t.Errorf("%s: failing %v, stale %v, want %v and %v", name, h.Failing, h.Stale, failing, stale)
			}
		}
		pair := []string{"ALP/SPY|M5"}
		check("three missing bars", k, 14, 50, nil, nil)
		check("four missing bars", k, 14, 55, nil, pair)
		check("a new keeper", newKeeper(store), 14, 56, nil, pair)
		check("a failed store read", newKeeper(brokenFund{store}), 14, 57, pair, nil)
		check("after the close", k, 21, 0, nil, nil)
		store.vals["watchers"] = "XAU/USD|M1,ALP/SPY|H1"
		check("a timeframe that a fund never has", newKeeper(store), 21, 1, []string{"ALP/SPY|H1"}, nil)
	})
}

func TestABotKeyAloneCausesNoRequestToANewSource(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 16:00:00")
	d.store.vals["watchers"] = "ALP/QQQ|M5"
	d.store.vals["bot"] = map[string]any{"bots": map[string]any{"ALP/SPY|M5": map[string]any{"enabled": false}}}
	d.want("the watched pair", d.run("2026-12-15 16:01:00", nil), "12-15 16:00")
	if len(d.store.bars["ALP/QQQ|M5"]) == 0 || len(d.stored()) != 0 {
		t.Errorf("%d bars of the watched pair and %d of the bot key", len(d.store.bars["ALP/QQQ|M5"]), len(d.stored()))
	}
}

func TestTheTimeOfTheLastGoodAnswerIsWallTime(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 16:02:00")
	d.clock = time.Now().Add(time.Until(d.clock)) // the same time, with the monotonic reading of the real clock
	tick(t, d.keeper)
	// == also compares the monotonic reading, which Round(0) drops
	if asked := d.keeper.sessions["ALP/SPY|M5"].asked; asked.IsZero() || asked != asked.Round(0) {
		t.Errorf("asked is %s, want a time without a monotonic reading", asked)
	}
}

func TestAFundWithATimeframeThatItNeverHasFailsWithoutARequest(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 16:00:00")
	d.store.vals["watchers"] = "ALP/SPY|H1"
	d.want("H1", d.run("2026-12-15 16:02:00", nil))
	if h := d.keeper.Health.Load(); !slices.Equal(h.Failing, []string{"ALP/SPY|H1"}) {
		t.Errorf("health %+v", h)
	}
}
