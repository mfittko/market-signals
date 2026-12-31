package marketdata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// alpacaFields is the complete list of sent paths, fields and values. Only page_token may be absent.
var alpacaFields = map[string]map[string]string{
	"/v2/stocks/bars": {
		"symbols": `[A-Z]{1,5}(\.[A-Z]{1,3})?`, "timeframe": `(1|5|15|30)Min`, "start": `\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ`, "end": `\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ`,
		"limit": `10000`, "sort": `asc`, "adjustment": `split`, "feed": `iex`, "page_token": `.+`,
	},
	"/v2/stocks/snapshots": {"symbols": `[A-Z]{1,5}(\.[A-Z]{1,3})?`, "feed": `iex`},
}

const (
	alpacaSnapshot = `{"SPY":{"latestQuote":{"t":"2026-12-29T15:00:00.5Z","bp":500,"ap":501},"latestTrade":{"t":"2026-12-29T14:59:00Z","p":499}}}`
	alpacaMark     = "MARKED-PROVIDER-TEXT"
)

// alpacaFake stands in for the network. It answers 400 for everything outside the list, and else calls answer
// with the number of the request. Without an answer function, it never answers.
type alpacaFake struct {
	mu     sync.Mutex
	seen   []*http.Request
	answer func(n int, r *http.Request) (*http.Response, error)
}

func alpacaAnswer(status int, body string, headers ...string) *http.Response {
	h := http.Header{}
	for i := 0; i < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func alpacaListed(r *http.Request) bool {
	fields, q := alpacaFields[r.URL.Path], r.URL.Query()
	if fields == nil || r.Method != http.MethodGet || r.URL.Scheme+"://"+r.URL.Host != "https://data.alpaca.markets" ||
		len(r.Header) != 2 || r.Header.Get("APCA-API-KEY-ID") == "" || r.Header.Get("APCA-API-SECRET-KEY") == "" {
		return false
	}
	for name, values := range q {
		if fields[name] == "" || len(values) != 1 || !regexp.MustCompile(`^(`+fields[name]+`)$`).MatchString(values[0]) {
			return false
		}
	}
	for name := range fields {
		if !q.Has(name) && name != "page_token" {
			return false
		}
	}
	return true
}

func (f *alpacaFake) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.seen = append(f.seen, r)
	n := len(f.seen)
	f.mu.Unlock()
	if !alpacaListed(r) {
		return alpacaAnswer(400, `{"code":40010001,"message":"`+alpacaMark+`"}`), nil
	}
	if f.answer == nil {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	return f.answer(n, r)
}

func (f *alpacaFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seen)
}

func alpacaClient(f *alpacaFake) *AlpacaClient {
	keys := func(context.Context) (string, string) { return "fake-id", "fake-secret" }
	return NewAlpacaClient(keys, f, slog.New(slog.DiscardHandler))
}

func alpacaOK(int, *http.Request) (*http.Response, error) {
	return alpacaAnswer(200, alpacaSnapshot), nil
}

// wantAlpaca compares the whole text, the time of the next try and the type, which can hold no other error.
func wantAlpaca(t *testing.T, err error, reason string, wait time.Duration) {
	t.Helper()
	e, ok := err.(AlpacaError)
	if !ok || err.Error() != reason || errors.Unwrap(err) != nil {
		t.Errorf("error %#v, want only %q", err, reason)
	}
	if got := time.Until(e.RetryAt); (wait == 0) != e.RetryAt.IsZero() || wait != 0 && got != wait {
		t.Errorf("%s: next try in %v, want %v", reason, got, wait)
	}
}

