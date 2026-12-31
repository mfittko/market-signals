package marketdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
)

// PricingEndpoint is the FXEmpire OANDA top-of-book URL the Node engine reads the live price from.
const PricingEndpoint = "https://p.fxempire.com/oanda/pricing"

// Price is one near-live quote in the Node engine's answer shape. Time is the provider's time as sent, nil when
// absent. PrevMid is the last mid that differed from Mid, nil before the first change. Bid, Ask and Spread are nil when
// the source does not deliver them. Of an Alpaca instrument, Mid is always the last trade, and Time is its time.
type Price struct {
	OK         bool     `json:"ok"`
	Instrument string   `json:"instrument"`
	Time       any      `json:"time"`
	Bid        *float64 `json:"bid"`
	Ask        *float64 `json:"ask"`
	Mid        float64  `json:"mid"`
	PrevMid    *float64 `json:"prevMid"`
	Spread     *float64 `json:"spread"`
}

const (
	quoteTime    = time.Second     // how long a quote of oanda is reused
	newQuoteTime = 3 * time.Second // the shortest such time of a new source: the console polls every 2 s, so its next poll gets a slow answer
)

// PriceSource answers live quotes from the source of each instrument. Each instrument has one cache
// entry: callers share the pending load, and Feeds.Quote sets how long a result is reused from when it arrives. A
// failure of oanda is not kept. Loads of one instrument never overlap, so the move history stays in request order.
// Nothing is persisted, so a new PriceSource starts with no cache and no history.
type PriceSource struct {
	Feeds *Feeds
	Now   func() time.Time // nil means time.Now; tests inject a clock

	mu    sync.Mutex
	loads map[string]*priceLoad
	moves map[string]move
}

type priceLoad struct {
	done  chan struct{} // closed once p and err are set
	until time.Time     // when the result ends to be reused; zero while pending
	p     Price
	err   error
}

type move struct {
	mid  float64
	prev *float64
}

// Price returns the instrument's quote. The load runs on its own 5 s deadline, apart from ctx, so a caller that
// gives up returns its context error while the others still get the quote.
func (s *PriceSource) Price(ctx context.Context, instrument string) (Price, error) {
	s.mu.Lock()
	if s.loads == nil {
		s.loads, s.moves = map[string]*priceLoad{}, map[string]move{}
	}
	l := s.loads[instrument]
	if l == nil || !l.until.IsZero() && !s.now().Before(l.until) {
		l = &priceLoad{done: make(chan struct{})}
		s.loads[instrument] = l
		go s.load(context.WithoutCancel(ctx), instrument, l)
	}
	s.mu.Unlock()
	select {
	case <-l.done:
		return l.p, l.err
	case <-ctx.Done():
		return Price{}, ctx.Err()
	}
}

func (s *PriceSource) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *PriceSource) load(ctx context.Context, instrument string, l *priceLoad) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	p, until, err := s.Feeds.Quote(ctx, s.now, instrument)
	s.mu.Lock()
	current := s.loads[instrument] == l // false after a Forget
	if l.until = until; until.IsZero() && current {
		delete(s.loads, instrument) // the next call retries upstream
	}
	if err == nil && current {
		m, seen := s.moves[instrument]
		if seen {
			p.PrevMid = m.prev
			if m.mid != p.Mid {
				p.PrevMid = &m.mid
			}
		}
		s.moves[instrument] = move{p.Mid, p.PrevMid}
	}
	l.p, l.err = p, err
	s.mu.Unlock()
	close(l.done)
}

// Forget drops the price and the last change of a removed instrument. A load that still runs does not bring them back.
func (s *PriceSource) Forget(instrument string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.loads, instrument)
	delete(s.moves, instrument)
}

var errNoBidAsk = errors.New("pricing returned no bid/ask")

type priceLevel struct {
	Price any `json:"price"`
}

// fetchPrice requests the top of the book with the Node engine's query and headers. A non-2xx status is an error that
// names it. The context sets the time limit, and there is no retry.
func fetchPrice(ctx context.Context, client *http.Client, endpoint, instrument string) (Price, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+url.Values{"instruments": {instrument}}.Encode(), nil)
	if err != nil {
		return Price{}, err
	}
	req.Header.Set("accept", "application/json,*/*")
	req.Header.Set("user-agent", "Mozilla/5.0 (market-signals; supertrend)")
	resp, err := client.Do(req)
	if err != nil {
		return Price{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return Price{}, fmt.Errorf("pricing HTTP %d", resp.StatusCode)
	}
	var body struct {
		Prices []struct {
			Time any          `json:"time"`
			Bids []priceLevel `json:"bids"`
			Asks []priceLevel `json:"asks"`
		} `json:"prices"`
	}
	// a quote is a few hundred bytes; a longer body is cut and then fails to parse
	// a type error still decodes the rest; the engine reads only the first bid and ask, so a wrong shape
	// elsewhere is ignored and a wrong first level leaves an empty price
	typeErr := (*json.UnmarshalTypeError)(nil)
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil && !errors.As(err, &typeErr) {
		return Price{}, fmt.Errorf("pricing payload: %w", err)
	}
	if len(body.Prices) == 0 {
		return Price{}, errNoBidAsk
	}
	q := body.Prices[0]
	bidS, askS := priceText(q.Bids), priceText(q.Asks)
	bid, bidErr := strconv.ParseFloat(strings.TrimSpace(bidS), 64)
	ask, askErr := strconv.ParseFloat(strings.TrimSpace(askS), 64)
	if bidErr != nil || askErr != nil || !finite(bid, ask) {
		return Price{}, errNoBidAsk
	}
	// mid and spread at the quote's own precision, as the engine rounds them
	_, bidFrac, _ := strings.Cut(bidS, ".")
	_, askFrac, _ := strings.Cut(askS, ".")
	dp := max(len(bidFrac), len(askFrac))
	if dp > 100 { // JavaScript toFixed throws above 100 digits
		return Price{}, errNoBidAsk
	}
	return Price{OK: true, Instrument: instrument, Time: q.Time, Bid: &bid, Ask: &ask,
		Mid: indicator.ToFixed((bid+ask)/2, dp), Spread: new(indicator.ToFixed(ask-bid, dp))}, nil
}

// priceText is the first level's price as the engine's String() prints it: a string as sent, a number in its
// shortest form, anything else empty.
func priceText(levels []priceLevel) string {
	if len(levels) == 0 {
		return ""
	}
	switch v := levels[0].Price.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}
