package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

// The source names. Two data feeds that must not mix are two sources.
const (
	SourceOanda     = "oanda"
	SourceAlpaca    = "alpaca"     // one exchange
	SourceAlpacaAll = "alpaca_all" // all US exchanges
	SourceMassive   = "massive"
)

// lookupTime is the longest read of one instrument row, so a slow read leaves time for the request to the provider.
const lookupTime = time.Second

const removePairAdvice = "remove the pair from the watched pairs"

// sourcePrefixes is the reserved symbol prefix of each source that has one. Symbols without a prefix belong to oanda.
var sourcePrefixes = map[string]string{SourceAlpaca: "ALP", SourceAlpacaAll: "ALA", SourceMassive: "MAS"}

// sourceLimit is the longest request to a new source, a source other than oanda.
const sourceLimit = 10 * time.Second

// Source is one provider of prices. Its calls are safe for concurrent use and end with their context.
type Source interface {
	Info() SourceInfo
	// Bars returns the newest count bars, or the bars from "from" on, oldest first. A new source always gets a "from". It
	// returns all bars from there on, also those outside the session, and does not set Complete.
	Bars(ctx context.Context, in Instrument, granularity string, count int, from time.Time) ([]Candle, error)
	// Quote returns the newest price. A new source sends its time in RFC 3339, and nil for a missing bid, ask and spread.
	Quote(ctx context.Context, in Instrument) (Price, error)
	// Delay is how late the source delivers the prices of a kind. While known is false, the prices count as delayed, and d
	// is the longest possible delay. The rule of the complete bar uses d in both cases.
	Delay(kind string) (d time.Duration, known bool)
}

// SourceInfo describes a source. ID is the value of instruments.source, Name the text for people. QuoteEvery is the
// shortest time between two quotes of one instrument of a new source; less than newQuoteTime counts as newQuoteTime.
type SourceInfo struct {
	ID, Name, Prefix string
	QuoteEvery       time.Duration
}

// SourceError is the fault of a new source. Its text is only its reason, because routes and logs show it. RetryAt is the
// time of the next request, or zero when the source names none.
type SourceError struct {
	Reason  string // one of sourceReasons
	RetryAt time.Time
}

func (e SourceError) Error() string { return e.Reason }

const (
	reasonTimeout   = "timeout"
	reasonBadAnswer = "bad_answer"
)

var sourceReasons = []string{"no_key", "key_refused", "plan_missing", "limit_reached", reasonTimeout, "unreachable", "server_error",
	reasonBadAnswer, "unknown_symbol"}

// sourceFault turns an error of a new source into a SourceError with a known reason, so no text of a provider gets
// further. limited is ctx with the limit of the request. When ctx was cancelled, the error is only that.
func sourceFault(ctx, limited context.Context, err error) error {
	var e SourceError
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return ctx.Err()
	case errors.As(err, &e) && slices.Contains(sourceReasons, e.Reason):
		return e
	case limited.Err() != nil:
		return SourceError{Reason: reasonTimeout}
	}
	return SourceError{Reason: reasonBadAnswer}
}

// ErrClosed is the answer for the price of an instrument whose market is closed.
var ErrClosed = errors.New("the market is closed")

// Instrument is one row of instruments. Kind is cfd, etf, stock or crypto. LookupInstrument always fills
// ProviderSymbol; for AddInstrument an empty one means Symbol.
type Instrument struct{ Symbol, Name, Market, Source, ProviderSymbol, Kind string }

// LookupInstrument returns the source fields of symbol; Name and Market stay empty. A symbol without a row, or whose
// row cannot be read, belongs to oanda. A symbol with a reserved prefix is refused in both cases, and also when its row
// names another source than its prefix, so it never reaches oanda.
func LookupInstrument(ctx context.Context, d *sql.DB, symbol string) (Instrument, error) {
	in := Instrument{Symbol: symbol, ProviderSymbol: symbol, Source: SourceOanda, Kind: "cfd"}
	err := errors.New("no database")
	if d != nil {
		ctx, cancel := context.WithTimeout(ctx, lookupTime)
		defer cancel()
		err = d.QueryRowContext(ctx, `SELECT source, COALESCE(provider_symbol, symbol), kind FROM instruments WHERE symbol=$1`, symbol).
			Scan(&in.Source, &in.ProviderSymbol, &in.Kind)
	}
	owner := prefixOwner(symbol)
	switch {
	case owner == "":
		return in, nil // Scan changes no field after an error
	case errors.Is(err, sql.ErrNoRows):
		return Instrument{}, fmt.Errorf("the instrument %s does not exist; %s", symbol, removePairAdvice)
	case err != nil:
		return Instrument{}, fmt.Errorf("read the source of %s: %w", symbol, err)
	case in.Source != owner:
		return Instrument{}, fmt.Errorf("the instrument %s has the source %q, which does not fit its prefix; %s", symbol, in.Source, removePairAdvice)
	}
	return in, nil
}

