package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// tape is a test source whose longer bars consist of its minutes. The minute that starts k minutes after 12:50 UTC has the
// open k, the high k+3, the low k-2, the close k+1 and the volume 1, so the minute of 14:30 has the open 100. The test
// changes a field only while no read goes on.
type tape struct {
	trade   string // the time of the newest trade on the first day, or "" without a trade
	price   float64
	late    time.Time // until then, no answer except M1 holds the bar that ends at lateEnd
	lateEnd time.Time
	minutes string // what the M1 read does: "" works, "fails", "empty" or "slow"
	reads   int    // the M1 reads
}

func (*tape) Info() marketdata.SourceInfo             { return marketdata.SourceInfo{ID: marketdata.SourceAlpaca} }
func (*tape) Delay(string) (time.Duration, bool)      { return 0, true }
func (s *tape) set(trade string, price float64) *tape { s.trade, s.price = trade, price; return s }

func (s *tape) Quote(context.Context, marketdata.Instrument) (marketdata.Price, error) {
	return marketdata.Price{Time: "2000-01-03T" + s.trade + "Z", Mid: s.price}, nil
}

func (s *tape) Bars(_ context.Context, _ marketdata.Instrument, gran string, _ int, from time.Time) (out []marketdata.Candle, err error) {
	if gran == "M1" {
		s.reads++
		switch s.minutes {
		case "fails":
			return nil, errors.New("down")
		case "empty":
			return nil, nil
		case "slow":
			time.Sleep(3 * time.Second)
		}
	}
	step, err := domain.GranularityDuration(gran)
	for at := from.UTC(); !at.After(time.Now()); at = at.Add(step) {
		if gran != "M1" && at.Add(step).Equal(s.lateEnd) && time.Now().Before(s.late) {
			continue
		}
		first, n := float64(at.Hour()*60+at.Minute()-770), step.Minutes()
		out = append(out, marketdata.Candle{Time: at, Open: first, High: first + n + 2, Low: first - 2, Close: first + n, Volume: n})
	}
	return out, err
}

// chartEnd is the start of the newest finished bar of a live answer, then each unfinished bar with its start, open, high,
// low, close and volume.
func chartEnd(t *testing.T, get func(path string) (int, string), query string) string {
	t.Helper()
	code, body := get("alp-spy/live?granularity=" + query)
	var a liveAnswer
	if err := json.Unmarshal([]byte(body), &a); err != nil || code != 200 || len(a.Candles) != liveWindow {
		t.Fatalf("%s at %s: %d %.300s", query, time.Now().UTC(), code, body)
	}
	finished, open := "", ""
	for _, c := range a.Candles {
		if start := c.Time[11:16]; c.Complete {
			if finished = start; open != "" {
				t.Errorf("%s: a finished bar after%s", query, open)
			}
		} else {
			open += fmt.Sprintf(" | %s %v %v %v %v %v", start, c.Open, c.High, c.Low, c.Close, c.Volume)
		}
	}
	return finished + open
}

func (s *tape) expect(t *testing.T, get func(path string) (int, string), query, want string) {
	t.Helper()
	if got := chartEnd(t, get, query); got != want {
		t.Errorf("%s at %s: got %s, want %s", query, time.Now().UTC().Format(time.TimeOnly), got, want)
	}
}

func TestThePageOfAFundEndsWithTheUnfinishedBar(t *testing.T) {
	for _, c := range []struct {
		name, trade string
		want        map[string]string
	}{
		{"a trade of the running minute", "15:32:10", map[string]string{
			"M1": "15:31 | 15:32 162 170 162 170 0", "M5": "15:25 | 15:30 160 170 158 170 2",
			"M15": "15:15 | 15:30 160 170 158 170 2", "M30": "15:00 | 15:30 160 170 158 170 2"}},
		{"a trade that a finished minute holds", "15:31:40", map[string]string{
			"M1": "15:31", "M5": "15:25 | 15:30 160 164 158 162 2"}},
	} {
		synctest.Test(t, func(t *testing.T) {
			source := (&tape{}).set(c.trade, 170)
			get, again := memoryServer(t, source), memoryServer(t, source) // the second one is the api after a restart
			sleepUntil(15, 32, 21)
			for frame, want := range c.want {
				source.expect(t, get, frame, want)
				source.expect(t, again, frame, want)
				finished, _, _ := strings.Cut(want, " ")
				source.expect(t, get, frame+"&tile=1", finished)
			}
		})
	}
}

