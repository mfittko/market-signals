package news

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// nodeItem is one item of testdata/node.json, frozen data that was recorded from the Node engine.
type nodeItem struct {
	Source     string   `json:"source"`
	Title      string   `json:"title"`
	TimeIso    *string  `json:"timeIso"`
	Summary    *string  `json:"summary"`
	URL        *string  `json:"url"`
	Tone       *float64 `json:"tone"`
	Themes     []string `json:"themes"`
	Escalation bool     `json:"escalation"`
}

type golden struct {
	Fixtures []struct {
		File, Source string
		Items        []nodeItem
	}
	Escalation []struct {
		Title   string
		Summary *string
		Tone    *float64
		Want    bool
	}
	Merges []struct {
		Name   string
		Now    time.Time
		Bodies map[string]string
		Items  []nodeItem
	}
}

func loadGolden(t *testing.T) golden {
	t.Helper()
	b, err := os.ReadFile("testdata/node.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// asNode renders a Go item in the Node shape. Times render as UTC milliseconds, so equal strings are equal instants.
func asNode(it Item) nodeItem {
	n := nodeItem{Source: it.Source, Title: it.Title, Tone: it.Tone, Themes: it.Themes, Escalation: it.Escalation}
	if !it.Time.IsZero() {
		s := it.Time.UTC().Format("2006-01-02T15:04:05.000Z")
		n.TimeIso = &s
	}
	if it.Summary != "" {
		n.Summary = &it.Summary
	}
	if it.URL != "" {
		n.URL = &it.URL
	}
	return n
}

func sameItems(t *testing.T, name string, got []Item, want []nodeItem) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d items, want %d", name, len(got), len(want))
	}
	for i := range got {
		if g := asNode(got[i]); !reflect.DeepEqual(g, want[i]) {
			gj, _ := json.Marshal(g)
			wj, _ := json.Marshal(want[i])
			t.Errorf("%s item %d:\n got %s\nwant %s", name, i, gj, wj)
		}
	}
}

func TestParseMatchesNode(t *testing.T) {
	for _, f := range loadGolden(t).Fixtures {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "fixtures", f.File))
		if err != nil {
			t.Fatal(err)
		}
		var items []Item
		if f.Source == "gdelt" {
			if items, err = gdeltItems(b); err != nil {
				t.Fatal(err)
			}
		} else {
			items = rssItems(f.Source, string(b))
		}
		sameItems(t, f.File, items, f.Items)
	}
}

func TestEscalatesMatchesNode(t *testing.T) {
	for _, c := range loadGolden(t).Escalation {
		summary := ""
		if c.Summary != nil {
			summary = *c.Summary
		}
		if got := Escalates(c.Title, summary, c.Tone); got != c.Want {
			t.Errorf("Escalates(%q, %q, %v) = %v, want %v", c.Title, summary, c.Tone, got, c.Want)
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// sources answers every source from h without a network, so it also works on the clock of synctest. h gets the source
// name (the path).
func sources(t *testing.T, h func(source string, w http.ResponseWriter, r *http.Request)) *Sources {
	t.Helper()
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		w, done := httptest.NewRecorder(), make(chan struct{})
		go func() { defer close(done); h(strings.TrimPrefix(r.URL.Path, "/"), w, r) }()
		select {
		case <-r.Context().Done():
		case <-done:
		}
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return w.Result(), nil
	})}
	const url = "http://news.test"
	return &Sources{Client: client, Log: slog.New(slog.DiscardHandler), GoogleNews: url + "/google-news",
		GDELT: url + "/gdelt", AlJazeera: url + "/al-jazeera", OilPrice: url + "/oilprice", Yahoo: url + "/yahoo"}
}

func fetchAll(s *Sources, q Query, timeout time.Duration, gdelt *Throttle) []Item {
	items, _ := s.Fetch(context.Background(), q, nil, timeout, gdelt, func([]Item, map[string]bool) {})
	return items
}

func TestFetchMergeMatchesNode(t *testing.T) {
	for _, m := range loadGolden(t).Merges {
		synctest.Test(t, func(t *testing.T) {
			s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
				if source != "gdelt" { // a later GDELT comes after the others, unlike in Node
					time.Sleep(time.Second)
				}
				fmt.Fprint(w, m.Bodies[source])
			})
			s.Now = func() time.Time { return m.Now }
			sameItems(t, m.Name, fetchAll(s, Query{Query: "oil", YahooSymbol: "CL=F"}, sourceTimeout, nil), m.Items)
		})
	}
}

