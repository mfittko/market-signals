package marketdata

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var errBroken = errors.New("disk I/O error")

// brokenDB is a database whose every read fails.
type brokenDB struct{}

func (brokenDB) Connect(context.Context) (driver.Conn, error) { return nil, errBroken }
func (brokenDB) Driver() driver.Driver                        { return nil }

// If the row cannot be read, only a symbol without a reserved prefix goes to oanda.
func TestAFailedReadOfTheInstrumentKeepsOanda(t *testing.T) {
	broken := sql.OpenDB(brokenDB{})
	defer broken.Close()
	for _, d := range []*sql.DB{broken, nil} {
		st := newStore(map[string]any{"watchers": "ALP/SPY|M5,ala/x|M5, MAS / Q|M5,MAS\t\n\u00a0/Q|M5,XAU/USD|M5"})
		clock := now
		k, p, log := newKeeper(t, st, &clock, func(url.Values) (int, string) { return http.StatusOK, payload(bars(-3, -1), now) })
		k.Feeds.db, k.Health = d, &FeedHealth{}
		tick(t, k)
		if q := p.queries(); len(q) != 1 || q[0].Get("instrument") != "XAU/USD" || len(st.bars["XAU/USD|M5"]) != 3 {
			t.Errorf("requests %v, stored %v", q, st.bars)
		}
		if got := k.Health.Load().Failing; !slices.Equal(got, []string{"ALP/SPY|M5", "MAS\t\n\u00a0/Q|M5", "MAS / Q|M5", "ala/x|M5"}) {
			t.Errorf("failing %q", got)
		}
		if !strings.Contains(log.String(), "read the source of ALP/SPY") {
			t.Errorf("log %s", log)
		}
	}
	if _, _, err := NewFeeds(broken).Quote(t.Context(), time.Now, "ALP/SPY"); !errors.Is(err, errBroken) {
		t.Errorf("the error hides its cause: %v", err)
	}
}

// orderSource is a source that writes the name of each instrument into order.
type orderSource struct {
	id    string
	order *[]string
}

func (s orderSource) Info() SourceInfo                 { return SourceInfo{ID: s.id} }
func (orderSource) Delay(string) (time.Duration, bool) { return 0, true }
func (s orderSource) Bars(_ context.Context, in Instrument, _ string, _ int, _ time.Time) ([]Candle, error) {
	*s.order = append(*s.order, in.ProviderSymbol)
	return nil, nil
}
func (s orderSource) Quote(context.Context, Instrument) (Price, error) { return Price{}, nil }

func TestKeeperServesOandaBeforeTheNewSources(t *testing.T) {
	d := testutil.DB(t)
	if err := add(t, d, Instrument{Symbol: "ALP/SPY", Name: "Fund", Market: "funds", Source: SourceAlpaca, ProviderSymbol: "SPY", Kind: "etf"}); err != nil {
		t.Fatal(err)
	}
	var order []string
	clock := now
	k, _, _ := newKeeper(t, newStore(map[string]any{"watchers": "XAU/USD|M5,ALP/SPY|M5,BCO/USD|M5"}), &clock, empty)
	k.Feeds, k.NewSources = NewFeeds(d, orderSource{SourceOanda, &order}, orderSource{SourceAlpaca, &order}), true
	tick(t, k)
	if !slices.Equal(order, []string{"BCO/USD", "XAU/USD", "SPY"}) {
		t.Errorf("order %q", order)
	}
}

func add(t *testing.T, d *sql.DB, in Instrument) error {
	t.Helper()
	return db.Write(t.Context(), d, func(tx *sql.Tx) error { return AddInstrument(t.Context(), tx, in) })
}

func TestNewSymbolsPassEveryNameRule(t *testing.T) {
	for _, c := range []struct{ source, ticker, want string }{
		{SourceAlpaca, "BRK.B", "ALP/BRKB"}, {SourceAlpaca, "F", "ALP/F"}, {SourceAlpaca, "BTC/USD", "ALP/BTCUSD"},
		{SourceAlpacaAll, "SPY", "ALA/SPY"}, {SourceMassive, "ABCDEFGHIJKLMNOP", "MAS/ABCDEFGHIJKLMNOP"},
	} {
		got := NewSymbol(c.source, c.ticker)
		if got != c.want || !newSymbolShape.MatchString(got) || !domain.InstrumentShape.MatchString(got) {
			t.Errorf("%s of %s: %q, want %q", c.ticker, c.source, got, c.want)
		}
		pair := got + "|M5"
		vals := map[string]any{"watchers": "XAU/USD|M5," + pair, "bot": map[string]any{
			"leverage": map[string]any{got: 5.0}, "bots": map[string]any{pair: map[string]any{"enabled": true}}}}
		if err := settings.CheckAll(settings.FromAPI, vals); err != nil || !settings.WatchedPairs(vals)[pair] {
			t.Errorf("settings refuse %s: %v", got, err)
		}
		if !settings.NoSignals(pair) || settings.NoSignals("XAU/USD|M5") || !IsNewSource(got) {
			t.Errorf("the settings and the sources know different prefixes: %s", got)
		}
	}
}

