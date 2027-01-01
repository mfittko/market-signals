// Package search finds instruments by the words that a person types, in English or German. Each field of an instrument has
// a weight, so a ticker comes before a name and a name before a product. It reads no database and sends no request.
package search

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Metadata is what a person calls an instrument beside its symbol and name. An empty field matches nothing. Sector, Country
// and Group are values of the tables below.
type Metadata struct {
	Aliases  []string `json:"aliases"`
	Products []string `json:"products"`
	Group    string   `json:"group"`
	Sector   string   `json:"sector"`
	Country  string   `json:"country"`
	Themes   []string `json:"themes"`
}

type Item struct {
	Symbol string // for example WTICO/USD or ALP/BRKB
	Ticker string // the name at the source when it is not the symbol, for example BRK.B. The symbol is then not searched.
	Name   string
	Market string
	Fund   bool
	Metadata
}

// The weight of a match. The two additions count from weightName down and never lift a match over the next weight.
const (
	weightCode      = 100 // the whole ticker, the whole symbol, or its part before the slash
	weightCodeStart = 80
	weightName      = 70
	weightAlias     = 60 // also the name of a fund
	weightProduct   = 50
	weightPlace     = 40 // market, group, sector, country, and the part of the symbol after the slash
	weightTheme     = 30
	addWhole        = 5 // the whole word is typed
	addStart        = 3 // the match is at the start of the field
)

// The fixed values with their German words and other usual words.
var (
	sectors = map[string][]string{
		"Technology": {"Technologie"}, "Communication": {"Kommunikation"}, "Consumer goods": {"Konsumgüter"}, "Retail and leisure": {"Handel und Freizeit"},
		"Health care": {"Gesundheit"}, "Financials": {"Finanzen"}, "Industrials": {"Industrie"}, "Energy": {"Energie"}, "Materials": {"Grundstoffe"},
		"Utilities": {"Versorger"}, "Real estate": {"Immobilien"},
	}
	countries = map[string][]string{
		"United States": {"Vereinigte Staaten", "USA"}, "Germany": {"Deutschland"}, "United Kingdom": {"Großbritannien", "Vereinigtes Königreich", "UK"},
		"Japan": {"Japan"}, "Australia": {"Australien"},
	}
	groups = map[string][]string{
		"Oil": {"Öl"}, "Gas": {"Gas"}, "Metals": {"Metalle", "Edelmetalle"}, "US": {"USA"}, "Europe": {"Europa"}, "Asia": {"Asien"},
	}
	markets = map[string][]string{
		"commodities": {"Rohstoffe", "commodity"}, "indices": {"Indizes", "index"}, "currencies": {"Währungen", "Devisen", "currency"}, "crypto": {"Kryptowährungen"},
		"funds": {"Fonds", "ETF"}, "stocks": {"Aktien"},
	}
)

//go:embed metadata.json
var metadataFile []byte

// builtIn has the ticker, or the symbol of an instrument without an own ticker, as key.
var builtIn = func() (out map[string]Metadata) {
	if err := json.Unmarshal(metadataFile, &out); err != nil {
		panic("metadata.json: " + err.Error()) // the file is part of the program, and each test run reads it
	}
	return out
}()

// BuiltIn returns the metadata that the program brings along. It is empty for an unknown instrument.
func BuiltIn(symbol, ticker string) Metadata { return builtIn[cmp.Or(ticker, symbol)] }

// Index holds items whose words are ready to search. A long list that stays needs this work only once.
type Index []row

type row struct {
	Item
	length int
	fields []field
}

func NewIndex(items []Item) Index {
	out := make(Index, len(items))
	for i, it := range items {
		name := it.plainName()
		out[i] = row{it, utf8.RuneCountInString(name), it.fields(name)}
	}
	return out
}

// Find is Index.Find for a list that is searched once.
func Find(items []Item, text string) []Item { return NewIndex(items).Find(text) }

// Find returns the items that match each word of the text, the best match first.
func (x Index) Find(text string) []Item { return x.find(text, false) }

// FindNames is Find, but a ticker that starts with the whole text comes first, and then a company whose name starts with it.
func (x Index) FindNames(text string) []Item { return x.find(text, true) }

func (x Index) find(text string, startsFirst bool) []Item {
	type hit struct {
		Item
		start, score, length int
	}
	typed := split(withoutShareKind(text), withUmlauts)
	if len(typed) == 0 {
		return nil
	}
	whole := strings.Join(typed, "")
	hits := []hit{}
	for _, r := range x {
		if score := score(r.fields, typed); score > 0 {
			start := 0
			if startsFirst {
				start = r.start(whole)
			}
			hits = append(hits, hit{r.Item, start, score, r.length})
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		if a.start != b.start {
			return cmp.Compare(b.start, a.start)
		}
		if a.score == b.score && a.Fund != b.Fund {
			if a.Fund {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.length, b.length), cmp.Compare(a.Symbol, b.Symbol))
	})
	out := make([]Item, len(hits))
	for i, h := range hits {
		out[i] = h.Item
	}
	return out
}

// start is the weight of the ticker or the company name that starts with the whole typed text, or 0. A fund name has a lower
// weight and does not count.
func (r row) start(whole string) (best int) {
	for _, f := range r.fields {
		if f.weight >= weightName && slices.ContainsFunc(f.forms, func(words []string) bool { return strings.HasPrefix(strings.Join(words, ""), whole) }) {
			best = max(best, f.weight)
		}
	}
	return best
}

