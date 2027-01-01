package api

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// clockSource is a test source on the machine clock. It answers after hold, or ends with its context when hold is below 0.
type clockSource struct {
	id            string
	every         time.Duration // QuoteEvery; 0 is a minute
	hold          atomic.Int64
	empty         atomic.Bool // Bars answers without a bar
	closing       time.Time   // until then, Bars leaves out the last bar of the first session
	err           error
	bars, quotes  atomic.Int32
	minutes       atomic.Int32 // the M1 windows, which bars does not count
	bid, ask, gap *float64
}

func (s *clockSource) Info() marketdata.SourceInfo {
	return marketdata.SourceInfo{ID: s.id, QuoteEvery: cmp.Or(s.every, time.Minute)}
}
func (*clockSource) Delay(string) (time.Duration, bool) { return 0, true }

func (s *clockSource) wait(ctx context.Context) error {
	hold := time.Duration(s.hold.Load())
	if hold < 0 {
		hold = time.Hour
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(hold):
		return s.err
	}
}

func (s *clockSource) Bars(ctx context.Context, _ marketdata.Instrument, gran string, count int, _ time.Time) ([]marketdata.Candle, error) {
	if gran == "M1" {
		s.minutes.Add(1)
	} else {
		s.bars.Add(1)
	}
	if err := s.wait(ctx); err != nil {
		return nil, err
	}
	if s.empty.Load() {
		return nil, nil
	}
	step, err := domain.GranularityDuration(gran)
	bars := closedBars(500, step, count, time.Now().UTC().Truncate(step)) // the newest one is not finished
	if time.Now().Before(s.closing) {
		bars = slices.DeleteFunc(bars, func(b marketdata.Candle) bool { return b.Time.Equal(firstDay(21, 0, 0).Add(-step)) })
	}
	return bars, err
}

func (s *clockSource) Quote(ctx context.Context, _ marketdata.Instrument) (marketdata.Price, error) {
	s.quotes.Add(1)
	return marketdata.Price{OK: true, Time: time.Now().UTC().Format(time.RFC3339), Mid: 500.5, Bid: s.bid, Ask: s.ask, Spread: s.gap}, s.wait(ctx)
}

// memoryServer has the instrument of each address and no stored bar. Its store refuses each write.
func memoryServer(t *testing.T, sources ...marketdata.Source) func(path string) (int, string) {
	call := memoryAPI(t, sources...)
	return func(path string) (int, string) { return call("GET", "instruments/"+path) }
}

func memoryInstruments(t *testing.T) *sql.DB {
	d := testutil.RowDB(func(q string, args []driver.NamedValue) []driver.Value {
		switch {
		case strings.Contains(q, "SELECT symbol FROM instruments"):
			return []driver.Value{strings.ToUpper(strings.Replace(args[0].Value.(string), "-", "/", 1))}
		case strings.Contains(q, "SELECT source") && strings.HasPrefix(args[0].Value.(string), "ALP/"):
			return []driver.Value{marketdata.SourceAlpaca, strings.TrimPrefix(args[0].Value.(string), "ALP/"), "etf"}
		}
		return nil
	})
	t.Cleanup(func() { d.Close() })
	return d
}

func memoryAPI(t *testing.T, sources ...marketdata.Source) func(method, path string) (int, string) {
	d := memoryInstruments(t)
	h := New(Config{Feeds: marketdata.NewFeeds(d, sources...)}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler()
	return func(method, path string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "http://localhost/api/v1/"+path, nil))
		return w.Code, w.Body.String()
	}
}

// firstDay is a UTC time on the first trading day of the clock of synctest, which starts on a Saturday. The session of
// that Monday is from 14:30 to 21:00.
func firstDay(hour, minute, second int) time.Time {
	return time.Date(2000, 1, 3, hour, minute, second, 0, time.UTC)
}

func sleepUntil(hour, minute, second int) { time.Sleep(time.Until(firstDay(hour, minute, second))) }

