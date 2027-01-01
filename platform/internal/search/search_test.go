package search

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

var firstFunds = []Item{
	{Symbol: "ALP/SPY", Ticker: "SPY", Name: "S&P 500 fund (SPY, Alpaca, one exchange)", Market: "funds", Fund: true},
	{Symbol: "ALP/QQQ", Ticker: "QQQ", Name: "Nasdaq 100 fund (QQQ, Alpaca, one exchange)", Market: "funds", Fund: true},
	{Symbol: "ALP/GLD", Ticker: "GLD", Name: "Gold fund (GLD, Alpaca, one exchange)", Market: "funds", Fund: true},
	{Symbol: "ALP/USO", Ticker: "USO", Name: "Oil fund (USO, Alpaca, one exchange)", Market: "funds", Fund: true},
}

// fixedItems are the instruments of a new copy, without metadata.
func fixedItems(t *testing.T) (out []Item) {
	t.Helper()
	b, err := os.ReadFile("../../../config/candle-symbols.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Markets map[string][]struct{ Symbol, Name string }
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	for market, list := range f.Markets {
		for _, i := range list {
			out = append(out, Item{Symbol: i.Symbol, Name: i.Name, Market: market})
		}
	}
	return out
}

func storedItems(t *testing.T) []Item {
	t.Helper()
	items := append(fixedItems(t), firstFunds...)
	items = append(items, Item{Symbol: "ALP/AAPL", Ticker: "AAPL", Name: "Apple Inc. Common Stock (AAPL, Alpaca, one exchange)", Market: "stocks"},
		Item{Symbol: "ALP/BRKB", Ticker: "BRK.B", Name: "Berkshire Hathaway Inc. Class B (BRK.B, Alpaca, one exchange)", Market: "stocks"})
	for i, it := range items {
		items[i].Metadata = BuiltIn(it.Symbol, it.Ticker)
	}
	return items
}

func symbols(items []Item) string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Symbol)
	}
	return strings.Join(out, " ")
}

func TestTheExampleWordsFindTheirInstrumentsInOrder(t *testing.T) {
	items := storedItems(t)
	const oil, commodities = "WTICO/USD BCO/USD ALP/USO", "XAU/USD XAG/USD XPT/USD WTICO/USD BCO/USD NATGAS/USD"
	for text, want := range map[string]string{
		"oil": oil, "crude": oil, "barrel": oil, "Öl": oil, "oel": oil, "OPEC": oil,
		"Nasdaq": "NAS100/USD ALP/QQQ", "tech": "NAS100/USD ALP/QQQ ALP/AAPL", "sp500": "SPX500/USD ALP/SPY",
		"dax": "DE30/EUR", "dax40": "DE30/EUR", "germany": "DE30/EUR", "Deutschland": "DE30/EUR",
		"cable": "GBP/USD", "Kabel": "GBP/USD", "gbp": "GBP/USD UK100/GBP", "eurusd": "EUR/USD",
		"commodities": commodities, "Rohstoffe": commodities, "iphone": "ALP/AAPL",
		"commodity": commodities, "currency": "EUR/USD USD/JPY GBP/USD", "ETF": "ALP/USO ALP/GLD ALP/SPY ALP/QQQ",
		"KI":    "UK100/GBP GBP/USD NAS100/USD ALP/QQQ", // "ki" also begins Kingdom, and a country comes before a theme
		"index": "DE30/EUR AU200/AUD SPX500/USD UK100/GBP JP225/USD NAS100/USD US30/USD EU50/EUR",
	} {
		if got := symbols(Find(items, text)); got != want {
			t.Errorf("%q finds %q, want %q", text, got, want)
		}
	}
}

func TestTheWordsIgnoreCaseAccentsAndSigns(t *testing.T) {
	items := storedItems(t)
	const oil = "WTICO/USD BCO/USD ALP/USO"
	for text, want := range map[string]string{
		"Öl": oil, "ÖL": oil, "O\u0308l": oil, "oel": oil, "ol": oil, "rohol": oil,
		"S&P 500": "SPX500/USD ALP/SPY", "sp500": "SPX500/USD ALP/SPY", "eurusd": "EUR/USD", "EUR/USD": "EUR/USD", "nasdaq100": "NAS100/USD ALP/QQQ", "dax40": "DE30/EUR",
		"brk.b": "ALP/BRKB", "BRKB": "ALP/BRKB", "großbritannien": "UK100/GBP GBP/USD", "grossbritannien": "UK100/GBP GBP/USD", "standard poors": "SPX500/USD",
		"wti crude": "WTICO/USD ALP/USO", "wti nothing": "", "nothing": "", "": "", " & . ": "",
	} {
		if got := symbols(Find(items, text)); got != want {
			t.Errorf("%q finds %q, want %q", text, got, want)
		}
	}
	more := []Item{{Symbol: "A/A", Name: "Petroleum"}, {Symbol: "B/B", Name: "Nestlé Société"}, {Symbol: "C/C", Name: "McDonald's"}}
	for text, want := range map[string]string{"ol": "", "nestle societe": "B/B", "NESTLÉ": "B/B", "Nestle\u0301": "B/B", "mcdonalds": "C/C", "McDonald’s": "C/C"} {
		if got := symbols(Find(more, text)); got != want {
			t.Errorf("%q finds %q, want %q", text, got, want)
		}
	}
}