// shareKind is the kind of the share at the end of a name, for example " Class A Common Stock". In the middle of a name these
// words can belong to the company. The Desk has the same pattern in web/lib/instrument-search.ts.
var shareKind = regexp.MustCompile(`(?i)([ ,-]+((common|preferred|capital) stock|(common|ordinary|american depositary) shares?( of beneficial interest|, each representing .*)?|(class|series) [a-z]))+$`)

// plainName leaves out the addition of a stored name, for example " (AAPL, Alpaca, one exchange)", and the kind of the share.
func (it Item) plainName() string {
	name := it.Name
	if it.Ticker != "" && strings.HasSuffix(name, ")") {
		if i := strings.LastIndex(name, " ("+it.Ticker+", "); i >= 0 {
			name = name[:i]
		}
	}
	return withoutShareKind(name)
}

// withoutShareKind cuts a name and a typed text in the same way, so that the full name finds its instrument.
func withoutShareKind(text string) string {
	if i := shareKind.FindStringIndex(text); i != nil && i[0] > 0 {
		return text[:i[0]]
	}
	return text
}

type field struct {
	weight int
	joined bool       // the typed word can also begin the whole text without its spaces and signs
	forms  [][]string // the words of the text, and a second form of them for a text with umlauts
}

func (it Item) fields(name string) (out []field) {
	add := func(weight int, joined bool, texts ...string) {
		for _, text := range texts {
			if text == "" {
				continue
			}
			forms := [][]string{split(text, withUmlauts)}
			if strings.ContainsAny(text, "äöüÄÖÜ\u0308") {
				forms = append(forms, split(text, withoutUmlauts))
			}
			out = append(out, field{weight, joined, forms})
		}
	}
	if it.Ticker != "" {
		add(weightCode, true, it.Ticker)
	} else {
		code, after, _ := strings.Cut(it.Symbol, "/")
		add(weightCode, true, it.Symbol, code)
		add(weightPlace, false, after)
	}
	weight := weightName
	if it.Fund {
		weight = weightAlias
	}
	add(weight, true, name)
	add(weightAlias, true, it.Aliases...)
	add(weightProduct, false, it.Products...)
	add(weightPlace, false, it.Market, it.Group, it.Sector, it.Country)
	for _, words := range [][]string{markets[it.Market], groups[it.Group], sectors[it.Sector], countries[it.Country]} {
		add(weightPlace, false, words...)
	}
	add(weightTheme, false, it.Themes...)
	return out
}

// score is the sum of the best weight of each typed word, or 0 when one of them matches no field.
func score(fields []field, typed []string) (sum int) {
	best := make([]int, len(typed))
	for _, f := range fields {
		for _, words := range f.forms {
			for i, word := range typed {
				best[i] = max(best[i], f.match(words, word))
			}
		}
	}
	if slices.Contains(best, 0) {
		return 0
	}
	for _, weight := range best {
		sum += weight
	}
	return sum
}

func (f field) match(words []string, typed string) (best int) {
	if f.joined {
		whole := strings.Join(words, "")
		if f.weight == weightCode {
			switch {
			case whole == typed:
				return weightCode
			case strings.HasPrefix(whole, typed):
				return weightCodeStart
			}
			return 0
		}
		best = f.rate(whole, typed, true)
	}
	for i, word := range words {
		best = max(best, f.rate(word, typed, i == 0))
	}
	return best
}

func (f field) rate(word, typed string, atStart bool) int {
	if !strings.HasPrefix(word, typed) {
		return 0
	}
	weight := f.weight
	if word == typed {
		weight += addWhole
	}
	if atStart {
		weight += addStart
	}
	return weight
}

// "Öl" is the same as "oel", and the form "ol" is for a person who types no umlaut. The combining sign is the form of macOS.
var withUmlauts, withoutUmlauts = func() (with, without *strings.Replacer) {
	plain := []string{"ß", "ss", "æ", "ae", "œ", "oe"}
	for _, sign := range strings.Split("&.'’‘\u0300\u0301\u0302\u0303\u0304\u0306\u0307\u0308\u030a\u030b\u030c\u0327\u0328", "") {
		plain = append(plain, sign, "")
	}
	for _, letters := range strings.Fields("aàáâãäåāăą cçćĉċč dďđ eèéêëēĕėęě gĝğġģ hĥħ iìíîïĩīĭįı jĵ kķ lĺļľłŀ nñńņň oòóôõöøōŏő rŕŗř sśŝşšș tţťŧț uùúûüũūŭůűų wŵ yýÿŷ zźżž") {
		for _, accent := range letters[1:] {
			plain = append(plain, string(accent), letters[:1])
		}
	}
	umlauts := []string{"ä", "ae", "ö", "oe", "ü", "ue", "a\u0308", "ae", "o\u0308", "oe", "u\u0308", "ue"}
	return strings.NewReplacer(append(umlauts, plain...)...), strings.NewReplacer(plain...)
}()

// split returns the words of a text in small letters without accents.
func split(text string, form *strings.Replacer) []string {
	return strings.FieldsFunc(form.Replace(strings.ToLower(text)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