func TestAnUnwatchedFundIsReadOnlyWhenABarIsDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &clockSource{id: marketdata.SourceAlpaca}
		for _, c := range []struct {
			name                  string
			hour, minute          int
			bars, minutes, quotes int32
			price                 int
			last                  string
		}{
			// M5 at 15:00:10, 15:05:10 and 15:10:10, and for the page M1 in each minute
			{"in a session", 15, 0, 3, 13, 13, 200, "2000-01-03T15:05:00"},
			{"at night", 22, 0, 1, 1, 0, 502, "2000-01-03T20:55:00"},
		} {
			get := memoryServer(t, source) // as after a start of the program
			source.bars.Store(0)
			source.minutes.Store(0)
			source.quotes.Store(0)
			sleepUntil(c.hour, c.minute, 10)
			var body string
			for range 50 { // 12 minutes
				for _, path := range []string{"alp-spy/live?granularity=M5", "alp-spy/live?granularity=M5&tile=1"} {
					code := 0
					if code, body = get(path); code != 200 || strings.Contains(body, `"complete":false`) != (c.price == 200 && !strings.Contains(path, "tile")) || !strings.Contains(body, `"source":"provider"`) {
						t.Fatalf("%s %s: %d %.200s", c.name, path, code, body)
					}
				}
				if code, body := get("alp-spy/price"); code != c.price || strings.Contains(body, `"code":"market_closed"`) != (code == 502) {
					t.Fatalf("%s: price %d %s", c.name, code, body)
				}
				time.Sleep(15 * time.Second)
			}
			if source.bars.Load() != c.bars || source.minutes.Load() != c.minutes || source.quotes.Load() != c.quotes || !strings.Contains(body, c.last) {
				t.Errorf("%s: %d reads, %d of M1 and %d prices, want %d, %d and %d, with the bar %s", c.name, source.bars.Load(), source.minutes.Load(), source.quotes.Load(), c.bars, c.minutes, c.quotes, c.last)
			}
		}
	})
}

func TestTheAnswerOfAClosedMarketHoldsItsLastPrice(t *testing.T) {
	const closed = `{"code":"market_closed","error":"the market is closed"`
	synctest.Test(t, func(t *testing.T) {
		source, broken := &clockSource{id: marketdata.SourceAlpaca}, &clockSource{id: marketdata.SourceAlpaca}
		source.hold.Store(int64(2 * time.Second))
		broken.empty.Store(true)
		get, without := memoryServer(t, source), memoryServer(t, broken)
		sleepUntil(22, 0, 10)
		check := func(get func(string) (int, string), want string) {
			t.Helper()
			if code, body := get("alp-spy/price"); code != 502 || strings.TrimSpace(body) != closed+want {
				t.Fatalf("at %s: %d %s, want %s", time.Now().UTC(), code, body, closed+want)
			}
		}
		check(get, "}") // the first read of the bars is slower than the route
		check(without, "}")
		time.Sleep(2 * time.Second)
		check(without, "}")
		for time.Until(firstDay(38, 29, 0)) > 0 { // the next session starts at 14:30
			check(get, `,"last":{"mid":`+lastClose(t, get)+`,"time":"2000-01-03T21:00:00Z"}}`)
			time.Sleep(time.Minute)
		}
		if bars, quotes := source.bars.Load(), source.quotes.Load(); bars != 1 || quotes != 0 {
			t.Errorf("%d reads of the bars and %d of the price, want 1 and 0", bars, quotes)
		}
	})
}

// lastClose is the close of the newest bar that a small chart gets.
func lastClose(t *testing.T, get func(path string) (int, string)) string {
	t.Helper()
	_, body := get("alp-spy/live?granularity=M5&tile=1")
	var a liveAnswer
	if err := json.Unmarshal([]byte(body), &a); err != nil || len(a.Candles) == 0 {
		t.Fatalf("no bars: %.200s", body)
	}
	return strconv.FormatFloat(a.Candles[len(a.Candles)-1].Close, 'f', -1, 64)
}

func TestAHangingSourceHoldsUpNoMarketOfOanda(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oanda, fund := &clockSource{id: marketdata.SourceOanda}, &clockSource{id: marketdata.SourceAlpaca}
		fund.hold.Store(-1)
		get := memoryServer(t, oanda, fund)
		sleepUntil(15, 0, 10)
		var funds, markets sync.WaitGroup
		for i := range 4 {
			for _, path := range []string{"live?granularity=M5", "live?granularity=M15&tile=1", "price"} {
				funds.Go(func() {
					start := time.Now()
					code, body := get(fmt.Sprintf("alp-f%d/%s", i, path))
					if took := time.Since(start); code < 500 || took > time.Second {
						t.Errorf("fund %d %s: %d %s after %s", i, path, code, body, took)
					}
				})
			}
		}
		synctest.Wait() // all funds hang now
		if n := fund.bars.Load(); n != newSourceReads {
			t.Errorf("%d window reads of a new source at the same time, want %d", n, newSourceReads)
		}
		start := time.Now()
		for i := range 18 {
			for _, path := range []string{"live?granularity=M5", "live?granularity=M15&tile=1", "price"} {
				markets.Go(func() {
					if code, body := get(fmt.Sprintf("t%d-usd/%s", i, path)); code != 200 || time.Since(start) != 0 {
						t.Errorf("market %d %s: %d %.200s after %s", i, path, code, body, time.Since(start))
					}
				})
			}
		}
		markets.Wait()
		funds.Wait()
		// the first price fails after 5 s, and a minute later the next request leaves
		for fund.quotes.Store(0); time.Since(start) < 64*time.Second; time.Sleep(2 * time.Second) {
			if code, body := get("alp-f0/price"); code != 502 || !strings.Contains(body, `{"error":"timeout"}`) {
				t.Errorf("price: %d %s", code, body)
			}
		}
		if n := fund.quotes.Load(); n != 0 {
			t.Errorf("%d more requests within a minute after a failed price", n)
		}
	})
}