func TestAlpacaSendsOnlyListedFieldsAndValues(t *testing.T) {
	f := &alpacaFake{answer: func(_ int, r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "bars") {
			return alpacaAnswer(200, `{"bars":{},"next_page_token":null}`), nil
		}
		return alpacaAnswer(200, strings.Replace(alpacaSnapshot, "SPY", r.URL.Query().Get("symbols"), 1)), nil
	}}
	c, ctx := alpacaClient(f), context.Background()
	start := time.Date(2026, 12, 29, 9, 30, 0, 0, time.FixedZone("", -5*3600))
	for _, ticker := range []string{"SPY", "QQQ", "GLD", "USO", "AAPL", "BRK.B"} {
		for _, frame := range []string{"M1", "M5", "M15", "M30"} {
			if cs, err := c.Bars(ctx, "iex", ticker, frame, start, start.Add(time.Hour)); err != nil || len(cs) != 0 {
				t.Fatalf("%s %s: %v, %v", ticker, frame, cs, err)
			}
		}
		if _, err := c.Price(ctx, "iex", ticker); err != nil {
			t.Fatalf("%s: %v", ticker, err)
		}
	}
	want := "adjustment=split&end=2026-12-29T15%3A30%3A00Z&feed=iex&limit=10000&sort=asc&start=2026-12-29T14%3A30%3A00Z&symbols=SPY&timeframe=1Min"
	if got := f.seen[0].URL.RawQuery; got != want {
		t.Errorf("bars query %s, want %s", got, want)
	}
	if got := f.seen[4].URL.RawQuery; got != "feed=iex&symbols=SPY" {
		t.Errorf("price query %s", got)
	}
	for _, change := range [][2]string{{"currency", "USD"}, {"adjustment", "all"}} {
		r := f.seen[0].Clone(ctx)
		q := r.URL.Query()
		q.Set(change[0], change[1])
		r.URL.RawQuery = q.Encode()
		if resp, _ := f.RoundTrip(r); resp.StatusCode != 400 {
			t.Errorf("the fake service accepts %v", change)
		}
	}
	sent := f.count()
	_, err := c.Price(ctx, "sip", "SPY")
	wantAlpaca(t, err, "bad_answer", 0)
	_, err = c.Bars(ctx, "iex", "SPY", "H1", start, start)
	wantAlpaca(t, err, "bad_answer", 0)
	if f.count() != sent {
		t.Error("a feed or timeframe outside the list was sent")
	}
}

func TestAlpacaReachesOnlyTheDataAddress(t *testing.T) {
	f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) {
		return alpacaAnswer(302, "", "Location", "https://elsewhere.test/v2/orders"), nil
	}}
	c := alpacaClient(f)
	_, err := c.Price(context.Background(), "iex", "SPY")
	wantAlpacaReason(t, err, "bad_answer")
	if len(f.seen) != 1 || f.seen[0].URL.String() != "https://data.alpaca.markets/v2/stocks/snapshots?feed=iex&symbols=SPY" {
		t.Errorf("requests %v, want one to the data address", f.seen)
	}
	for _, ticker := range []string{"", "spy", " SPY", "SPY\n", "SPY,QQQ", "../orders", "../../v2/orders", "BTC/USD", "SPY&feed=sip", "SPY&feed=otc#", "@elsewhere.test",
		"037833100", "11111111-2222-3333-4444-555555555555", "GOOGLE", "BRK.", ".B", "BRK.ABCD", "BRK.B.C"} {
		_, err := c.Price(context.Background(), "iex", ticker)
		wantAlpaca(t, err, "bad_answer", 0)
		_, err = c.Bars(context.Background(), "iex", ticker, "M1", now, now)
		wantAlpaca(t, err, "bad_answer", 0)
	}
	if len(f.seen) != 1 {
		t.Errorf("%d requests, want none for a ticker of another form", len(f.seen)-1)
	}

	t.Setenv("HTTPS_PROXY", "http://proxy.test:1")
	direct := NewAlpacaClient(c.keys, nil, c.log)
	transport := direct.transport.(*http.Transport)
	if transport.Proxy != nil {
		t.Error("the client uses a proxy of the environment")
	}
	if transport.TLSHandshakeTimeout <= 0 {
		t.Error("a TLS handshake without an answer never ends")
	}
	var dialed []string
	transport.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return nil, errors.New(alpacaMark)
	}
	if _, err := direct.Price(context.Background(), "iex", "SPY"); err == nil || err.Error() != "unreachable" {
		t.Errorf("refused dial: %v", err)
	}
	if !slices.Equal(dialed, []string{"data.alpaca.markets:443"}) {
		t.Errorf("dialed %v", dialed)
	}

	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, host := range regexp.MustCompile(`(?i)[a-z0-9.-]*alpaca\.markets|/v2/(orders|account|positions)`).FindAllString(string(src), -1) {
			if host != "data.alpaca.markets" {
				t.Errorf("%s holds %s", file.Name(), host)
			}
		}
	}
}