func TestEachWeightComesBeforeTheNext(t *testing.T) {
	// The same word in one field of each instrument. A field with both additions stands before one without an addition.
	order := []Item{
		{Symbol: "ALP/GOLD", Ticker: "GOLD", Name: "Zeta"},
		{Symbol: "ALP/GOLDX", Ticker: "GOLDX", Name: "Zeta"},
		{Symbol: "S/NAME", Name: "Gold"},
		{Symbol: "S/NAME2", Name: "Great Goldmine of the north"},
		{Symbol: "S/OTHER", Name: "Zeta", Metadata: Metadata{Aliases: []string{"gold"}}},
		{Symbol: "S/OTHER2", Name: "Zeta", Metadata: Metadata{Aliases: []string{"great goldmine"}}},
		{Symbol: "S/PRODUCT", Name: "Zeta", Metadata: Metadata{Products: []string{"gold"}}},
		{Symbol: "S/PRODUCT2", Name: "Zeta", Metadata: Metadata{Products: []string{"great goldmine"}}},
		{Symbol: "S/MARKET", Name: "Zeta", Market: "gold"},
		{Symbol: "S/MARKET2", Name: "Zeta", Market: "great goldmine"},
		{Symbol: "S/THEME", Name: "Zeta", Metadata: Metadata{Themes: []string{"gold"}}},
	}
	want := symbols(order)
	if got := symbols(Find(order, "gold")); got != want {
		t.Errorf("found %q, want %q", got, want)
	}
	slices.Reverse(order)
	if got := symbols(Find(order, "gold")); got != want {
		t.Errorf("from the reverse list %q, want %q", got, want)
	}

	// each field and the two additions, as numbers
	for name, c := range map[string]struct {
		item Item
		text string
		want int
	}{
		"whole symbol":              {Item{Symbol: "XAU/USD"}, "xauusd", 100},
		"before the slash":          {Item{Symbol: "XAU/USD"}, "xau", 100},
		"start of the symbol":       {Item{Symbol: "XAU/USD"}, "xauu", 80},
		"after the slash":           {Item{Symbol: "XAU/USD"}, "usd", 48},
		"whole first word":          {Item{Symbol: "S/S", Name: "Acme gold"}, "acme", 78},
		"start of the first word":   {Item{Symbol: "S/S", Name: "Acme gold"}, "acm", 73},
		"whole later word":          {Item{Symbol: "S/S", Name: "Acme gold"}, "gold", 75},
		"start of a later word":     {Item{Symbol: "S/S", Name: "Acme gold"}, "gol", 70},
		"whole name without spaces": {Item{Symbol: "S/S", Name: "Acme gold"}, "acmegold", 78},
		"name of a fund":            {Item{Symbol: "S/S", Name: "Acme gold", Fund: true}, "gol", 60},
		"group":                     {Item{Symbol: "S/S", Metadata: Metadata{Group: "Metals"}}, "metalle", 48},
		"sector":                    {Item{Symbol: "S/S", Metadata: Metadata{Sector: "Energy"}}, "energie", 48},
		"country":                   {Item{Symbol: "S/S", Metadata: Metadata{Country: "Japan"}}, "jap", 43},
		"product without spaces":    {Item{Symbol: "S/S", Metadata: Metadata{Products: []string{"Big Mac"}}}, "bigmac", 0},
		"two words":                 {Item{Symbol: "XAU/USD", Name: "Gold"}, "gold usd", 126},
	} {
		if got := score(c.item.fields(c.item.Name), split(c.text, withUmlauts)); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

func TestEqualResultsPutFundsLastThenShortNamesThenTheSymbol(t *testing.T) {
	alias := Metadata{Aliases: []string{"energy"}}
	items := []Item{
		// the addition of the stored name does not count for its length
		{Symbol: "ALP/SHRT", Ticker: "SHRT", Name: "Abc (SHRT, Alpaca, one exchange)", Metadata: alias},
		{Symbol: "A/LATE", Name: "Abcdef", Metadata: alias},
		{Symbol: "B/LATE", Name: "Ghijkl", Metadata: alias},
		{Symbol: "A/FUND", Name: "A", Fund: true, Metadata: alias},
	}
	want := symbols(items)
	for range 2 {
		if got := symbols(Find(items, "energy")); got != want {
			t.Errorf("found %q, want %q", got, want)
		}
		slices.Reverse(items)
	}
}

func TestThePrefixAndTheAdditionOfAStoredNameFindNothing(t *testing.T) {
	items := storedItems(t)
	for _, text := range []string{"alp", "alpaca", "exchange", "one exchange"} {
		if got := symbols(Find(items, text)); got != "" {
			t.Errorf("%q finds %s", text, got)
		}
	}
	// brackets that belong to the name stay
	if got := (Item{Ticker: "ABC", Name: "Alpha (Holding)"}).plainName(); got != "Alpha (Holding)" {
		t.Errorf("the name is %q", got)
	}
}

func TestTheKindOfTheShareIsNotSearched(t *testing.T) {
	items := append(storedItems(t),
		Item{Symbol: "CBSH", Ticker: "CBSH", Name: "Commerce Bancshares, Inc. - Common Stock"},
		Item{Symbol: "FCN", Ticker: "FCN", Name: "First Class Navigation Class A Ordinary Shares"},
		Item{Symbol: "WRLD", Ticker: "WRLD", Name: "World Class"},
		Item{Symbol: "BABA", Ticker: "BABA", Name: "Alibaba Group Holding Limited American Depositary Shares"},
		Item{Symbol: "GOOG", Ticker: "GOOG", Name: "Alphabet Inc. Class C Capital Stock"})
	const commodities = "XAU/USD XAG/USD XPT/USD WTICO/USD BCO/USD NATGAS/USD"
	for text, want := range map[string]string{
		// the typed text loses the same words, but only behind other words
		"Apple Inc. Common Stock": "ALP/AAPL", "alphabet class c": "GOOG", "Alphabet Inc. Class C Capital Stock": "GOOG", "common stock": "", "nothing common stock": "",
		"comm": "CBSH " + commodities, "class": "WRLD FCN", "class a": "", "stock": "ALP/AAPL ALP/BRKB", "ordinary": "", "depositary": "", "shares": "", "alibaba": "BABA",
	} {
		if got := symbols(Find(items, text)); got != want {
			t.Errorf("%q finds %q, want %q", text, got, want)
		}
	}
	for name, want := range map[string]string{
		"Apple Inc. Common Stock (AAPL, Alpaca, one exchange)": "Apple Inc.", "Alphabet Inc. Class C Capital Stock": "Alphabet Inc.",
		"Coca-Cola Company (The) Common Stock": "Coca-Cola Company (The)", "Common Stock": "Common Stock", "Class A Cars": "Class A Cars", "Bank Series Trust": "Bank Series Trust",
		"Park Trust Common Shares of Beneficial Interest": "Park Trust", "Tea Ltd. American Depositary Shares, each representing one Class A Ordinary Share": "Tea Ltd.",
		"Park Trust Common Shares of Beneficial Interest Units": "Park Trust Common Shares of Beneficial Interest Units",
	} {
		if got := (Item{Ticker: "AAPL", Name: name}).plainName(); got != want {
			t.Errorf("%q becomes %q, want %q", name, got, want)
		}
	}
}

func TestTheBuiltInListCoversTheFixedInstrumentsAndUsesTheFixedValues(t *testing.T) {
	strict := json.NewDecoder(bytes.NewReader(metadataFile))
	strict.DisallowUnknownFields()
	var list map[string]Metadata
	if err := strict.Decode(&list); err != nil {
		t.Fatal(err)
	}
	names := strings.Fields("AAPL MSFT GOOGL GOOG AMZN META NVDA TSLA NFLX AMD INTC AVGO PLTR COIN UBER DIS NKE SBUX MCD KO PEP WMT JNJ PFE LLY JPM V MA BRK.B BA XOM CVX")
	for _, it := range append(fixedItems(t), firstFunds...) {
		names = append(names, cmp.Or(it.Ticker, it.Symbol))
		if len(markets[it.Market]) == 0 {
			t.Errorf("the market %q has no German word", it.Market)
		}
	}
	for _, name := range names {
		if len(list[name].Aliases) == 0 {
			t.Errorf("%s has no entry", name)
		}
	}
	if len(list) != len(names) {
		t.Errorf("%d entries, want %d", len(list), len(names))
	}
	for name, m := range list {
		for what, c := range map[string]struct {
			value string
			table map[string][]string
		}{"sector": {m.Sector, sectors}, "country": {m.Country, countries}, "group": {m.Group, groups}} {
			if c.value != "" && (len(c.table[c.value]) == 0 || c.table[c.value][0] == "") {
				t.Errorf("%s: the %s %q is no fixed value with a German word", name, what, c.value)
			}
		}
	}
	if len(sectors) != 11 {
		t.Errorf("%d sectors", len(sectors))
	}
}