func TestFetchIsolatesFailingAndSlowSources(t *testing.T) {
	const query = "(S&P 500 OR oil)"
	var mu sync.Mutex
	var requests strings.Builder
	note := func(format string, a ...any) { mu.Lock(); fmt.Fprintf(&requests, format, a...); mu.Unlock() }
	seen := func() string { mu.Lock(); defer mu.Unlock(); return requests.String() }
	var log bytes.Buffer
	delay := map[string]time.Duration{"al-jazeera": 150 * time.Millisecond, "oilprice": 75 * time.Millisecond}
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		switch source {
		case "google-news":
			note("%s ua=%t;", r.URL.RawQuery, strings.Contains(r.UserAgent(), "Chrome/"))
			w.WriteHeader(http.StatusInternalServerError)
		case "gdelt":
			note("%s accept=%s;", r.URL.RawQuery, r.Header.Get("Accept"))
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		default:
			if source == "yahoo" {
				note("yahoo %s;", r.URL.RawQuery)
			}
			time.Sleep(delay[source])
			fmt.Fprintf(w, `<rss><item><title>%[1]s item</title><link>https://n.example/%[1]s</link>`+
				`<pubDate>Thu, 23 Jul 2026 11:00:00 GMT</pubDate></item></rss>`, source)
		}
	})
	s.Log = slog.New(slog.NewTextHandler(&log, nil))
	s.Now = func() time.Time { return time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC) }

	timeout := 400 * time.Millisecond
	start := time.Now()
	items := fetchAll(s, Query{Query: query, YahooSymbol: "^GSPC"}, timeout, nil)
	if elapsed := time.Since(start); elapsed > timeout+time.Second {
		t.Errorf("Fetch took %v, want at most the timeout plus a margin", elapsed)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Source)
	}
	// Equal times keep the source order, whatever order the replies arrived in.
	if want := []string{"al-jazeera", "oilprice", "yahoo"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sources %v, want %v", got, want)
	}
	// The query is escaped as Node encodeURIComponent escapes it: a space as %20, parentheses kept.
	const escaped = "(S%26P%20500%20OR%20oil)"
	for _, want := range []string{"q=" + escaped + "%20when%3A12h&hl=en-US&gl=US&ceid=US:en ua=true;",
		"query=" + escaped + "&mode=artlist&format=json&timespan=12h&sort=datedesc accept=application/json;", "yahoo s=%5EGSPC&region=US&lang=en-US;"} {
		if !strings.Contains(seen(), want) {
			t.Errorf("requests %q lack %q", seen(), want)
		}
	}
	for _, want := range []string{"source=google-news", "source=gdelt"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("log %q lacks %q", log.String(), want)
		}
	}

	before := seen()
	for _, it := range fetchAll(s, Query{Query: query}, timeout, nil) {
		if it.Source == "yahoo" {
			t.Error("a query without a Yahoo symbol returned a Yahoo item")
		}
	}
	if strings.Contains(strings.TrimPrefix(seen(), before), "yahoo ") {
		t.Error("a query without a Yahoo symbol asked Yahoo")
	}
}

func TestThrottleKeepsGDELTCallsApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		th := new(Throttle)
		var slept []time.Duration
		for _, pause := range []time.Duration{0, 2 * time.Second, 6 * time.Second} {
			time.Sleep(pause)
			start := time.Now()
			if err := th.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			slept = append(slept, time.Since(start))
		}
		if want := []time.Duration{0, 3 * time.Second, 0}; !reflect.DeepEqual(slept, want) {
			t.Errorf("slept %v, want %v", slept, want)
		}
	})
}

func TestGDELTTimeoutStartsAfterTheWait(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "fixtures", "sentinel_gdelt.json"))
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
			if source != "gdelt" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			time.Sleep(12 * time.Second)
			w.Write(body)
		})
		s.Now = func() time.Time { return time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC) }
		th := new(Throttle)
		if err := th.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		// The wait (5 s) plus the reply (12 s) exceed the 15 s timeout; the reply alone does not.
		if items := fetchAll(s, Query{Query: "oil"}, sourceTimeout, th); len(items) != 2 {
			t.Errorf("%d items, want the 2 GDELT items", len(items))
		}
	})
}

func TestFetchWindowEndsAtTheCall(t *testing.T) {
	var mu sync.Mutex
	clock := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		clock = clock.Add(time.Minute) // the clock moves while the sources answer
		mu.Unlock()
		if source == "oilprice" {
			fmt.Fprint(w, `<rss><item><title>Edge</title><link>https://n.example/edge</link><pubDate>Thu, 23 Jul 2026 00:00:00 GMT</pubDate></item></rss>`)
		}
	})
	s.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	if items := fetchAll(s, Query{Query: "oil"}, time.Second, nil); len(items) != 1 {
		t.Errorf("%d items, want the item 12 h before the call", len(items))
	}
}

