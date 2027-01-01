package alpaca

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/search"
)

// The limits of the list of names. Each other request of the client keeps its own limits.
const (
	namesWait  = 30 * time.Second
	maxNames   = 16 << 20
	namesAge   = 24 * time.Hour // then a search loads the list again
	namesRetry = time.Minute    // after a failure
	maxMatches = 8
)

// namesPath asks for the active US stocks and funds of each exchange except OTC.
const namesPath = "/v2/assets?status=active&asset_class=us_equity&exchange=AMEX,ARCA,BATS,NYSE,NASDAQ,NYSEARCA,TXSE"

// Names finds the stocks and funds of Alpaca by the words of their names. The list exists only in memory, and the first
// search loads it. The zero value is ready.
type Names struct {
	mu      sync.Mutex
	loading bool
	next    time.Time // no load starts before. In UTC, which drops the monotonic clock: that one stops while a Mac sleeps.
	list    *nameList // the last good one, which never changes; nil before it
}

type nameList struct {
	index     search.Index
	exchanges map[string]string // by ticker
	loadedAt  time.Time
}

// NameMatches is the answer of a search. State is loading, ready or failed. An old list stays ready, also after a failed load.
// LoadedAt is nil without a list.
type NameMatches struct {
	State    string      `json:"state"`
	Matches  []NameMatch `json:"matches"`
	LoadedAt *time.Time  `json:"loadedAt,omitempty"`
}

type NameMatch struct {
	Ticker   string `json:"ticker"`
	Name     string `json:"name"`
	Exchange string `json:"exchange"`
}

// Find answers at once from the list that is there. When a load is due it starts one, which outlives the caller. All
// callers share one load. network is the one of ReadAccount.
func (n *Names) Find(key Key, network http.RoundTripper, text string) NameMatches {
	n.mu.Lock()
	if !n.loading && !time.Now().Before(n.next) {
		n.loading = true
		go n.load(key, network)
	}
	list, loading := n.list, n.loading
	n.mu.Unlock()
	out := NameMatches{State: "failed", Matches: []NameMatch{}}
	switch {
	case list != nil:
		out.State, out.LoadedAt = "ready", &list.loadedAt
	case loading:
		out.State = "loading"
		return out
	default:
		return out
	}
	found := list.index.FindNames(text)
	for _, it := range found[:min(len(found), maxMatches)] {
		out.Matches = append(out.Matches, NameMatch{it.Ticker, it.Name, list.exchanges[it.Ticker]})
	}
	return out
}

func (n *Names) load(key Key, network http.RoundTripper) {
	list, err := readNames(key, network)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.loading = false
	if err != nil {
		n.next = time.Now().UTC().Add(namesRetry)
		return
	}
	n.list, n.next = list, list.loadedAt.Add(namesAge)
}

// readNames leaves out each asset that ReadAsset would refuse, and each one after the first with the same ticker. A list
// without any usable asset is no usable answer.
func readNames(key Key, network http.RoundTripper) (*nameList, error) {
	client := newClient(network)
	client.Timeout = namesWait
	status, data := requestBy(context.Background(), client, key, http.MethodGet, namesPath, nil, maxNames)
	var assets []Asset
	if err := decode(key, status, data, &assets); err != nil {
		return nil, err
	}
	exchanges, items := map[string]string{}, []search.Item{}
	for _, a := range assets {
		a, err := a.checked()
		if err != nil || exchanges[a.Ticker] != "" {
			continue
		}
		exchanges[a.Ticker] = a.Exchange
		// without a market, because "stock" would match each company
		items = append(items, search.Item{Symbol: a.Ticker, Ticker: a.Ticker, Name: a.Name, Fund: marketdata.IsAlpacaFund(a.Ticker, a.Name), Metadata: search.BuiltIn("", a.Ticker)})
	}
	if len(items) == 0 {
		return nil, ErrUnreachable
	}
	return &nameList{search.NewIndex(items), exchanges, time.Now().UTC()}, nil
}