func TestAlpacaBarsFollowUpToThreePages(t *testing.T) {
	first := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC) // before the open at 14:30
	for frame, step := range map[string]time.Duration{"M1": time.Minute, "M5": 5 * time.Minute, "M15": 15 * time.Minute, "M30": 30 * time.Minute} {
		var rows []string
		var want []Candle
		for at := first; !at.After(first.Add(14 * time.Hour)); at = at.Add(step) { // after the close at 21:00
			i := float64(len(rows))
			rows = append(rows, fmt.Sprintf(`{"t":%q,"o":%v,"h":%v,"l":%v,"c":%v,"v":%v,"n":3,"vw":9}`, at.Format(time.RFC3339), 100+i, 104+i, 99+i, 102+i, i))
			want = append(want, Candle{Time: at, Open: 100 + i, High: 104 + i, Low: 99 + i, Close: 102 + i, Volume: i})
		}
		for pages, cuts := range map[int][]int{1: {0, len(rows)}, 3: {0, 12, 15, len(rows)}, 4: {0, 5, 10, 15, len(rows)}} {
			f := &alpacaFake{answer: func(n int, r *http.Request) (*http.Response, error) {
				token := ""
				if n > 1 {
					token = fmt.Sprintf("page+/=%d", n)
				}
				if got := r.URL.Query().Get("page_token"); got != token {
					t.Errorf("%s page %d: token %q", frame, n, got)
				}
				next := "null"
				if n < pages {
					next = fmt.Sprintf(`"page+/=%d"`, n+1)
				}
				return alpacaAnswer(200, `{"bars":{"SPY":[`+strings.Join(rows[cuts[n-1]:cuts[n]], ",")+`]},"next_page_token":`+next+`}`), nil
			}}
			got, err := alpacaClient(f).Bars(context.Background(), "iex", "SPY", frame, first, first.Add(14*time.Hour))
			if pages == 4 {
				if err == nil || err.Error() != "bad_answer" || got != nil || f.count() != 3 {
					t.Errorf("%s with a fourth page: %d bars, %v, %d requests", frame, len(got), err, f.count())
				}
				continue
			}
			if err != nil || f.count() != pages || !slices.Equal(got, want) {
				t.Errorf("%s on %d pages: %d of %d bars, %v, %d requests", frame, pages, len(got), len(want), err, f.count())
			}
		}
	}
}