func TestASecondReadDropsTheOldItemsOfAFeed(t *testing.T) {
	now := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		if source != "gdelt" {
			fmt.Fprintf(w, `<rss><item><title>%[1]s late</title><link>https://n.example/%[1]s/1</link><pubDate>Thu, 23 Jul 2026 10:45:00 GMT</pubDate></item>`+
				`<item><title>%[1]s old</title><link>https://n.example/%[1]s/2</link><pubDate>Thu, 23 Jul 2026 09:00:00 GMT</pubDate></item>`+
				`<item><title>%[1]s undated</title><link>https://n.example/%[1]s/3</link></item></rss>`, source)
		}
	})
	s.Now = func() time.Time { return now }
	last := now.Add(-30 * time.Minute)
	for _, c := range []struct {
		good map[string]time.Time
		old  []string
	}{
		{nil, []string{"google-news old", "al-jazeera old", "oilprice old", "yahoo old"}},
		{map[string]time.Time{"google-news": last, "al-jazeera": last, "oilprice": last, "yahoo": last}, []string{"google-news old"}},
	} {
		items, _ := s.Fetch(t.Context(), Query{Query: "oil", YahooSymbol: "CL=F"}, c.good, time.Second, nil, func([]Item, map[string]bool) {})
		var got []string
		for _, it := range items {
			if strings.HasSuffix(it.Title, " old") {
				got = append(got, it.Title)
			}
		}
		if !reflect.DeepEqual(got, c.old) || len(items) != 8+len(c.old) {
			t.Errorf("last read %v: %d items with %q, want %q and the 8 others", c.good, len(items), got, c.old)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestGDELTReadsOddArticles(t *testing.T) {
	items, err := gdeltItems([]byte(`{"articles":[
		{"url":5,"title":"Odd url","seendate":"20260723T090500Z","tone":"-6"},
		{"url":"https://n.example/b","title":["x"],"seendate":20260723,"tone":null},
		"not an object",
		{"url":"https://n.example/c","title":"Text tone","tone":"abc","themes":"A; B;"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	sameItems(t, "odd articles", items, []nodeItem{
		{Source: "gdelt", Title: "Odd url", TimeIso: ptr("2026-07-23T09:05:00.000Z"), Tone: ptr(-6.0), Escalation: true},
		{Source: "gdelt", URL: ptr("https://n.example/b")},
		{Source: "gdelt"},
		{Source: "gdelt", Title: "Text tone", URL: ptr("https://n.example/c"), Themes: []string{"A", "B"}},
	})
	for _, body := range []string{`{}`, `{"articles":{}}`, `[1]`, `null`} {
		if items, err := gdeltItems([]byte(body)); err != nil || len(items) != 0 {
			t.Errorf("%s: %d items, %v; want none and no error", body, len(items), err)
		}
	}
	for _, body := range []string{``, `not json`} {
		if _, err := gdeltItems([]byte(body)); err == nil {
			t.Errorf("%q: no error", body)
		}
	}
}

func TestFetchReadsBodiesAsNodeText(t *testing.T) {
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		switch source {
		case "gdelt":
			fmt.Fprint(w, "\xEF\xBB\xBF"+`{"articles":[{"url":"https://n.example/g","title":"After a BOM"}]}`)
		case "oilprice":
			fmt.Fprint(w, "<rss><item><title>Bad \xff\xfe bytes</title><link>https://n.example/o</link></item></rss>")
		}
	})
	s.Now = func() time.Time { return time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC) }
	var got []string
	for _, it := range fetchAll(s, Query{Query: "oil"}, time.Second, nil) {
		got = append(got, it.Title)
	}
	if want := []string{"After a BOM", "Bad " + string(utf8.RuneError) + " bytes"}; !reflect.DeepEqual(got, want) {
		t.Errorf("titles %q, want %q", got, want)
	}
}

func TestStoreWritesNodeRows(t *testing.T) {
	ctx := context.Background()
	d := testutil.DB(t)
	now := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)
	tone := -6.5
	items := []Item{
		{Source: "gdelt", Title: "A", Time: time.Date(2026, 7, 23, 9, 0, 0, 123e6, time.UTC), URL: "https://n.example/a",
			Tone: &tone, Themes: []string{"X", "Y"}, Escalation: true},
		{Source: "yahoo", Title: "B", Summary: "s", URL: "https://n.example/b"},
		{Source: "yahoo", URL: "https://n.example/no-title"},
		{Source: "yahoo", Title: "No url"},
		// An empty theme list stores as '[]', as Node JSON.stringify([]) does.
		{Source: "gdelt", Title: "C", URL: "https://n.example/c", Themes: []string{}},
		// 10000-01-01T04:00Z in UTC: the item stores undated and the batch still stores.
		{Source: "oilprice", Title: "D", URL: "https://n.example/d", Time: parseTime("Fri, 31 Dec 9999 23:00:00 -0500")},
	}
	for i, want := range []int{4, 0} {
		if n, err := Store(ctx, d, "WTICO/USD", items, now); err != nil || n != want {
			t.Fatalf("store %d: added %d, %v; want %d", i, n, err, want)
		}
	}
	if n, err := Store(ctx, d, "WTICO/USD", []Item{{Source: "oilprice", Title: "A changed", URL: "https://n.example/a"}}, now); err != nil || n != 0 {
		t.Fatalf("changed title: added %d, %v; want 0", n, err)
	}
	if n, err := Store(ctx, d, "BCO/USD", items[:1], now); err != nil || n != 1 {
		t.Fatalf("other instrument: added %d, %v; want 1", n, err)
	}

	type row struct {
		source, title, url, fetchedAt, provider string
		time, summary, themes                   sql.NullString
		tone                                    sql.NullFloat64
		escalation                              int
	}
	// The casts read the stored text; the driver would scan a TIMESTAMP column as a time.
	rows, err := d.QueryContext(ctx, `SELECT source, title, CAST(time AS TEXT), summary, url, tone, themes, escalation, CAST(fetched_at AS TEXT), provider
		FROM news WHERE instrument = 'WTICO/USD' ORDER BY url`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.source, &r.title, &r.time, &r.summary, &r.url, &r.tone, &r.themes, &r.escalation, &r.fetchedAt, &r.provider); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	fetched := db.TS(now)
	want := []row{
		{source: "gdelt", title: "A", url: "https://n.example/a", fetchedAt: fetched, provider: "gdelt",
			time: sql.NullString{String: "2026-07-23T09:00:00.123000Z", Valid: true}, themes: sql.NullString{String: `["X","Y"]`, Valid: true},
			tone: sql.NullFloat64{Float64: -6.5, Valid: true}, escalation: 1},
		{source: "yahoo", title: "B", url: "https://n.example/b", fetchedAt: fetched, provider: "yahoo",
			summary: sql.NullString{String: "s", Valid: true}},
		{source: "gdelt", title: "C", url: "https://n.example/c", fetchedAt: fetched, provider: "gdelt",
			themes: sql.NullString{String: "[]", Valid: true}},
		{source: "oilprice", title: "D", url: "https://n.example/d", fetchedAt: fetched, provider: "oilprice"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows\n got %+v\nwant %+v", got, want)
	}
}

func TestParseTimeKeepsFourDigitYears(t *testing.T) {
	for s, want := range map[string]string{
		"Fri, 31 Dec 9999 23:00:00 -0500": "",
		"Sat, 1 Jan 0000 00:30:00 +0100":  "",
		"9999-12-31T23:00:00-05:00":       "",
		"Fri, 31 Dec 9999 23:00:00 +0000": "9999-12-31T23:00:00Z",
		"Sat, 1 Jan 0000 00:30:00 +0000":  "0000-01-01T00:30:00Z",
	} {
		got := ""
		if tm := parseTime(s); !tm.IsZero() {
			got = tm.UTC().Format(time.RFC3339)
		}
		if got != want {
			t.Errorf("parseTime(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestFetchWithoutQueryAsksNoSource(t *testing.T) {
	var mu sync.Mutex
	asked := 0
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		fmt.Fprint(w, `<rss><item><title>Any</title><link>https://n.example/any</link></item></rss>`)
	})
	if items := fetchAll(s, Query{YahooSymbol: "CL=F"}, time.Second, nil); items != nil {
		t.Errorf("items %+v, want none", items)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked != 0 {
		t.Errorf("%d requests, want none", asked)
	}
}

func TestQueryFileDecodes(t *testing.T) {
	queries, err := LoadQueries(filepath.Join("..", "..", "..", "config", "news-queries.json"))
	if err != nil {
		t.Fatal(err)
	}
	if q := queries["SPX500/USD"]; len(queries) != 7 || !strings.Contains(q.Query, "S&P 500") || q.YahooSymbol != "^GSPC" {
		t.Errorf("queries %+v", queries)
	}
}