func TestTheUnfinishedBarStaysUntilItsFinishedBarCanBeRead(t *testing.T) {
	for _, late := range []bool{false, true} {
		for frame, c := range map[string]struct {
			n               int // minutes of a bar
			first           int // open of the bar that ends at 16:00
			finished, start string
		}{"M5": {5, 185, "15:50", "15:55"}, "M15": {15, 175, "15:30", "15:45"}, "M30": {30, 160, "15:00", "15:30"}} {
			synctest.Test(t, func(t *testing.T) {
				source := (&tape{lateEnd: firstDay(16, 0, 0)}).set("15:59:40", 200)
				if late {
					source.late = firstDay(16, 2, 0)
				}
				get := memoryServer(t, source)
				bar := func(high, end, minutes int) string {
					return fmt.Sprintf("%s | %s %d %d %d %d %d", c.finished, c.start, c.first, high, c.first-2, end, minutes)
				}
				sleepUntil(15, 59, 50)
				source.expect(t, get, frame, bar(200, 200, c.n-1))
				sleepUntil(16, 0, 3)
				source.set("16:00:01", 201)
				source.expect(t, get, frame, bar(191, 189, c.n-1))
				sleepUntil(16, 0, 18)
				before := c.start
				if late {
					before = bar(192, 190, c.n)
				}
				source.expect(t, get, frame, before+" | 16:00 190 201 190 201 0")
				sleepUntil(16, 2, 18)
				source.set("16:02:10", 202)
				source.expect(t, get, frame, c.start+" | 16:00 190 202 188 202 2")
			})
		}
	}
}

func TestTheLastBarOfASessionStaysUntilItsFinishedBarCanBeRead(t *testing.T) {
	const last, late = "20:50 | 20:55 485 491 483 489 4", "20:50 | 20:55 485 492 483 490 5"
	for _, c := range []struct {
		until                    time.Time // when the finished bar comes
		at210006, at210206, at22 string
	}{
		{time.Time{}, "20:55", "20:55", "20:55"},
		{firstDay(21, 1, 0), late, "20:55", "20:55"},
		{firstDay(21, 3, 0), late, late, late}, // after the last retry
	} {
		synctest.Test(t, func(t *testing.T) {
			source := (&tape{late: c.until, lateEnd: firstDay(21, 0, 0)}).set("20:59:40", 500)
			get := memoryServer(t, source)
			sleepUntil(20, 59, 50)
			source.expect(t, get, "M5", "20:50 | 20:55 485 500 483 500 4")
			for _, step := range []struct {
				hour, minute, second int
				want                 string
			}{{21, 0, 3, last}, {21, 0, 6, c.at210006}, {21, 2, 6, c.at210206}, {22, 0, 0, c.at22},
				{38, 31, 6, c.at22 + " | 14:30 100 103 98 101 1"}, {38, 35, 6, "14:30"}} { // the next session
				sleepUntil(step.hour, step.minute, step.second)
				source.expect(t, get, "M5", step.want)
			}
		})
	}
}

func TestNoUnfinishedBarBeforeTheFirstTradeOfASession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := (&tape{}).set("14:28:00", 99)
		get := memoryServer(t, source)
		check := func(m1, m5 string) {
			t.Helper()
			source.expect(t, get, "M1", "20:59"+m1)
			source.expect(t, get, "M5", "20:55"+m5)
		}
		for _, second := range []int{1, 7, 40} {
			sleepUntil(14, 30, second)
			check("", "")
		}
		// the close of the last session is no open of this one
		sleepUntil(14, 30, 50)
		source.set("14:30:45", 105)
		check(" | 14:30 105 105 105 105 0", " | 14:30 105 105 105 105 0")
	})
}