func TestAlpacaPriceTakesQuoteOrLastTrade(t *testing.T) {
	at := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	const trade = `,"latestTrade":{"t":"2026-12-29T15:00:00Z","p":328.21}`
	for name, c := range map[string]struct {
		bid, ask float64
		trade    string
		want     AlpacaPrice // the zero value: no price
	}{
		"wide":        {323.23, 328.02, trade, AlpacaPrice{at, 328.21, 323.23, 328.02}},
		"both sides":  {328, 329, trade, AlpacaPrice{at, 328.21, 328, 329}},
		"equal sides": {328, 328, trade, AlpacaPrice{at, 328.21, 328, 328}},
		"no bid":      {0, 329, trade, AlpacaPrice{Time: at, Price: 328.21}},
		"no ask":      {328, 0, trade, AlpacaPrice{Time: at, Price: 328.21}},
		"no sides":    {0, 0, trade, AlpacaPrice{Time: at, Price: 328.21}},
		"crossed":     {329, 328, trade, AlpacaPrice{Time: at, Price: 328.21}},
		"no trade":    {328, 329, "", AlpacaPrice{}},
	} {
		body := fmt.Sprintf(`{"SPY":{"latestQuote":{"t":"2026-12-29T15:00:01Z","bp":%v,"ap":%v}%s}}`, c.bid, c.ask, c.trade)
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(200, body), nil }}
		got, err := alpacaClient(f).Price(context.Background(), "iex", "SPY")
		reason := ""
		if err != nil {
			reason = err.Error()
		}
		if got != c.want || (reason == alpacaBadAnswer) != (c.trade == "") {
			t.Errorf("%s: %+v, %q, want %+v", name, got, reason, c.want)
		}
	}
}

func TestAlpacaKeepsOneRequestLimit(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		reset  time.Duration // from the first request; 0 sends no reset time
		wait   time.Duration
	}{
		"rest 0":              {200, 90 * time.Second, 90 * time.Second},
		"429":                 {429, 30 * time.Second, 30 * time.Second},
		"429 without a reset": {429, 0, 40 * time.Second},
		"past reset":          {200, -time.Second, 40 * time.Second},
		"too late reset":      {200, 121 * time.Second, 40 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(20 * time.Second) // 40 seconds before the next minute
				begin := time.Now()
				f := &alpacaFake{}
				f.answer = func(n int, _ *http.Request) (*http.Response, error) {
					if n > 1 {
						return alpacaAnswer(200, alpacaSnapshot, "X-RateLimit-Remaining", "5"), nil
					}
					headers := []string{"X-RateLimit-Remaining", "0"}
					if c.reset != 0 {
						headers = append(headers, "X-RateLimit-Reset", fmt.Sprint(begin.Add(c.reset).Unix()))
					}
					return alpacaAnswer(c.status, alpacaSnapshot, headers...), nil
				}
				client := alpacaClient(f)
				id := "fake-id"
				client.keys = func(context.Context) (string, string) { return id, "fake-secret" }
				if _, err := client.Price(t.Context(), "iex", "SPY"); c.status == 200 && err != nil {
					t.Fatal(err)
				} else if c.status == 429 {
					wantAlpaca(t, err, "limit_reached", c.wait)
				}
				id = "other-id" // another key does not end this pause
				time.Sleep(c.wait - time.Second)
				_, err := client.Price(t.Context(), "iex", "QQQ")
				wantAlpaca(t, err, "limit_reached", time.Second)
				_, err = client.Bars(t.Context(), "iex", "GLD", "M5", begin, begin)
				wantAlpaca(t, err, "limit_reached", time.Second)
				if f.count() != 1 {
					t.Fatalf("%d requests before the reset", f.count())
				}
				time.Sleep(time.Second)
				if _, err := client.Price(t.Context(), "iex", "SPY"); err != nil || f.count() != 2 {
					t.Fatalf("after the reset: %v, %d requests", err, f.count())
				}
			})
		})
	}
	// The rest is also kept between two pages and for callers that already wait.
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) {
			return alpacaAnswer(200, `{"bars":{},"next_page_token":"more"}`, "X-RateLimit-Remaining", "0"), nil
		}}
		client := alpacaClient(f)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				_, err := client.Bars(t.Context(), "iex", "SPY", "M1", now, now)
				wantAlpaca(t, err, "limit_reached", time.Minute)
			})
		}
		wg.Wait()
		if f.count() != 1 {
			t.Errorf("%d requests with a rest of 0", f.count())
		}
	})
}

type alpacaBrokenBody struct{}

func (alpacaBrokenBody) Read([]byte) (int, error) { return 0, errors.New(alpacaMark) }
func (alpacaBrokenBody) Close() error             { return nil }

