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
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// nodeItem is one item as the Node engine normalizes it, read from testdata/node.json, which
// scripts/record-news-golden.mjs records.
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

// sources points every source at one test server, which passes the source name (the path) to h.
func sources(t *testing.T, h func(source string, w http.ResponseWriter, r *http.Request)) *Sources {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h(strings.TrimPrefix(r.URL.Path, "/"), w, r)
	}))
	t.Cleanup(srv.Close)
	return &Sources{Client: srv.Client(), Log: slog.New(slog.DiscardHandler), GoogleNews: srv.URL + "/google-news",
		GDELT: srv.URL + "/gdelt", AlJazeera: srv.URL + "/al-jazeera", OilPrice: srv.URL + "/oilprice", Yahoo: srv.URL + "/yahoo"}
}

func TestFetchMergeMatchesNode(t *testing.T) {
	for _, m := range loadGolden(t).Merges {
		s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, m.Bodies[source]) })
		s.Now = func() time.Time { return m.Now }
		sameItems(t, m.Name, s.Fetch(context.Background(), Query{Query: "oil", YahooSymbol: "CL=F"}, time.Second, nil), m.Items)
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
			note("q=%s ua=%t;", r.URL.Query().Get("q"), strings.Contains(r.UserAgent(), "Chrome/"))
			w.WriteHeader(http.StatusInternalServerError)
		case "gdelt":
			note("query=%s accept=%s;", r.URL.Query().Get("query"), r.Header.Get("Accept"))
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		default:
			if source == "yahoo" {
				note("s=%s;", r.URL.Query().Get("s"))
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
	items := s.Fetch(context.Background(), Query{Query: query, YahooSymbol: "^GSPC"}, timeout, nil)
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
	for _, want := range []string{"q=" + query + " ua=true;", "query=" + query + " accept=application/json;", "s=^GSPC;"} {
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
	for _, it := range s.Fetch(context.Background(), Query{Query: query}, timeout, nil) {
		if it.Source == "yahoo" {
			t.Error("a query without a Yahoo symbol returned a Yahoo item")
		}
	}
	if strings.Contains(strings.TrimPrefix(seen(), before), "s=") {
		t.Error("a query without a Yahoo symbol asked Yahoo")
	}
}

func TestThrottleKeepsGDELTCallsApart(t *testing.T) {
	clock := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	th := &Throttle{Now: func() time.Time { return clock }, Sleep: func(d time.Duration) { slept = append(slept, d); clock = clock.Add(d) }}
	th.Wait()
	clock = clock.Add(2 * time.Second)
	th.Wait()
	clock = clock.Add(6 * time.Second)
	th.Wait()
	if want := []time.Duration{3 * time.Second}; !reflect.DeepEqual(slept, want) {
		t.Errorf("slept %v, want %v", slept, want)
	}
}

func TestGDELTTimeoutStartsAfterTheWait(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "fixtures", "sentinel_gdelt.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		if source != "gdelt" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		time.Sleep(200 * time.Millisecond)
		w.Write(body)
	})
	s.Now = func() time.Time { return time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC) }
	th := &Throttle{Sleep: func(time.Duration) { time.Sleep(300 * time.Millisecond) }}
	th.Wait()
	// The wait (300 ms) plus the reply (200 ms) exceed the 400 ms timeout; the reply alone does not.
	if items := s.Fetch(context.Background(), Query{Query: "oil"}, 400*time.Millisecond, th); len(items) != 2 {
		t.Errorf("%d items, want the 2 GDELT items", len(items))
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
	}
	for i, want := range []int{2, 0} {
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
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows\n got %+v\nwant %+v", got, want)
	}
}

func TestQueryFileDecodes(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "news-queries.json"))
	if err != nil {
		t.Fatal(err)
	}
	var queries map[string]Query
	if err := json.Unmarshal(b, &queries); err != nil {
		t.Fatal(err)
	}
	if q := queries["SPX500/USD"]; len(queries) != 7 || !strings.Contains(q.Query, "S&P 500") || q.YahooSymbol != "^GSPC" {
		t.Errorf("queries %+v", queries)
	}
}