// prefixOwner is the source that reserves the prefix of symbol in any case and spacing, else "".
func prefixOwner(symbol string) string {
	symbol = strings.ToUpper(strings.Join(strings.Fields(symbol), ""))
	for source, prefix := range sourcePrefixes {
		if strings.HasPrefix(symbol, prefix+"/") {
			return source
		}
	}
	return ""
}

// Feeds is the set of the sources of one key owner. It chooses the source of each instrument.
type Feeds struct {
	db      *sql.DB
	sources map[string]Source
}

// NewFeeds returns the set of sources, which reads the instruments from d. With a nil d, every row counts as unreadable.
func NewFeeds(d *sql.DB, sources ...Source) *Feeds {
	f := &Feeds{db: d, sources: map[string]Source{}}
	for _, s := range sources {
		f.sources[s.Info().ID] = s
	}
	return f
}

// PricesOff is the refusal of a request to oanda by a choice of the operator. Its text ends without a full stop.
type PricesOff string

const (
	InstrumentHidden PricesOff = "This instrument is hidden and gets no prices. Show it in Settings, tab Providers"
	OandaOff         PricesOff = "OANDA is switched off. Switch it on in Settings, tab Providers"
)

func (e PricesOff) Error() string { return string(e) }

// IsPricesOff reports whether err is a PricesOff.
func IsPricesOff(err error) bool {
	_, off := errors.AsType[PricesOff](err)
	return off
}

// Allowed returns the PricesOff of an instrument of oanda, or nil when it gets prices. A failed or slow read of the choice
// also gives nil, because a fault of the store must never cut off the prices of an open position.
func (f *Feeds) Allowed(ctx context.Context, symbol string) error {
	if f.db == nil || IsNewSource(symbol) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	switch key, err := settings.Blocked(ctx, f.db, symbol); {
	case err != nil:
	case key == settings.OandaOff:
		return OandaOff
	case key == settings.OandaHidden:
		return InstrumentHidden
	}
	return nil
}

// find returns the instrument of symbol and its source. It refuses a source that this set does not have, and an instrument
// of oanda whose prices are off. Every request passes it.
func (f *Feeds) find(ctx context.Context, symbol string) (Instrument, Source, error) {
	in, err := LookupInstrument(ctx, f.db, symbol)
	if err != nil {
		return in, nil, err
	}
	s := f.sources[in.Source]
	if s == nil {
		return in, nil, fmt.Errorf("this program has no price source %q for %s; %s", in.Source, symbol, removePairAdvice)
	}
	if in.Source == SourceOanda {
		err = f.Allowed(ctx, symbol)
	}
	return in, s, err
}

// IsNewSource reports whether symbol belongs to a source other than oanda, by its reserved prefix.
func IsNewSource(symbol string) bool { return prefixOwner(symbol) != "" }

// Bars returns the bars of symbol at the time now from its source. The answer of oanda stays as it is. Of a new source, it
// holds only complete bars of the session: the newest count bars, or all from "from" on.
func (f *Feeds) Bars(ctx context.Context, now time.Time, symbol, granularity string, count int, from time.Time) ([]Candle, error) {
	in, s, err := f.find(ctx, symbol)
	if err != nil {
		return nil, err
	}
	if in.Source == SourceOanda {
		return s.Bars(ctx, in, granularity, count, from)
	}
	bars, _, _, err := sessionBars(ctx, now, s, in, granularity, count, from)
	return bars, err
}

// Window returns the newest count complete bars of a symbol of a new source at the time now, and the time when a newer one
// is due. late reports that the newest bar that the session has by now is not in the answer.
func (f *Feeds) Window(ctx context.Context, now time.Time, symbol, granularity string, count int) (bars []Candle, due time.Time, late bool, err error) {
	in, s, err := f.find(ctx, symbol)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	return sessionBars(ctx, now, s, in, granularity, count, time.Time{})
}

// sessionBars reads the complete bars of a new source. It cuts them to count only after the drop, because a source also
// sends bars outside the session. due is the time when the next bar is complete, and late is as for Window.
func sessionBars(ctx context.Context, now time.Time, s Source, in Instrument, granularity string, count int, from time.Time) (bars []Candle, due time.Time, late bool, err error) {
	bar, err := barLength(in.Kind, granularity)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	delay, _ := s.Delay(in.Kind) // while it is not known, the longest possible one
	ended := now.Add(-delay)     // a bar is complete when it ended by this time
	newest := from.IsZero()
	if newest {
		from = barsBack(in.Kind, bar, count, ended)
	}
	limited, cancel := context.WithTimeout(ctx, sourceLimit)
	defer cancel()
	all, err := s.Bars(limited, in, granularity, int(now.Sub(from)/bar)+1, from)
	if err != nil {
		return nil, time.Time{}, false, sourceFault(ctx, limited, err)
	}
	for _, c := range all {
		if c.Time.Add(bar).After(ended) || !c.Time.Equal(c.Time.Truncate(bar)) || !inSession(in.Kind, bar, c.Time) ||
			!finite(c.Open, c.High, c.Low, c.Close) || min(c.Open, c.High, c.Low, c.Close) <= 0 {
			continue
		}
		c.Complete = true
		bars = append(bars, c)
	}
	if newest {
		bars = bars[max(0, len(bars)-count):]
	}
	late = len(bars) == 0 || bars[len(bars)-1].Time.Before(barsBack(in.Kind, bar, 1, ended))
	return bars, nextBarEnd(in.Kind, bar, ended).Add(delay), late, nil
}