func TestAlpacaFaultsHoldOnlyTheirReason(t *testing.T) {
	const readable = `{"code":42210000,"message":"` + alpacaMark + `"}`
	type row struct {
		name, reason string
		status, code int
		body         string
		err          error
	}
	rows := []row{
		{"unreadable body", "bad_answer", 200, 0, "{" + alpacaMark, nil},
		{"wrong type", "bad_answer", 200, 0, `{"SPY":"` + alpacaMark + `"}`, nil},
		{"no price", "bad_answer", 200, 0, `{"SPY":{}}`, nil},
		{"too large body", "bad_answer", 200, 0, alpacaSnapshot + strings.Repeat(" ", 16<<20), nil},
		{"no symbol", "unknown_symbol", 200, 0, `{}`, nil},
		{"network", "unreachable", 0, 0, "", errors.New(alpacaMark)},
		{"network timeout", "timeout", 0, 0, "", &net.DNSError{Err: alpacaMark, IsTimeout: true}},
		{"broken body", "unreachable", 200, 0, "broken", nil},
	}
	for status, reason := range map[int]string{302: "bad_answer", 400: "bad_answer", 401: "key_refused", 403: "key_refused", 404: "bad_answer",
		418: "bad_answer", 422: "bad_answer", 429: "limit_reached", 500: "server_error", 503: "server_error"} {
		rows = append(rows, row{fmt.Sprint(status), reason, status, 42210000, readable, nil},
			row{fmt.Sprint(status, " unreadable"), reason, status, 0, alpacaMark, nil}, row{fmt.Sprint(status, " broken"), reason, status, 0, "broken", nil})
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) {
					resp := alpacaAnswer(c.status, c.body, "Location", "https://"+alpacaMark, "X-RateLimit-Reset", alpacaMark)
					if c.body == "broken" {
						resp.Body = alpacaBrokenBody{}
					}
					if c.err != nil {
						return nil, c.err
					}
					return resp, nil
				}}
				var log bytes.Buffer
				client := alpacaClient(f)
				client.log = slog.New(slog.NewTextHandler(&log, nil))
				_, err := client.Price(t.Context(), "iex", "SPY")
				wantAlpaca(t, err, c.reason, time.Minute)
				_, line, _ := strings.Cut(log.String(), " ")
				if want := fmt.Sprintf("level=WARN msg=\"alpaca request failed\" request=price status=%d code=%d\n", c.status, c.code); line != want {
					t.Errorf("log %q, want %q", line, want)
				}
			})
		})
	}
	for body, good := range map[string]bool{
		alpacaMark: false, `null`: false, `{}`: false, `{"next_page_token":null}`: false, `{"bars":[]}`: false,
		`{"bars":null}`: true, `{"bars":{}}`: true,
		`{"bars":{"SPY":[{"t":"` + alpacaMark + `"}]}}`:                                  false,
		`{"bars":{"SPY":[{"t":"2026-12-29T15:00:00Z","o":1,"h":1,"l":1}]}}`:              false,
		`{"bars":{"SPY":[{"t":"2026-12-29T15:00:00Z","o":1,"h":1,"l":1,"c":1,"v":-1}]}}`: false,
	} {
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(200, body), nil }}
		cs, err := alpacaClient(f).Bars(context.Background(), "iex", "SPY", "M1", now, now)
		if cs != nil || good != (err == nil) || err != nil && err.Error() != "bad_answer" {
			t.Errorf("%s: %v, %v", body, cs, err)
		}
	}
}

