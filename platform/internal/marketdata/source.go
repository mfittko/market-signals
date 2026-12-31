package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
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

// Source is one provider of prices. Its calls are safe for concurrent use and end with their context.
type Source interface {
	Info() SourceInfo
	// Bars returns the newest count bars, or the bars from "from" on, oldest first.
	Bars(ctx context.Context, in Instrument, granularity string, count int, from time.Time) ([]Candle, error)
	Quote(ctx context.Context, in Instrument) (Price, error)
}

// SourceInfo describes a source. ID is the value of instruments.source, Name the text for people.
type SourceInfo struct{ ID, Name, Prefix string }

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

// find returns the instrument of symbol and its source. It refuses a source that this set does not have.
func (f *Feeds) find(ctx context.Context, symbol string) (Instrument, Source, error) {
	in, err := LookupInstrument(ctx, f.db, symbol)
	if err != nil {
		return in, nil, err
	}
	s := f.sources[in.Source]
	if s == nil {
		return in, nil, fmt.Errorf("this program has no price source %q for %s; %s", in.Source, symbol, removePairAdvice)
	}
	return in, s, nil
}

// Bars is Source.Bars of the source of symbol.
func (f *Feeds) Bars(ctx context.Context, symbol, granularity string, count int, from time.Time) ([]Candle, error) {
	in, s, err := f.find(ctx, symbol)
	if err != nil {
		return nil, err
	}
	return s.Bars(ctx, in, granularity, count, from)
}

// Quote is Source.Quote of the source of symbol. The answer always carries symbol, also when the source has another name.
func (f *Feeds) Quote(ctx context.Context, symbol string) (Price, error) {
	in, s, err := f.find(ctx, symbol)
	if err != nil {
		return Price{}, err
	}
	p, err := s.Quote(ctx, in)
	if err != nil {
		return Price{}, err
	}
	p.Instrument = symbol
	return p, nil
}

// Oanda is the source of the instruments without a prefix.
type Oanda struct {
	Client                 *http.Client // must be non-nil
	CandlesURL, PricingURL string       // "" means Endpoint and PricingEndpoint; tests point them at a fake provider
}

func (Oanda) Info() SourceInfo { return SourceInfo{ID: SourceOanda, Name: "OANDA"} }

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