func TestAddInstrument(t *testing.T) {
	d := testutil.DB(t)
	brk := Instrument{Symbol: "ALP/BRKB", Name: "Berkshire Hathaway (BRK.B, Alpaca)", Market: "stocks", Source: SourceAlpaca, ProviderSymbol: "BRK.B", Kind: "stock"}
	with := func(change func(*Instrument)) Instrument { in := brk; change(&in); return in }
	for _, c := range []struct {
		name, refusal string
		in            Instrument
	}{
		{"new", "", brk},
		{"the same row again", "", brk},
		{"a new name of the same row", "", with(func(in *Instrument) { in.Name = "Other" })},
		{"no provider symbol", "", Instrument{Symbol: "ALP/F", Name: "Ford", Market: "stocks", Source: SourceAlpaca, Kind: "stock"}},
		{"taken name", "choose another symbol", with(func(in *Instrument) { in.ProviderSymbol = "BRKB" })},
		{"taken name of another kind", "choose another symbol", with(func(in *Instrument) { in.Kind, in.Market = "etf", "funds" })},
		{"prefix of another source", "choose another symbol", with(func(in *Instrument) { in.Source = SourceMassive })},
		{"source without a prefix", "choose another symbol", with(func(in *Instrument) { in.Symbol, in.Source = "BRKB", SourceOanda })},
		{"small letters", "choose another symbol", with(func(in *Instrument) { in.Symbol = "alp/brkb" })},
		{"dot", "choose another symbol", with(func(in *Instrument) { in.Symbol = "ALP/BRK.B" })},
		{"no ticker", "choose another symbol", with(func(in *Instrument) { in.Symbol = "ALP/" })},
		{"17 characters", "choose another symbol", with(func(in *Instrument) { in.Symbol = "ALP/ABCDEFGHIJKLMNOPQ" })},
		{"market of another kind", "the market of its kind", with(func(in *Instrument) { in.Symbol, in.Market = "ALP/X", "funds" })},
		{"kind of today", "the market of its kind", with(func(in *Instrument) { in.Symbol, in.Kind = "ALP/X", "cfd" })},
		{"no name", "needs a name", with(func(in *Instrument) { in.Symbol, in.Name = "ALP/X", "" })},
	} {
		err := add(t, d, c.in)
		if (err == nil) != (c.refusal == "") || err != nil && !strings.Contains(err.Error(), c.refusal) {
			t.Errorf("%s: %v, want %q", c.name, err, c.refusal)
		}
	}
	var rows, own int
	var name string
	if err := d.QueryRow(`SELECT count(*), count(provider_symbol), max(name) FILTER (WHERE symbol='ALP/BRKB') FROM instruments`).Scan(&rows, &own, &name); err != nil ||
		rows != 2 || own != 1 || name != brk.Name {
		t.Errorf("%d rows, %d provider symbols, name %q: %v", rows, own, name, err)
	}
	for symbol, want := range map[string]string{"ALP/BRKB": "BRK.B", "ALP/F": "ALP/F"} {
		if in, err := LookupInstrument(t.Context(), d, symbol); err != nil || in != (Instrument{Symbol: symbol, Source: SourceAlpaca, ProviderSymbol: want, Kind: "stock"}) {
			t.Errorf("%s: %+v %v", symbol, in, err)
		}
	}
}

// An older version writes the default source also for a symbol with a reserved prefix. Such a row never reaches oanda.
func TestAReservedPrefixNeedsItsSource(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`INSERT INTO instruments (symbol, name, market) VALUES ('ALP/SPY','Fund','funds'), ('XAU/USD','Gold','metals');
		INSERT INTO instruments (symbol, name, market, source) VALUES ('EUR/USD','Euro','currencies','other')`); err != nil {
		t.Fatal(err)
	}
	var order []string
	f := NewFeeds(d, orderSource{SourceOanda, &order})
	for _, symbol := range []string{"ALP/SPY", "EUR/USD"} {
		if _, _, err := f.Quote(t.Context(), time.Now, symbol); err == nil || !strings.Contains(err.Error(), removePairAdvice) {
			t.Errorf("%s: %v", symbol, err)
		}
	}
	for _, symbol := range []string{"XAU/USD", "NO/ROW"} {
		if p, _, err := f.Quote(t.Context(), time.Now, symbol); err != nil || p.Instrument != symbol {
			t.Errorf("%s: %+v %v", symbol, p, err)
		}
	}
}
