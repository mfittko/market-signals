package marketdata

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"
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
			if out = append(out, Candle{Time: at, Open: d.price, High: d.price, Low: d.price, Close: d.price}); len(out) == d.most {
				break
			}
		}
		return out, nil
	}}
	d.keeper = &Keeper{Store: d.store, Feeds: fundFeeds(d.t, source), Log: slog.New(slog.DiscardHandler), NewSources: true,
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
	seed.complete("the first load", barsBack("etf", seed.bar, seedBars, seed.clock), seed.clock)
	if n := len(seed.stored()); n != seedBars {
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
	d.price = 510
	d.run("2026-12-15 20:40:00", nil)
	closes("the next request", map[string]float64{"20:15": 500, "20:20": 510, "20:25": 510, "20:30": 510, "20:35": 510})
	d.run("2026-12-15 21:00:00", nil)
	d.price = 520
	d.run("2026-12-15 21:14:00", nil)
	closes("before the last request", map[string]float64{"20:55": 510})
	d.run("2026-12-15 21:15:00", nil)
	closes("the last request", map[string]float64{"20:40": 510, "20:45": 520, "20:50": 520, "20:55": 520})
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

// Closed time does not count. A fund is stale while more than three of the newest session bars are missing.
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

func TestTheTimeOfTheLastGoodAnswerIsWallTime(t *testing.T) {
	d := newFundDay(t, "M5", 0, "2026-12-15 16:02:00")
	d.clock = time.Now().Add(time.Until(d.clock)) // the same time, with the monotonic reading of the real clock
	tick(t, d.keeper)
	// == also compares the monotonic reading, which Round(0) drops
	if asked := d.keeper.asked["ALP/SPY|M5"]; asked.IsZero() || asked != asked.Round(0) {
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
