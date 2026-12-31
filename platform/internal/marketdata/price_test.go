package marketdata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// quoteBody is a pricing payload; bid and ask are raw JSON values, so a test can send strings, numbers or null.
func quoteBody(bid, ask string) string {
	return fmt.Sprintf(`{"prices":[{"time":"2026-10-01T12:00:00.123Z","bids":[{"price":%s}],"asks":[{"price":%s}]}]}`, bid, ask)
}

// pricingUpstream serves body(n) to the nth request, counting from 1, and counts the requests.
func pricingUpstream(t *testing.T, body func(n int32) string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body(n.Add(1)))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// fixedClock returns a clock the test moves by hand.
func fixedClock() (*time.Time, func() time.Time) {
	t := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	return &t, func() time.Time { return t }
}

// priceAt is a price source whose oanda is at url. A nil now is the machine clock.
func priceAt(url string, now func() time.Time) *PriceSource {
	return &PriceSource{Feeds: NewFeeds(nil, Oanda{Client: http.DefaultClient, PricingURL: url}), Now: now}
}

func TestPriceMatchesNode(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		fmt.Fprint(w, quoteBody(`"1.12"`, `"1.13"`))
	}))
	defer srv.Close()
	src := priceAt(srv.URL+"/oanda/pricing", nil)
	p, err := src.Price(context.Background(), "WTICO/USD")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p, Price{OK: true, Instrument: "WTICO/USD", Time: "2026-10-01T12:00:00.123Z", Bid: new(1.12), Ask: new(1.13), Mid: 1.13, Spread: new(0.01)}) {
		t.Errorf("got %+v", p)
	}
	if got.URL.Path != "/oanda/pricing" || got.URL.Query().Get("instruments") != "WTICO/USD" || len(got.URL.Query()) != 1 {
		t.Errorf("request %s, want the path /oanda/pricing and only instruments=WTICO/USD", got.URL)
	}
	if a, ua := got.Header.Get("accept"), got.Header.Get("user-agent"); a != "application/json,*/*" ||
		ua != "Mozilla/5.0 (market-signals; supertrend)" {
		t.Errorf("headers accept %q, user-agent %q", a, ua)
	}
	for _, c := range []struct {
		body             string
		mid, spread      float64
		bid, ask         float64
		withoutQuoteTime bool
	}{
		{quoteBody(`"83.815"`, `"83.82"`), 83.817, 0.005, 83.815, 83.82, false},
		// numbers print the JavaScript way, so 1 has no decimals and the 1.25 tie rounds away from zero
		{quoteBody(`1`, `1.5`), 1.3, 0.5, 1, 1.5, false},
		{`{"prices":[{"bids":[{"price":"2"}],"asks":[{"price":"2"}]}]}`, 2, 0, 2, 2, true},
		// the engine reads only the first level, so a malformed later level is ignored
		{`{"prices":[{"bids":[{"price":"1.12"},5],"asks":[{"price":"1.13"}]}]}`, 1.13, 0.01, 1.12, 1.13, true},
	} {
		srv, _ := pricingUpstream(t, func(int32) string { return c.body })
		p, err := priceAt(srv.URL, nil).Price(context.Background(), "X")
		if err != nil || p.Mid != c.mid || *p.Spread != c.spread || *p.Bid != c.bid || *p.Ask != c.ask || p.PrevMid != nil {
			t.Errorf("%s: got %+v, %v", c.body, p, err)
		}
		if c.withoutQuoteTime && p.Time != nil {
			t.Errorf("%s: an absent time must be nil, got %v", c.body, p.Time)
		}
	}
}

