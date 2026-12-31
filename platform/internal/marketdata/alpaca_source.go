package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const alpacaFeed = "iex"

// AlpacaSource is the source of one exchange. The whole program shares one, because its client holds the one request
// limit and the one pause. It remembers the result of its newest request, which State reports.
type AlpacaSource struct {
	keys   func(context.Context) (id, secret string, err error)
	client *AlpacaClient
	asking chan struct{} // lets one State read and ask at a time, so two readers never ask twice for the first price

	mu      sync.Mutex
	running map[alpacaCallID]*alpacaCall
	last    alpacaResult
}

// alpacaCallID names a call. Another key starts another call.
type alpacaCallID struct {
	key  alpacaKey
	name string
}

type alpacaCall struct {
	done  chan struct{} // closed once the other fields are set
	bars  []Candle
	price AlpacaPrice
	err   error
}

// alpacaResult is the newest result of a key: a good answer when the fault has no reason.
type alpacaResult struct {
	key   alpacaKey
	fault AlpacaError
	since time.Time // when this state began
}

// NewAlpacaSource reads the key through keys for each request, so a new or removed key works without a restart. A nil
// transport means the network; tests pass a fake service.
func NewAlpacaSource(keys func(context.Context) (id, secret string, err error), transport http.RoundTripper, log *slog.Logger) *AlpacaSource {
	client := NewAlpacaClient(func(ctx context.Context) (string, string) {
		id, secret, err := keys(ctx)
		if err != nil {
			return "", ""
		}
		return id, secret
	}, transport, log)
	return &AlpacaSource{keys: keys, client: client, asking: make(chan struct{}, 1), running: map[alpacaCallID]*alpacaCall{}}
}

// StoredAlpacaKey reads the key of the connected test account from the settings. Without one, both values are empty.
func StoredAlpacaKey(d *sql.DB) func(context.Context) (id, secret string, err error) {
	return func(ctx context.Context) (string, string, error) {
		snap, err := settings.Load(ctx, d)
		id, _ := snap.Values[settings.AlpacaKeyID].(string)
		secret, _ := snap.Values[settings.AlpacaSecret].(string)
		return id, secret, err
	}
}

func (*AlpacaSource) Info() SourceInfo {
	return SourceInfo{ID: SourceAlpaca, Name: "Alpaca, one exchange", Prefix: sourcePrefixes[SourceAlpaca], QuoteEvery: 10 * time.Second}
}

func (*AlpacaSource) Delay(string) (time.Duration, bool) { return 0, true }

func (s *AlpacaSource) Bars(ctx context.Context, in Instrument, granularity string, _ int, from time.Time) ([]Candle, error) {
	c, err := s.call(ctx, fmt.Sprint("bars ", in.ProviderSymbol, " ", granularity, " ", from.Unix()), func(ctx context.Context, c *alpacaCall) {
		c.bars, c.err = s.client.Bars(ctx, alpacaFeed, in.ProviderSymbol, granularity, from, time.Now())
	})
	return c.bars, err
}

func (s *AlpacaSource) Quote(ctx context.Context, in Instrument) (Price, error) {
	c, err := s.call(ctx, "price "+in.ProviderSymbol, func(ctx context.Context, c *alpacaCall) {
		c.price, c.err = s.client.Price(ctx, alpacaFeed, in.ProviderSymbol)
	})
	if err != nil {
		return Price{}, err
	}
	p := Price{Time: c.price.Time.Format(time.RFC3339Nano), Mid: indicator.ToFixed(c.price.Price, 5)}
	if c.price.Bid > 0 {
		p.Bid, p.Ask, p.Spread = &c.price.Bid, &c.price.Ask, new(indicator.ToFixed(c.price.Ask-c.price.Bid, 5))
	}
	return p, nil
}