func TestTheNextPollGetsTheResultOfASlowSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &clockSource{id: marketdata.SourceAlpaca}
		source.hold.Store(int64(2 * time.Second))
		get := memoryServer(t, source)
		sleepUntil(15, 0, 10)
		// at 0, 0.9, 2.8 and 4.7 s. The first one waits for the price, and the window starts after it, at 0.9 s.
		for i, want := range []int{503, 503, 200, 200} {
			code, body := get("alp-spy/live?granularity=M5")
			synctest.Wait()
			if loading := strings.Contains(body, `"code":"candles_loading"`); code != want || loading != (code == 503) || source.bars.Load() != 1 {
				t.Errorf("poll %d: %d %.200s after %d reads", i, code, body, source.bars.Load())
			}
			if i > 0 {
				time.Sleep(time.Second)
			}
		}
		// while the next bar is loaded, and also after a failed read, the last good window shows
		sleepUntil(15, 5, 5)
		source.hold.Store(-1)
		for _, wait := range []time.Duration{0, 11 * time.Second, 8 * time.Second} {
			time.Sleep(wait)
			if code, body := get("alp-spy/live?granularity=M5"); code != 200 {
				t.Errorf("%s later: %d %.200s", wait, code, body)
			}
		}
		synctest.Wait()
		if n := source.bars.Load(); n != 3 { // the second read failed at 15:05:16, and a page asks again 8 s later
			t.Errorf("%d reads, want 3", n)
		}
		time.Sleep(10 * time.Second) // the last read ends
	})
}

// The route says that the candles load only while the first read goes on. Its end without a bar is a fault.
func TestAFailedFirstReadIsNoLongerLoading(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &clockSource{id: marketdata.SourceAlpaca}
		source.hold.Store(-1)
		get := memoryServer(t, source, &clockSource{id: marketdata.SourceOanda, err: errors.New("down")})
		sleepUntil(15, 0, 10)
		start := time.Now()
		for _, c := range []struct {
			after   time.Duration
			loading bool
		}{{0, true}, {6 * time.Second, true}, {11 * time.Second, false}} { // the read ends after 10 s
			time.Sleep(time.Until(start.Add(c.after)))
			for _, path := range []string{"alp-spy/live?granularity=M5&tile=1", "alp-spy/live?granularity=M5"} {
				code, body := get(path)
				if code != 503 || strings.Contains(body, `"code":"candles_loading"`) != c.loading || strings.Contains(body, "could not be loaded") == c.loading {
					t.Errorf("%s after %s: %d %s", path, c.after, code, body)
				}
			}
		}
		if n := source.bars.Load(); n != 1 {
			t.Errorf("%d reads, want 1", n)
		}
		if code, body := get("xau-usd/live?granularity=M5&tile=1"); code != 503 || strings.Contains(body, `"code"`) {
			t.Errorf("a market of today: %d %s", code, body)
		}
	})
}

func TestAFundHasNoHours(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &clockSource{id: marketdata.SourceAlpaca}
		get := memoryServer(t, source)
		for _, path := range []string{"alp-spy/live?granularity=H1", "alp-spy/live?granularity=H4&tile=1"} {
			if code, body := get(path); code != 400 || !strings.Contains(body, `"code":"no_timeframe"`) || !strings.Contains(body, "choose M1, M5, M15 or M30") {
				t.Errorf("%s: %d %s", path, code, body)
			}
		}
		if n := source.bars.Load(); n != 0 {
			t.Errorf("%d requests for a timeframe that a fund does not have", n)
		}
	})
}

func TestAnEmptyAnswerOfANewSourceIsAFailedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &clockSource{id: marketdata.SourceAlpaca}
		get := memoryServer(t, source)
		const page, tile = "alp-spy/live?granularity=M5", "alp-spy/live?granularity=M5&tile=1"
		for _, c := range []struct {
			minute, second int
			path           string
			empty          bool
			code           int
			reads          int32
			last           string
		}{
			{0, 10, page, true, 503, 1, ""},
			{0, 18, page, false, 200, 2, "2000-01-03T14:55:00"},
			{5, 5, page, true, 200, 3, "2000-01-03T14:55:00"}, // the last good window stays
			{5, 12, page, true, 200, 3, "2000-01-03T14:55:00"},
			{5, 13, page, true, 200, 4, "2000-01-03T14:55:00"}, // 8 s after the empty answer
			{7, 12, tile, false, 200, 4, "2000-01-03T14:55:00"},
			{7, 13, tile, false, 200, 5, "2000-01-03T15:00:00"}, // 2 minutes after the empty answer
		} {
			sleepUntil(15, c.minute, c.second)
			source.empty.Store(c.empty)
			code, body := get(c.path)
			if n := source.bars.Load(); code != c.code || n != c.reads || !strings.Contains(body, c.last) {
				t.Errorf("15:%02d:%02d: %d after %d reads, want %d after %d with the bar %q", c.minute, c.second, code, n, c.code, c.reads, c.last)
			}
		}
	})
}