func TestPriceRefusesAQuoteWithoutBidOrAsk(t *testing.T) {
	for _, body := range []string{
		quoteBody(`null`, `"1"`),
		quoteBody(`""`, `"1"`),
		quoteBody(`"1"`, `"Infinity"`),
		quoteBody(`"1"`, `"NaN"`),
		quoteBody(`"1"`, `"abc"`),
		`{"prices":[{"asks":[{"price":"1"}]}]}`,
		`{"prices":[]}`,
		// JavaScript toFixed throws above 100 digits
		quoteBody(`"1.`+strings.Repeat("0", 101)+`"`, `"1"`),
		// a payload of the wrong shape is no quote
		`{"prices":{}}`,
		`{"prices":"x"}`,
		`{"prices":[{"bids":{}}]}`,
		`[]`,
	} {
		srv, _ := pricingUpstream(t, func(int32) string { return body })
		if _, err := priceAt(srv.URL, nil).Price(context.Background(), "X"); err == nil || err.Error() != "pricing returned no bid/ask" {
			t.Errorf("%s: want the no bid/ask error, got %v", body, err)
		}
	}
	srvBad, _ := pricingUpstream(t, func(int32) string { return `{"prices":` })
	if _, err := priceAt(srvBad.URL, nil).Price(context.Background(), "X"); err == nil || !strings.HasPrefix(err.Error(), "pricing payload: ") {
		t.Errorf("malformed JSON must stay a payload error, got %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	if _, err := priceAt(srv.URL, nil).Price(context.Background(), "X"); err == nil || err.Error() != "pricing HTTP 500" {
		t.Errorf("want pricing HTTP 500, got %v", err)
	}
}

func TestPricePrevMidIsTheLastDifferentMid(t *testing.T) {
	mids := []string{"1", "1", "2", "2", "3"}
	srv, _ := pricingUpstream(t, func(n int32) string { m := `"` + mids[n-1] + `"`; return quoteBody(m, m) })
	clock, now := fixedClock()
	src := priceAt(srv.URL, now)
	var got []any
	for range mids {
		p, err := src.Price(context.Background(), "X")
		if err != nil {
			t.Fatal(err)
		}
		if p.PrevMid == nil {
			got = append(got, nil)
		} else {
			got = append(got, *p.PrevMid)
		}
		*clock = clock.Add(time.Second) // the cached quote expires
	}
	if fmt.Sprint(got) != fmt.Sprint([]any{nil, nil, 1.0, 1.0, 2.0}) {
		t.Errorf("prevMid %v, want [<nil> <nil> 1 1 2]", got)
	}
}

func TestPriceCachesOneSecondFromTheResultAndRetriesAFailure(t *testing.T) {
	srv, n := pricingUpstream(t, func(n int32) string {
		if n == 3 {
			return "not json"
		}
		return quoteBody(`"1"`, `"1"`)
	})
	clock, now := fixedClock()
	src := priceAt(srv.URL, now)
	get := func() error { _, err := src.Price(context.Background(), "X"); return err }
	if get() != nil || get() != nil || n.Load() != 1 {
		t.Fatalf("two calls within 1 s must make one request, made %d", n.Load())
	}
	*clock = clock.Add(time.Second - time.Nanosecond)
	if get() != nil || n.Load() != 1 {
		t.Fatalf("a call just before 1 s must reuse the result, made %d requests", n.Load())
	}
	*clock = clock.Add(time.Nanosecond)
	if get() != nil || n.Load() != 2 {
		t.Fatalf("a call 1 s after the result must request again, made %d requests", n.Load())
	}
	*clock = clock.Add(time.Second)
	if get() == nil || n.Load() != 3 {
		t.Fatalf("the third request must fail, made %d requests", n.Load())
	}
	if get() != nil || n.Load() != 4 {
		t.Fatalf("a failure must not be kept: the next call requests again, made %d requests", n.Load())
	}
}

// joinSignal closes waiting when Price first asks for Done, which it does only once it waits on a load.
type joinSignal struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *joinSignal) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestPriceSharesOneLoadAndACancelledCallerFailsAlone(t *testing.T) {
	var n atomic.Int32
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		arrived <- struct{}{}
		select { // hold the load open until both callers have joined it
		case <-release:
		case <-time.After(10 * time.Second): // only so a broken build cannot hang the test
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, quoteBody(`"1"`, `"1"`))
	}))
	defer srv.Close()
	_, now := fixedClock()
	src := priceAt(srv.URL, now)
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := src.Price(ctx, "X"); first <- err }() // starts the load
	<-arrived
	var wg sync.WaitGroup
	var secondErr error
	var second Price
	joined := &joinSignal{Context: context.Background(), waiting: make(chan struct{})}
	wg.Add(1)
	go func() { defer wg.Done(); second, secondErr = src.Price(joined, "X") }()
	<-joined.waiting // the second caller waits on the pending load, so it cannot read a cached result
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled caller must return its context error, got %v", err)
	}
	close(release)
	wg.Wait()
	if secondErr != nil || second.Mid != 1 {
		t.Errorf("the other caller must get the price, got %+v, %v", second, secondErr)
	}
	if n.Load() != 1 {
		t.Errorf("two concurrent callers must share one request, made %d", n.Load())
	}
}

func TestPriceFreshSourceStartsWithoutHistory(t *testing.T) {
	mids := []string{"1", "2", "2"}
	srv, _ := pricingUpstream(t, func(n int32) string { m := `"` + mids[n-1] + `"`; return quoteBody(m, m) })
	clock, now := fixedClock()
	old := priceAt(srv.URL, now)
	for range 2 {
		if _, err := old.Price(context.Background(), "X"); err != nil {
			t.Fatal(err)
		}
		*clock = clock.Add(time.Second)
	}
	p, err := priceAt(srv.URL, now).Price(context.Background(), "X")
	if err != nil || p.Mid != 2 || p.PrevMid != nil {
		t.Errorf("a fresh source must answer prevMid null for mid 2, got %+v, %v", p, err)
	}
}