func TestAlpacaPausesAfterAFault(t *testing.T) {
	for _, together := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			f, begin := &alpacaFake{}, time.Now()
			c := alpacaClient(f)
			var wg sync.WaitGroup
			for i := range 50 {
				wg.Go(func() {
					_, err := c.Price(t.Context(), "iex", []string{"SPY", "QQQ"}[i%2])
					wantAlpacaReason(t, err, "timeout")
				})
				if !together {
					wg.Wait()
				}
			}
			wg.Wait()
			if f.count() != 1 || time.Since(begin) != 10*time.Second {
				t.Fatalf("%d requests in %v, want 1 in 10s", f.count(), time.Since(begin))
			}
			time.Sleep(time.Minute - time.Nanosecond)
			_, err := c.Bars(t.Context(), "iex", "GLD", "M1", begin, begin)
			wantAlpaca(t, err, "timeout", time.Nanosecond)
			time.Sleep(time.Nanosecond)
			f.answer = alpacaOK
			if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil || f.count() != 2 {
				t.Fatalf("after the pause: %v, %d requests", err, f.count())
			}
		})
	}
	for name, c := range map[string]struct {
		answer func() (*http.Response, error)
		want   int
	}{
		"unreachable":  {func() (*http.Response, error) { return nil, io.EOF }, 1},
		"server_error": {func() (*http.Response, error) { return alpacaAnswer(502, ""), nil }, 2}, // pauses only its own request
	} {
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) { return c.answer() }}
		client := alpacaClient(f)
		for _, ticker := range []string{"SPY", "QQQ", "SPY", "QQQ"} {
			_, err := client.Price(context.Background(), "iex", ticker)
			wantAlpacaReason(t, err, name)
		}
		if f.count() != c.want {
			t.Errorf("%s: %d requests, want %d", name, f.count(), c.want)
		}
	}
}

func wantAlpacaReason(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil || err.Error() != reason {
		t.Errorf("error %v, want %s", err, reason)
	}
}

func TestAlpacaFaultOfOneSymbolPausesOnlyThisRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: func(_ int, r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "bars") {
				return alpacaAnswer(200, `{"bars":{},"next_page_token":null}`), nil
			}
			if r.URL.Query().Get("symbols") == "GLD" { // a slow answer
				time.Sleep(5 * time.Second)
				return alpacaAnswer(404, ""), nil
			}
			return alpacaAnswer(200, alpacaSnapshot), nil
		}}
		c := alpacaClient(f)
		_, err := c.Price(t.Context(), "iex", "QQQ")
		wantAlpaca(t, err, "unknown_symbol", time.Minute)
		if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Bars(t.Context(), "iex", "QQQ", "M1", now, now); err != nil {
			t.Fatal(err)
		}
		go c.Price(t.Context(), "iex", "GLD")
		synctest.Wait()
		// The stored fault comes at once, also while another request is on its way.
		_, err = c.Price(t.Context(), "iex", "QQQ")
		wantAlpaca(t, err, "unknown_symbol", time.Minute)
		if f.count() != 4 {
			t.Fatalf("%d requests, want 4", f.count())
		}
		time.Sleep(time.Minute)
		if _, _ = c.Price(t.Context(), "iex", "QQQ"); f.count() != 5 {
			t.Fatalf("%d requests after the pause, want 5", f.count())
		}
	})
}

func TestAlpacaCallerThatGivesUpStartsNoPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{}
		c := alpacaClient(f)
		giveUp := func() {
			t.Helper()
			short, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			begin := time.Now()
			_, err := c.Price(short, "iex", "SPY")
			wantAlpaca(t, err, "timeout", 0)
			if waited := time.Since(begin); waited != time.Second {
				t.Errorf("gave up after %v, want 1s", waited)
			}
		}
		giveUp() // while its own request is on its way
		f.answer = alpacaOK
		if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil || f.count() != 2 {
			t.Fatalf("next caller: %v, %d requests", err, f.count())
		}

		f = &alpacaFake{}
		c = alpacaClient(f)
		canceled, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := c.Price(canceled, "iex", "SPY")
			wantAlpaca(t, err, "timeout", 0)
		})
		synctest.Wait()
		if f.count() != 1 {
			t.Errorf("%d requests before the cancel, want 1", f.count())
		}
		cancel() // without a deadline, the request ends with another error
		wg.Wait()
		f.answer = alpacaOK
		if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil || f.count() != 2 {
			t.Fatalf("next caller after a cancel: %v, %d requests", err, f.count())
		}

		f = &alpacaFake{}
		c = alpacaClient(f)
		go c.Price(t.Context(), "iex", "SPY")
		synctest.Wait()
		giveUp() // while it waits for the request of the other caller
		if f.count() != 1 {
			t.Fatalf("%d requests, want 1", f.count())
		}
	})
}

