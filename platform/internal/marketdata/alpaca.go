package marketdata

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const (
	alpacaAddress = "https://data.alpaca.markets"
	alpacaTimeout = 10 * time.Second // of one call, all its pages together
	alpacaPause   = time.Minute
	alpacaPages   = 3
	alpacaMaxBody = 16 << 20
)

// The reasons are the only error texts of the client.
const (
	alpacaNoKey         = "no_key"
	alpacaKeyRefused    = "key_refused"
	alpacaLimitReached  = "limit_reached"
	alpacaBadAnswer     = "bad_answer"
	alpacaServerError   = "server_error"
	alpacaTimedOut      = "timeout"
	alpacaUnreachable   = "unreachable"
	alpacaUnknownSymbol = "unknown_symbol"
)

var alpacaPaths = map[string]string{"bars": "/v2/stocks/bars", "price": "/v2/stocks/snapshots"}

// alpacaTickers are the first funds.
var alpacaTickers = []string{"SPY", "QQQ", "GLD", "USO"}

// AlpacaTicker is the form of a ticker that may enter a request to Alpaca. It holds no comma, slash, space or &, so a
// request always asks for one symbol.
var AlpacaTicker = regexp.MustCompile(`^[A-Z]{1,5}(\.[A-Z]{1,3})?$`)

var alpacaTimeframes = map[string]string{"M1": "1Min", "M5": "5Min", "M15": "15Min", "M30": "30Min"}

// AlpacaError is the only error type of the client. Its text is exactly the reason, so it can be shown and logged.
// RetryAt is the time of the next try. It is zero when no pause applies.
type AlpacaError struct {
	Reason  string
	RetryAt time.Time
}

func (e AlpacaError) Error() string { return e.Reason }

// AlpacaPrice is the middle of bid and ask at the time of the quote. When a side is missing or the sides are
// crossed, Bid and Ask are zero, and the price and the time are those of the last trade.
type AlpacaPrice struct {
	Time            time.Time
	Price, Bid, Ask float64
}

type alpacaKey struct{ id, secret string }

// alpacaRequest is what a fault of one symbol pauses.
type alpacaRequest struct{ kind, feed, ticker string }

// AlpacaClient reads stock bars and prices from the data address of Alpaca. All callers must share one client,
// because it keeps one request limit and one pause.
type AlpacaClient struct {
	keys      func(context.Context) (id, secret string)
	transport http.RoundTripper
	log       *slog.Logger
	// slot lets one call out at a time, so no second request leaves before the rest of the limit is known.
	slot chan struct{}

	mu     sync.Mutex
	key    alpacaKey                     // the newest key; the faults belong to it
	limit  AlpacaError                   // holds for each key
	faults map[alpacaRequest]AlpacaError // the zero request holds the fault that pauses everything
}

// NewAlpacaClient reads the key through keys before each request. A nil transport means the network without a
// proxy; tests pass a fake service.
func NewAlpacaClient(keys func(context.Context) (id, secret string), transport http.RoundTripper, log *slog.Logger) *AlpacaClient {
	if transport == nil {
		// a dial goes on after its request ends, so the handshake needs its own limit
		transport = &http.Transport{IdleConnTimeout: time.Minute, TLSHandshakeTimeout: 10 * time.Second}
	}
	return &AlpacaClient{keys: keys, transport: transport, log: log, slot: make(chan struct{}, 1), faults: map[alpacaRequest]AlpacaError{}}
}

