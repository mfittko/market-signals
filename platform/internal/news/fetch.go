// Package news fetches the free news sources the Node engine polls (Google News, GDELT, Al Jazeera, OilPrice and
// Yahoo Finance) and stores them in the news table with the Node rules, so rows fetched here and rows imported from
// Node share one (instrument, url) key space.
package news

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	perSource = 10
	total     = 30
	window    = 12 * time.Hour
	gdeltGap  = 5 * time.Second
	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"

	googleNewsURL = "https://news.google.com/rss/search"
	gdeltURL      = "https://api.gdeltproject.org/api/v2/doc/doc"
	alJazeeraURL  = "https://www.aljazeera.com/xml/rss/all.xml"
	oilPriceURL   = "https://oilprice.com/rss/main"
	yahooURL      = "https://feeds.finance.yahoo.com/rss/2.0/headline"
)

// Query is one instrument's entry in config/news-queries.json.
type Query struct {
	Query       string `json:"query"`
	YahooSymbol string `json:"yahooSymbol"` // "" skips the Yahoo source
}

// Item is one normalized article. The zero Time, "" Summary, nil Tone and nil Themes store as NULL.
type Item struct {
	Source     string
	Title      string
	Time       time.Time
	Summary    string
	URL        string
	Tone       *float64
	Themes     []string
	Escalation bool
}

// Sources fetches the free sources. Client and Log must be non-nil.
type Sources struct {
	Client *http.Client
	Log    *slog.Logger
	Now    func() time.Time // nil means time.Now

	// Base URLs; "" means the live one. Tests point them at a fake server.
	GoogleNews, GDELT, AlJazeera, OilPrice, Yahoo string
}

// Throttle keeps GDELT calls 5 s apart, the GDELT per-address limit; the first call never waits. One Throttle is
// shared by the fetches of one poll. Now and Sleep nil mean the real clock.
type Throttle struct {
	Now   func() time.Time
	Sleep func(time.Duration)

	mu   sync.Mutex
	last time.Time
}

// Wait sleeps the rest of the gap since the last call.
func (t *Throttle) Wait() {
	t.mu.Lock()
	defer t.mu.Unlock()
	now, sleep := t.Now, t.Sleep
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	if !t.last.IsZero() {
		if wait := gdeltGap - now().Sub(t.last); wait > 0 {
			sleep(wait)
		}
	}
	t.last = now()
}

func or(s, live string) string {
	if s == "" {
		return live
	}
	return s
}

// uriComponent escapes v as JS encodeURIComponent does. QueryEscape writes a space as "+" and escapes the five marks
// encodeURIComponent keeps; a literal "%" or "+" in v is escaped first, so each replacement undoes exactly one of those.
var uriComponent = strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*")

// Fetch asks every source in parallel, each with its own timeout, which for GDELT starts after gdelt.Wait. A failing
// source logs and adds nothing. It returns the items of the last 12 hours and the undated ones, deduped, newest first,
// at most 30. gdelt nil means no throttle. The window ends at the time of the call, as in Node. An empty query logs
// and asks no source, as Node refuses it, so a missing query never stores the query-independent feeds.
func (s *Sources) Fetch(ctx context.Context, q Query, timeout time.Duration, gdelt *Throttle) []Item {
	if q.Query == "" {
		s.Log.Warn("news fetch without a query")
		return nil
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	type source struct{ name, url string }
	enc := func(v string) string { return uriComponent.Replace(url.QueryEscape(v)) }
	list := []source{
		{"google-news", or(s.GoogleNews, googleNewsURL) + "?q=" + enc(q.Query) + "&hl=en-US&gl=US&ceid=US:en"},
		{"gdelt", or(s.GDELT, gdeltURL) + "?query=" + enc(q.Query) + "&mode=artlist&format=json&timespan=12h&sort=datedesc"},
		{"al-jazeera", or(s.AlJazeera, alJazeeraURL)},
		{"oilprice", or(s.OilPrice, oilPriceURL)},
	}
	if q.YahooSymbol != "" {
		list = append(list, source{"yahoo", or(s.Yahoo, yahooURL) + "?s=" + enc(q.YahooSymbol) + "&region=US&lang=en-US"})
	}
	results := make([][]Item, len(list))
	var wg sync.WaitGroup
	for i, src := range list {
		wg.Go(func() {
			if src.name == "gdelt" && gdelt != nil {
				gdelt.Wait()
			}
			items, err := s.get(ctx, src.name, src.url, timeout)
			if err != nil {
				s.Log.Warn("news source failed", "source", src.name, "err", err)
				return
			}
			results[i] = items[:min(len(items), perSource)]
		})
	}
	wg.Wait()
	return merge(slices.Concat(results...), now)
}

func (s *Sources) get(ctx context.Context, name, u string, timeout time.Duration) ([]Item, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if name == "gdelt" {
		req.Header.Set("Accept", "application/json")
	} else {
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Accept", "*/*")
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	// As Node res.text(): drop a BOM and replace bad UTF-8. shortcut: a run of bad bytes collapses to one U+FFFD where
	// Node writes one per maximal bad sequence; upgrade if a feed sends bad bytes inside a url or title we dedupe on.
	text := strings.TrimPrefix(strings.ToValidUTF8(string(body), string(utf8.RuneError)), string(rune(0xFEFF)))
	if name == "gdelt" {
		return gdeltItems([]byte(text))
	}
	return rssItems(name, text), nil
}

// merge keeps the items inside the window (edge included) and the undated ones, keeps the first item per url and per
// normalized title, sorts newest first with the undated last, and caps the result.
func merge(items []Item, now time.Time) []Item {
	cutoff := now.Truncate(time.Millisecond).Add(-window)
	seenURL, seenTitle := map[string]bool{}, map[string]bool{}
	var out []Item
	for _, it := range items {
		if !it.Time.IsZero() && it.Time.Before(cutoff) {
			continue
		}
		t := normTitle(it.Title)
		if it.URL != "" && seenURL[it.URL] || t != "" && seenTitle[t] {
			continue
		}
		seenURL[it.URL], seenTitle[t] = true, true
		out = append(out, it)
	}
	key := func(it Item) int64 {
		if it.Time.IsZero() {
			return 0
		}
		return it.Time.UnixMilli()
	}
	sort.SliceStable(out, func(i, j int) bool { return key(out[i]) > key(out[j]) })
	return out[:min(len(out), total)]
}