func TestAlpacaKeyReadThatNeverEndsIsATimeoutWithoutAPause(t *testing.T) {
	for _, hangs := range []int{1, 2} { // the read before the wait for the slot, and the one before the request
		synctest.Test(t, func(t *testing.T) {
			f, reads := &alpacaFake{answer: alpacaOK}, 0
			c := alpacaClient(f)
			c.keys = func(ctx context.Context) (string, string) {
				if reads++; reads == hangs {
					<-ctx.Done()
					return "", ""
				}
				return "fake-id", "fake-secret"
			}
			ctx, want := t.Context(), 10*time.Second // the limit of the client
			if hangs == 1 {
				want = time.Second // the limit of the caller
				short, cancel := context.WithTimeout(ctx, want)
				defer cancel()
				ctx = short
			}
			begin := time.Now()
			_, err := c.Price(ctx, "iex", "SPY")
			wantAlpaca(t, err, "timeout", 0)
			if waited := time.Since(begin); waited != want || f.count() != 0 {
				t.Errorf("read %d: %d requests in %v, want none in %v", hangs, f.count(), waited, want)
			}
			if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil || f.count() != 1 {
				t.Errorf("read %d, next caller: %v, %d requests", hangs, err, f.count())
			}
		})
	}
}

func TestAlpacaKeyChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var id, secret string
		f := &alpacaFake{answer: alpacaOK}
		c := alpacaClient(f)
		c.keys = func(context.Context) (string, string) { return id, secret }
		for _, key := range [][2]string{{"", ""}, {"one", ""}, {"", "one"}} {
			id, secret = key[0], key[1]
			_, err := c.Price(t.Context(), "iex", "SPY")
			wantAlpaca(t, err, "no_key", 0)
		}
		if f.count() != 0 {
			t.Fatal("a request without a key")
		}
		for i, answer := range []func(int, *http.Request) (*http.Response, error){
			func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(401, ""), nil },
			func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(500, ""), nil },
		} {
			id, secret, f.answer = fmt.Sprint("old", i), "s", answer
			if _, err := c.Price(t.Context(), "iex", "SPY"); err == nil {
				t.Fatal("no fault")
			}
			id, f.answer = fmt.Sprint("new", i), alpacaOK
			if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil {
				t.Fatalf("new key after fault %d: %v", i, err)
			}
			if got := f.seen[len(f.seen)-1].Header.Get("APCA-API-KEY-ID"); got != id {
				t.Fatalf("sent key %s, want %s", got, id)
			}
		}
	})
}

func TestAlpacaLateFaultOfTheOldKeyDoesNotPauseTheNewKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		id := "old"
		f := &alpacaFake{answer: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 1 {
				time.Sleep(time.Second)
				return alpacaAnswer(500, ""), nil
			}
			return alpacaAnswer(200, alpacaSnapshot), nil
		}}
		c := alpacaClient(f)
		c.keys = func(context.Context) (string, string) { return id, "s" }
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := c.Price(t.Context(), "iex", "SPY")
			wantAlpaca(t, err, "server_error", 0)
		})
		synctest.Wait()
		id = "new"
		if _, err := c.Price(t.Context(), "iex", "SPY"); err != nil {
			t.Errorf("new key: %v", err)
		}
		wg.Wait()
	})
}