// call joins the running call with this name and key, or starts one. The call runs apart from ctx until the time limit of
// the client: the client starts its pause for a hanging service only when no caller ends the request. The caller itself
// returns with ctx.
func (s *AlpacaSource) call(ctx context.Context, name string, run func(context.Context, *alpacaCall)) (alpacaCall, error) {
	id, secret, err := s.keys(ctx)
	if err != nil {
		return alpacaCall{}, err
	}
	if id == "" || secret == "" {
		return alpacaCall{}, SourceError{Reason: alpacaNoKey}
	}
	key := alpacaKey{id, secret}
	s.mu.Lock()
	c := s.running[alpacaCallID{key, name}]
	if c == nil {
		c = &alpacaCall{done: make(chan struct{})}
		s.running[alpacaCallID{key, name}] = c
		go func() {
			own, start := context.WithoutCancel(ctx), time.Now()
			run(own, c)
			id, secret, _ := s.keys(own)
			s.mu.Lock()
			delete(s.running, alpacaCallID{key, name})
			if key == (alpacaKey{id, secret}) { // else the client may have sent the call with another key
				s.note(key, c.err, start)
			}
			s.mu.Unlock()
			close(c.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-c.done:
		if e, ok := errors.AsType[AlpacaError](c.err); ok {
			return *c, SourceError(e)
		}
		return *c, c.err
	case <-ctx.Done():
		return alpacaCall{}, ctx.Err()
	}
}

// note keeps the result of a call that began at start. The caller holds mu. A stored fault that a pause gave again is
// no new result, except the request limit, which holds for every request.
func (s *AlpacaSource) note(key alpacaKey, err error, start time.Time) {
	fault, _ := errors.AsType[AlpacaError](err)
	if err != nil && fault.Reason != alpacaLimitReached && fault.RetryAt.Before(start.Add(alpacaPause)) {
		return
	}
	since := time.Now()
	if s.last.key == key && s.last.fault.Reason == fault.Reason {
		since = s.last.since
	}
	s.last = alpacaResult{key, fault, since}
}

// SourceState is the state of a source for people. It holds no key and no text of the provider.
type SourceState struct {
	ID     string     `json:"id"`
	Name   string     `json:"name"`
	State  string     `json:"state"`  // ok, fault or off
	Reason *string    `json:"reason"` // one of sourceReasons, nil while the source works
	Since  *time.Time `json:"since"`  // nil when it is not known
	Delay  float64    `json:"delay"`  // in seconds
}

// State is the result of the newest request with the stored key. Without one, and when a fault may be tried again, it
// first asks for the price of SPY.
func (s *AlpacaSource) State(ctx context.Context) (SourceState, error) {
	out := SourceState{ID: SourceAlpaca, Name: s.Info().Name, State: "off", Reason: new(alpacaNoKey)}
	id, secret, err := s.keys(ctx)
	if err != nil || id == "" || secret == "" {
		return out, err
	}
	key := alpacaKey{id, secret}
	select {
	case s.asking <- struct{}{}:
		defer func() { <-s.asking }()
	case <-ctx.Done():
		return out, ctx.Err()
	}
	last := s.result()
	if last.key != key || last.fault.Reason != "" && !time.Now().Before(last.fault.RetryAt) {
		limited, cancel := context.WithTimeout(ctx, sourceLimit)
		defer cancel()
		_, _ = s.Quote(limited, Instrument{ProviderSymbol: "SPY"}) // its result is the newest one
		last = s.result()
	}
	switch {
	case last.key != key: // no answer in time
		out.State, out.Reason = "fault", new(reasonTimeout)
	case last.fault.Reason != "":
		out.State, out.Reason, out.Since = "fault", &last.fault.Reason, &last.since
	default:
		out.State, out.Reason, out.Since = "ok", nil, &last.since
	}
	return out, nil
}

func (s *AlpacaSource) result() alpacaResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// Alpaca returns the source of one exchange, or nil when this set does not have it.
func (f *Feeds) Alpaca() *AlpacaSource {
	a, _ := f.sources[SourceAlpaca].(*AlpacaSource)
	return a
}

// AddAlpacaFunds stores the first funds of the source of one exchange. A fund that exists stays as it is.
func AddAlpacaFunds(ctx context.Context, tx *sql.Tx) error {
	names := map[string]string{"SPY": "S&P 500 fund", "QQQ": "Nasdaq 100 fund", "GLD": "Gold fund", "USO": "Oil fund"}
	for _, ticker := range alpacaTickers {
		if err := AddInstrument(ctx, tx, Instrument{Symbol: NewSymbol(SourceAlpaca, ticker), Name: names[ticker] + " (" + ticker + ", Alpaca, one exchange)",
			Market: kindMarkets["etf"], Source: SourceAlpaca, ProviderSymbol: ticker, Kind: "etf"}); err != nil {
			return err
		}
	}
	return nil
}
