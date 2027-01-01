package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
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
	ticker string
	done   chan struct{} // closed once the fields below are set
	bars   []Candle
	price  AlpacaPrice
	err    error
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
	c, err := s.call(ctx, fmt.Sprint("bars ", in.ProviderSymbol, " ", granularity, " ", from.Unix()), in.ProviderSymbol, func(ctx context.Context, c *alpacaCall) {
		c.bars, c.err = s.client.Bars(ctx, alpacaFeed, in.ProviderSymbol, granularity, from, time.Now())
	})
	return c.bars, err
}

func (s *AlpacaSource) Quote(ctx context.Context, in Instrument) (Price, error) {
	c, err := s.call(ctx, "price "+in.ProviderSymbol, in.ProviderSymbol, func(ctx context.Context, c *alpacaCall) {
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

// call joins the running call of ticker with this name and key, or starts one. The call runs apart from ctx until the
// time limit of the client: the client starts its pause for a hanging service only when no caller ends the request. The
// caller itself returns with ctx.
func (s *AlpacaSource) call(ctx context.Context, name, ticker string, run func(context.Context, *alpacaCall)) (alpacaCall, error) {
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
		c = &alpacaCall{ticker: ticker, done: make(chan struct{})}
		s.running[alpacaCallID{key, name}] = c
		go func() {
			own, start := context.WithoutCancel(ctx), time.Now()
			run(own, c)
			id, secret, _ := s.keys(own)
			s.mu.Lock()
			if key == (alpacaKey{id, secret}) { // else the client may have sent the call with another key
				s.note(key, ticker, c.err, start)
			}
			if s.running[alpacaCallID{key, name}] == c {
				delete(s.running, alpacaCallID{key, name})
			} else { // forgotten
				c.bars, c.err = nil, AlpacaError{Reason: alpacaUnknownSymbol}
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

// Forget lets the running calls of a removed instrument fail for their callers. So a sweep that still waits for bars
// stores none, also when the instrument is added again before the answer.
func (s *AlpacaSource) Forget(ticker string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.running, func(_ alpacaCallID, c *alpacaCall) bool { return c.ticker == ticker })
}

// note keeps the result of a call that began at start. The caller holds mu. A stored fault that a pause gave again is
// no new result while there is one, except the request limit, which holds for every request. A fault of one ticker says
// nothing about the source, unless it is SPY: it only ends a good result, and the next State asks SPY.
func (s *AlpacaSource) note(key alpacaKey, ticker string, err error, start time.Time) {
	fault, _ := errors.AsType[AlpacaError](err)
	if err != nil && fault.Reason != alpacaLimitReached {
		if s.last.key == key && fault.RetryAt.Before(start.Add(alpacaPause)) {
			return
		}
		if ticker != "SPY" && fault.Reason != alpacaTimedOut && fault.Reason != alpacaUnreachable {
			if s.last.fault.Reason == "" {
				s.last = alpacaResult{}
			}
			return
		}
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
		_, err := s.Quote(limited, Instrument{ProviderSymbol: "SPY"}) // its result is the newest one
		last = s.result()
		if err == nil && last == (alpacaResult{}) { // the fault of another ticker cleared the good result already
			last = alpacaResult{key: key, since: time.Now()}
		}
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

// alpacaMarkets is the highest number of added markets beside the first funds. Each market needs up to 7 requests per
// minute, 6 prices and a window in M1, so 20 markets stay below the 200 requests of the free plan.
const alpacaMarkets = 16

var (
	ErrSymbolTaken = errors.New("The symbol of this ticker belongs to the instrument")
	ErrMarketLimit = fmt.Errorf("SPY, QQQ, GLD and USO do not count, and %d other instruments are added already, which is the limit. Remove one of them first.", alpacaMarkets)
)

// AlpacaMarketExists reports whether the market of ticker is stored. For another one it returns ErrSymbolTaken or
// ErrMarketLimit when it cannot be added. q is the database or a transaction.
func AlpacaMarketExists(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, ticker string) (bool, error) {
	var owner string
	switch err := q.QueryRowContext(ctx, `SELECT COALESCE(provider_symbol, symbol) FROM instruments WHERE symbol=$1`, NewSymbol(SourceAlpaca, ticker)).Scan(&owner); {
	case err == nil && owner == ticker:
		return true, nil
	case err == nil:
		return false, fmt.Errorf("%w %s. Remove that instrument first.", ErrSymbolTaken, owner)
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	case slices.Contains(alpacaTickers, ticker):
		return false, nil
	}
	var added int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM instruments WHERE source=$1 AND provider_symbol NOT IN ('`+strings.Join(alpacaTickers, "','")+`')`, SourceAlpaca).Scan(&added)
	if err == nil && added >= alpacaMarkets {
		err = ErrMarketLimit
	}
	return false, err
}

var fundWord = regexp.MustCompile(`(?i)\b(ETF|ETN|Fund)\b`)

// IsAlpacaFund tells whether a ticker with this name becomes a fund and not a stock.
func IsAlpacaFund(ticker, name string) bool {
	return slices.Contains(alpacaTickers, ticker) || fundWord.MatchString(name)
}

// AddAlpacaMarket stores the market of a ticker that Alpaca confirmed. A market that exists stays as it is.
func AddAlpacaMarket(ctx context.Context, tx *sql.Tx, ticker, name string) error {
	if exists, err := AlpacaMarketExists(ctx, tx, ticker); exists || err != nil {
		return err
	}
	kind := "stock"
	if IsAlpacaFund(ticker, name) {
		kind = "etf"
	}
	return addAlpaca(ctx, tx, ticker, name, kind)
}

func addAlpaca(ctx context.Context, tx *sql.Tx, ticker, name, kind string) error {
	return AddInstrument(ctx, tx, Instrument{Symbol: NewSymbol(SourceAlpaca, ticker), Name: name + " (" + ticker + ", Alpaca, one exchange)",
		Market: kindMarkets[kind], Source: SourceAlpaca, ProviderSymbol: ticker, Kind: kind})
}

// RemoveAlpacaMarket deletes the market of ticker with its bars and signals. Its decisions and trades stay.
func RemoveAlpacaMarket(ctx context.Context, tx *sql.Tx, ticker string) error {
	var symbol string
	err := tx.QueryRowContext(ctx, `DELETE FROM instruments WHERE source=$1 AND provider_symbol=$2 RETURNING symbol`, SourceAlpaca, ticker).Scan(&symbol)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	for _, table := range []string{"candle_spreads", "candles", "signal_snapshots", "rechecks", "signals"} {
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE instrument=$1`, symbol)
		}
	}
	return err
}

// AddAlpacaFunds stores the first funds of the source of one exchange. A fund that exists stays as it is.
func AddAlpacaFunds(ctx context.Context, tx *sql.Tx) error {
	names := map[string]string{"SPY": "S&P 500 fund", "QQQ": "Nasdaq 100 fund", "GLD": "Gold fund", "USO": "Oil fund"}
	for _, ticker := range alpacaTickers {
		if err := addAlpaca(ctx, tx, ticker, names[ticker], "etf"); err != nil {
			return err
		}
	}
	return nil
}