// Bars returns all bars that start from start to end, both inclusive, also those outside the session. Both
// times are sent in full seconds, without their fraction. The caller sets Complete, because only the caller knows
// the delay of its feed. When ctx ends first, no pause starts.
func (c *AlpacaClient) Bars(ctx context.Context, feed, ticker, timeframe string, start, end time.Time) ([]Candle, error) {
	frame, ok := alpacaTimeframes[timeframe]
	if !ok {
		return nil, AlpacaError{Reason: alpacaBadAnswer}
	}
	var out []Candle
	err := c.get(ctx, alpacaRequest{"bars", feed, ticker}, url.Values{
		"timeframe": {frame}, "start": {start.UTC().Format(time.RFC3339)}, "end": {end.UTC().Format(time.RFC3339)},
		"limit": {"10000"}, "sort": {"asc"}, "adjustment": {"split"},
	}, func(body []byte) (token, reason string) {
		var p struct {
			Bars json.RawMessage // a missing key stays empty, which is no valid JSON, unlike null
			Next string          `json:"next_page_token"`
		}
		var bars map[string][]struct {
			T             time.Time
			O, H, L, C, V float64
		}
		if json.Unmarshal(body, &p) != nil || json.Unmarshal(p.Bars, &bars) != nil {
			return "", alpacaBadAnswer
		}
		for _, b := range bars[ticker] {
			if b.T.IsZero() || min(b.O, b.H, b.L, b.C) <= 0 || b.V < 0 {
				return "", alpacaBadAnswer
			}
			out = append(out, Candle{Time: b.T.UTC(), Open: b.O, High: b.H, Low: b.L, Close: b.C, Volume: b.V})
		}
		return p.Next, ""
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Price returns the newest price of the feed. When ctx ends first, no pause starts.
func (c *AlpacaClient) Price(ctx context.Context, feed, ticker string) (AlpacaPrice, error) {
	var out AlpacaPrice
	err := c.get(ctx, alpacaRequest{"price", feed, ticker}, url.Values{}, func(body []byte) (token, reason string) {
		var p map[string]*struct {
			LatestQuote struct {
				T      time.Time
				BP, AP float64
			}
			LatestTrade struct {
				T time.Time
				P float64
			}
		}
		if json.Unmarshal(body, &p) != nil {
			return "", alpacaBadAnswer
		}
		s := p[ticker]
		if s == nil {
			return "", alpacaUnknownSymbol
		}
		price := AlpacaPrice{Time: s.LatestTrade.T.UTC(), Price: s.LatestTrade.P}
		if q := s.LatestQuote; q.BP > 0 && q.AP >= q.BP {
			price = AlpacaPrice{Time: q.T.UTC(), Price: (q.BP + q.AP) / 2, Bid: q.BP, Ask: q.AP}
		}
		if price.Time.IsZero() || price.Price <= 0 {
			return "", alpacaBadAnswer
		}
		out = price
		return "", ""
	})
	return out, err
}

// get sends r and its further pages. read takes one body and returns the token of the next page, or a reason.
func (c *AlpacaClient) get(ctx context.Context, r alpacaRequest, q url.Values, read func([]byte) (token, reason string)) error {
	if r.feed != "iex" || !AlpacaTicker.MatchString(r.ticker) {
		return AlpacaError{Reason: alpacaBadAnswer}
	}
	q.Set("feed", r.feed)
	q.Set("symbols", r.ticker)
	// A paused caller gets its fault here and does not wait for a slow request of another symbol.
	if _, err := c.ready(ctx, r); err != nil {
		return err
	}
	select {
	case c.slot <- struct{}{}:
		defer func() { <-c.slot }()
	case <-ctx.Done():
		return AlpacaError{Reason: alpacaTimedOut}
	}
	limited, cancel := context.WithTimeout(ctx, alpacaTimeout)
	defer cancel()
	for page := 1; ; page++ {
		key, err := c.ready(limited, r)
		if err != nil {
			return err
		}
		status, body, err := c.send(limited, key, alpacaPaths[r.kind], q)
		reason, token := alpacaReason(status, err), ""
		if ctx.Err() != nil && (reason == alpacaTimedOut || reason == alpacaUnreachable) {
			return AlpacaError{Reason: alpacaTimedOut} // the caller gave up, which says nothing about the service
		}
		if reason == "" {
			if len(body) > alpacaMaxBody {
				reason = alpacaBadAnswer
			} else if token, reason = read(body); token != "" && page == alpacaPages {
				reason = alpacaBadAnswer
			}
		}
		if reason != "" {
			var refusal struct{ Code int64 }
			_ = json.Unmarshal(body, &refusal) // without a readable number, the code stays 0
			c.log.Warn("alpaca request failed", "request", r.kind, "status", status, "code", refusal.Code)
			return c.fault(r, key, reason)
		}
		if token == "" {
			return nil
		}
		q.Set("page_token", token)
	}
}

// ready returns the key for the next request, or the fault of a pause that still holds.
func (c *AlpacaClient) ready(ctx context.Context, r alpacaRequest) (alpacaKey, error) {
	id, secret := c.keys(ctx)
	if id == "" || secret == "" {
		if ctx.Err() != nil { // the read of the key was cut off, which does not mean that no key exists
			return alpacaKey{}, AlpacaError{Reason: alpacaTimedOut}
		}
		return alpacaKey{}, AlpacaError{Reason: alpacaNoKey}
	}
	key := alpacaKey{id, secret}
	c.mu.Lock()
	defer c.mu.Unlock()
	if key != c.key {
		c.key = key
		clear(c.faults)
	}
	now := time.Now()
	for _, e := range []AlpacaError{c.limit, c.faults[alpacaRequest{}], c.faults[r]} {
		if now.Before(e.RetryAt) {
			return key, e
		}
	}
	return key, nil
}

// send makes one request and notes the request limit. It uses the transport itself, which follows no redirect.
// The status is 0 without an answer. An error can also come with a status, when the body breaks off.
func (c *AlpacaClient) send(ctx context.Context, key alpacaKey, path string, q url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, alpacaAddress+path+"?"+q.Encode(), nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("APCA-API-KEY-ID", key.id)
	req.Header.Set("APCA-API-SECRET-KEY", key.secret)
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	rest, restErr := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining"))
	if resp.StatusCode == http.StatusTooManyRequests || restErr == nil && rest <= 0 {
		now := time.Now()
		seconds, _ := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
		reset := time.Unix(seconds, 0)
		if !reset.After(now) || reset.After(now.Add(2*time.Minute)) {
			reset = now.Truncate(time.Minute).Add(time.Minute)
		}
		c.mu.Lock()
		c.limit = AlpacaError{alpacaLimitReached, reset}
		c.mu.Unlock()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, alpacaMaxBody+1))
	return resp.StatusCode, body, err
}

// alpacaReason is empty for a complete answer with HTTP 200.
func alpacaReason(status int, err error) string {
	switch {
	case status == 0 || status == http.StatusOK && err != nil:
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return alpacaTimedOut
		}
		return alpacaUnreachable
	case status == http.StatusOK:
		return ""
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return alpacaKeyRefused
	case status == http.StatusTooManyRequests:
		return alpacaLimitReached
	case status >= 500:
		return alpacaServerError
	}
	return alpacaBadAnswer
}

// fault starts the pause of a reason and returns its error. A fault of a replaced key does not pause the new key.
func (c *AlpacaClient) fault(r alpacaRequest, key alpacaKey, reason string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reason == alpacaLimitReached {
		return c.limit
	}
	e := AlpacaError{Reason: reason}
	if reason == alpacaTimedOut || reason == alpacaUnreachable { // a server error can come from one symbol only
		r = alpacaRequest{}
	}
	if key == c.key {
		e.RetryAt = time.Now().Add(alpacaPause)
		c.faults[r] = e
	}
	return e
}