func TestAMissingLastBarOfASessionIsAskedOnceMore(t *testing.T) {
	const missing, last = "20:50", "20:55"
	for _, c := range []struct {
		name    string
		closing time.Time
		night   string // the newest bar after the second read
	}{
		{"it comes late", firstDay(21, 0, 20), last},
		{"it never comes", firstDay(48, 0, 0), missing},
	} {
		synctest.Test(t, func(t *testing.T) {
			source := &clockSource{id: marketdata.SourceAlpaca, closing: c.closing}
			get := memoryServer(t, source)
			check := func(reads int32, newest string) {
				t.Helper()
				for _, query := range []string{"M5", "M5&tile=1"} {
					finished, _, unfinished := strings.Cut(chartEnd(t, get, query), " | ")
					if n := source.bars.Load(); n != reads || finished != newest || unfinished && query != "M5" {
						t.Errorf("%s, %s at %s: %d reads, want %d, with the newest finished bar %s, want %s", c.name, query, time.Now().UTC(), n, reads, finished, newest)
					}
				}
			}
			sleepUntil(21, 0, 5)
			check(1, missing)
			sleepUntil(21, 2, 4)
			check(1, missing)
			sleepUntil(21, 2, 5)
			check(2, c.night)
			for time.Until(firstDay(38, 20, 0)) > 0 { // the next session starts at 14:30
				time.Sleep(10 * time.Minute)
				check(2, c.night)
			}
			sleepUntil(38, 35, 4)
			check(2, c.night)
			sleepUntil(38, 35, 5)
			check(3, "14:30")
		})
	}
}

// The console asks every 2 s. A price that arrives after the wait of the route is still kept at the next poll.
func TestTheNextPollGetsASlowPrice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := &clockSource{id: marketdata.SourceAlpaca, every: time.Second}
		source.hold.Store(int64(time.Second))
		get := memoryServer(t, source)
		sleepUntil(15, 0, 10)
		start := time.Now()
		for i, want := range []int{502, 200, 502, 200} { // requests leave at 0 and 4 s
			time.Sleep(time.Until(start.Add(time.Duration(i) * 2 * time.Second)))
			if code, body := get("alp-spy/price"); code != want || code == 502 && !strings.Contains(body, `{"error":"timeout"}`) {
				t.Errorf("poll %d: %d %s, want %d", i, code, body, want)
			}
		}
		if n := source.quotes.Load(); n != 2 {
			t.Errorf("%d requests, want 2", n)
		}
	})
}

func TestPriceAnswers(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"prices":[{"time":"2026-12-15T15:00:00.123456789Z","bids":[{"price":"4321.10"}],"asks":[{"price":"4321.52"}]}]}`)
	}))
	defer up.Close()
	_, body := memoryServer(t, marketdata.Oanda{Client: up.Client(), PricingURL: up.URL})("xau-usd/price")
	if want := `{"ok":true,"instrument":"XAU/USD","time":"2026-12-15T15:00:00.123456789Z","bid":4321.1,"ask":4321.52,"mid":4321.31,"prevMid":null,"spread":0.42}` + "\n"; body != want {
		t.Errorf("oanda:\n got %s\nwant %s", body, want)
	}
	const secret = "provider-text"
	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct {
			source *clockSource
			want   string
		}{
			{&clockSource{}, `"bid":null,"ask":null,"mid":500.5,"prevMid":null,"spread":null}`},
			{&clockSource{bid: new(500.0), ask: new(501.0), gap: new(1.0)}, `"bid":500,"ask":501,"mid":500.5,"prevMid":null,"spread":1}`},
			{&clockSource{err: errors.New(secret)}, `{"error":"bad_answer"}`},
			{&clockSource{err: marketdata.SourceError{Reason: "key_refused"}}, `{"error":"key_refused"}`},
		} {
			c.source.id = marketdata.SourceAlpaca
			get := memoryServer(t, c.source)
			sleepUntil(15, 0, 10)
			if _, body := get("alp-spy/price"); !strings.HasSuffix(strings.TrimSpace(body), c.want) {
				t.Errorf("got %s, want %s", body, c.want)
			}
			if _, body := get("alp-spy/live?granularity=M5"); strings.Contains(body, secret) {
				t.Errorf("the live route shows %s", body)
			}
		}
	})
}