func TestAFailedReadOfTheMinutesGivesNoUnfinishedBar(t *testing.T) {
	type step struct {
		minute, second int
		fails          bool
		want           string
	}
	const none, next = "15:25", "15:25 | 15:30 160 165 158 163 3"
	// a page asks again 8 s after a failed read, and the kept window of a good read does not count
	soon := []step{{32, 21, true, none}, {32, 30, false, "15:25 | 15:30 160 170 158 170 2"}, {33, 6, true, none}, {33, 15, false, next}}
	for fault, steps := range map[string][]step{
		"fails": soon,
		"slow":  soon,
		// after an empty answer, a page asks again when the next minute is due
		"empty": {{32, 21, true, none}, {32, 30, false, none}, {33, 6, false, next}, {34, 6, true, none}},
	} {
		synctest.Test(t, func(t *testing.T) {
			source := (&tape{}).set("15:32:10", 170)
			get := memoryServer(t, source)
			for _, step := range steps {
				sleepUntil(15, step.minute, step.second)
				synctest.Wait()
				source.minutes = ""
				if step.fails {
					source.minutes = fault
				}
				source.expect(t, get, "M5", step.want)
			}
		})
	}
}

func TestAPageWithoutMinutesAsksForThemAtMostOncePerMinute(t *testing.T) {
	for _, c := range []struct {
		name        string
		hour, reads int
	}{
		{"in a session", 15, 13}, // at 15:00:10 and then in each minute
		{"at night", 22, 7},      // every 2 minutes
	} {
		synctest.Test(t, func(t *testing.T) {
			source := (&tape{minutes: "empty"}).set("14:30:10", 170)
			get := memoryServer(t, source)
			sleepUntil(c.hour, 0, 10)
			for range 50 { // 12 minutes
				chartEnd(t, get, "M5")
				time.Sleep(15 * time.Second)
			}
			if source.reads != c.reads {
				t.Errorf("%s: %d M1 reads, want %d", c.name, source.reads, c.reads)
			}
		})
	}
}

// The stored bars of a watched pair come first, and the page stores none.
func TestTheStoredBarsOfAFundEndWithTheUnfinishedBar(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := queue.NewDB(testutil.DB(t))
		addInstrument(t, st.DB, spy)
		testutil.StoreSettings(t, st.DB, map[string]any{"watchers": spy.Symbol + "|M5"})
		sleepUntil(15, 32, 21)
		source := (&tape{}).set("15:32:10", 170)
		feeds := marketdata.NewFeeds(st.DB, source)
		bars, err := feeds.Bars(t.Context(), time.Now(), spy.Symbol, "M5", liveWindow, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := marketdata.Upsert(t.Context(), st.DB, spy.Symbol, "M5", bars); err != nil || n != liveWindow {
			t.Fatal(n, err)
		}
		h := New(Config{Feeds: feeds}, st, slog.New(slog.DiscardHandler)).Handler()
		get := func(path string) (int, string) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/instruments/"+path, nil))
			if !strings.Contains(w.Body.String(), `"source":"store"`) {
				t.Errorf("%s does not answer from the store: %.300s", path, w.Body)
			}
			return w.Code, w.Body.String()
		}
		source.expect(t, get, "M5", "15:25 | 15:30 160 170 158 170 2")
		source.expect(t, get, "M5&tile=1", "15:25")
		var stored int
		if err := st.DB.QueryRow(`SELECT count(*) FROM candles`).Scan(&stored); err != nil || stored != liveWindow {
			t.Errorf("%d stored bars, %v, want %d", stored, err, liveWindow)
		}
	})
}