// Quote returns the newest price of symbol, which the answer always carries, also when the source has another name. The
// caller keeps the price or the error until the time "until"; a zero time means that it keeps nothing. A new source gets
// no request while its market is closed, and its price is kept no longer than the session.
func (f *Feeds) Quote(ctx context.Context, clock func() time.Time, symbol string) (p Price, until time.Time, err error) {
	in, s, err := f.find(ctx, symbol)
	if err != nil {
		return Price{}, time.Time{}, err
	}
	if in.Source == SourceOanda {
		if p, err = s.Quote(ctx, in); err != nil {
			return Price{}, time.Time{}, err
		}
		p.Instrument = symbol
		return p, clock().Add(quoteTime), nil
	}
	start := clock()
	if !marketOpen(in.Kind, start) {
		return Price{}, time.Time{}, ErrClosed
	}
	limited, cancel := context.WithTimeout(ctx, sourceLimit)
	defer cancel()
	p, err = s.Quote(limited, in)
	if err == nil {
		at, _ := p.Time.(string)
		if _, timeErr := time.Parse(time.RFC3339, at); timeErr != nil || !finite(p.Mid) || p.Mid <= 0 {
			err = SourceError{Reason: reasonBadAnswer}
		}
	}
	until = clock().Add(max(s.Info().QuoteEvery, newQuoteTime))
	if err != nil {
		return Price{}, until, sourceFault(ctx, limited, err)
	}
	if _, end, _ := session(start); hasSessions(in.Kind) && until.After(end) {
		until = end
	}
	p.OK, p.Instrument = true, symbol
	return p, until, nil
}

// Oanda is the source of the instruments without a prefix.
type Oanda struct {
	Client                 *http.Client // must be non-nil
	CandlesURL, PricingURL string       // "" means Endpoint and PricingEndpoint; tests point them at a fake provider
}

func (Oanda) Info() SourceInfo                   { return SourceInfo{ID: SourceOanda, Name: "OANDA"} }
func (Oanda) Delay(string) (time.Duration, bool) { return 0, true }

func (o Oanda) Bars(ctx context.Context, in Instrument, granularity string, count int, from time.Time) ([]Candle, error) {
	endpoint := o.CandlesURL
	if endpoint == "" {
		endpoint = Endpoint
	}
	return Fetch(ctx, o.Client, endpoint, in.ProviderSymbol, granularity, count, from)
}

func (o Oanda) Quote(ctx context.Context, in Instrument) (Price, error) {
	endpoint := o.PricingURL
	if endpoint == "" {
		endpoint = PricingEndpoint
	}
	return fetchPrice(ctx, o.Client, endpoint, in.ProviderSymbol)
}

// NewSymbol is the symbol of a new instrument of source: its prefix, a slash and the ticker without other characters
// than A-Z and 0-9, so BRK.B of alpaca becomes ALP/BRKB.
func NewSymbol(source, ticker string) string {
	return sourcePrefixes[source] + "/" + strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, ticker)
}

var (
	newSymbolShape = regexp.MustCompile(`^[A-Z]{3}/[A-Z0-9]{1,16}$`)
	kindMarkets    = map[string]string{"etf": "funds", "stock": "stocks", "crypto": "crypto"}
)

// AddInstrument stores a new instrument of a source with a prefix. A row that exists with the same source, provider
// symbol and kind stays as it is. A taken symbol and a symbol of another source are refused.
func AddInstrument(ctx context.Context, tx *sql.Tx, in Instrument) error {
	if owner := prefixOwner(in.Symbol); owner == "" || owner != in.Source || !newSymbolShape.MatchString(in.Symbol) {
		return fmt.Errorf("%q is no symbol of the source %q, which needs its prefix, a slash and 1 to 16 characters from A-Z and 0-9; choose another symbol", in.Symbol, in.Source)
	}
	if in.Name == "" || in.Market == "" || in.Market != kindMarkets[in.Kind] {
		return fmt.Errorf("%s needs a name and the market of its kind, not name %q, market %q and kind %q", in.Symbol, in.Name, in.Market, in.Kind)
	}
	if in.ProviderSymbol == "" {
		in.ProviderSymbol = in.Symbol
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market, source, provider_symbol, kind)
		VALUES ($1, $2, $3, $4, NULLIF($5, $1), $6) ON CONFLICT (symbol) DO NOTHING`,
		in.Symbol, in.Name, in.Market, in.Source, in.ProviderSymbol, in.Kind); err != nil {
		return err
	}
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT source=$2 AND COALESCE(provider_symbol, symbol)=$3 AND kind=$4 FROM instruments WHERE symbol=$1`,
		in.Symbol, in.Source, in.ProviderSymbol, in.Kind).Scan(&same); err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("the symbol %s already belongs to another instrument than %s; choose another symbol", in.Symbol, in.ProviderSymbol)
	}
	return nil
}
