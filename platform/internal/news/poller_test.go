package news

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var pollNow = time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)

// fakePoll is a poller on a fresh database with jobOwner.news set to owner and watchers stored. Every google-news
// request is recorded by its query, and answers one item per query; the other sources fail unless fail is false.
type fakePoll struct {
	p    *Poller
	d    *sql.DB
	mu   sync.Mutex
	asks []string // google-news queries, in request order
	all  int      // requests to any source
	fail bool     // every source answers 500
}

func newFakePoll(t *testing.T, owner, watchers string, queries map[string]Query) *fakePoll {
	t.Helper()
	f := &fakePoll{d: testutil.DB(t)}
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, f.d, settings.FromAPI, map[string]any{"watchers": watchers}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(ctx, f.d, settings.FromOperator, map[string]any{settings.JobOwnerKey("news"): owner}, nil); err != nil {
		t.Fatal(err)
	}
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.all++
		if source == "google-news" {
			f.asks = append(f.asks, r.URL.Query().Get("q"))
		}
		if f.fail || source != "google-news" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		q := r.URL.Query().Get("q")
		fmt.Fprintf(w, `<rss><item><title>Story %s</title><link>https://n.example/%s</link></item></rss>`, q, q)
	})
	now := pollNow
	f.p = &Poller{DB: f.d, Sources: s, Queries: queries, Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return now }, Sleep: func(time.Duration) {}}
	return f
}

func (f *fakePoll) at(t time.Time) { f.p.Now = func() time.Time { return t } }

func (f *fakePoll) requests() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.all, append([]string(nil), f.asks...)
}

// rows lists instrument's stored rows as "source|title|fetched_at|provider", ordered by url.
func rows(t *testing.T, d *sql.DB, instrument string) []string {
	t.Helper()
	rs, err := d.Query(`SELECT source, title, '' || fetched_at, COALESCE(provider, 'NULL'), COALESCE(time, 'NULL') FROM news
		WHERE instrument = ? ORDER BY url`, instrument)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var source, title, fetched, provider, tm string
		if err := rs.Scan(&source, &title, &fetched, &provider, &tm); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Join([]string{source, title, fetched, provider, tm}, "|"))
	}
	return out
}

func queriesFor(instruments ...string) map[string]Query {
	out := map[string]Query{}
	for _, i := range instruments {
		out[i] = Query{Query: "q" + i[:1]}
	}
	return out
}

func TestPollIdlesWhileNodeOwnsNews(t *testing.T) {
	f := newFakePoll(t, "node", "A/USD", queriesFor("A/USD"))
	if err := f.p.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.requests(); n != 0 {
		t.Errorf("%d source requests, want none", n)
	}
	var count int
	if err := f.d.QueryRow(`SELECT COUNT(*) FROM news`).Scan(&count); err != nil || count != 0 {
		t.Errorf("%d news rows (%v), want none", count, err)
	}
}

func TestPollFetchesTheFirstFourDueInstrumentsInSortedOrder(t *testing.T) {
	// 0/USD sorts first and is watched without a query; A/USD is watched on two timeframes
	f := newFakePoll(t, "go", "F/USD|M5,B/USD,A/USD|H1,A/USD|M5,C/USD,D/USD,E/USD,0/USD",
		queriesFor("A/USD", "B/USD", "C/USD", "D/USD", "E/USD", "F/USD"))
	seed := func(instrument string, age time.Duration) {
		if _, err := f.d.Exec(`INSERT INTO news (instrument, source, title, url, fetched_at) VALUES (?, 'gdelt', 'Old', ?, ?)`,
			instrument, "https://old.example/"+instrument, db.TS(pollNow.Add(-age))); err != nil {
			t.Fatal(err)
		}
	}
	seed("B/USD", 8*time.Minute) // exactly 8 minutes old is fresh, as in Node
	seed("C/USD", 8*time.Minute+time.Millisecond)
	if err := f.p.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, asks := f.requests(); !reflect.DeepEqual(asks, []string{"qA", "qC", "qD", "qE"}) {
		t.Errorf("fetched %q, want the first four due in sorted order", asks)
	}
}

func TestPollStoresItemsAndOneMarkerPerInstrument(t *testing.T) {
	ctx := context.Background()
	f := newFakePoll(t, "go", "A/USD", queriesFor("A/USD"))
	if err := f.p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	ts := db.TS(pollNow)
	want := []string{
		"google-news|Story qA|" + ts + "|google-news|NULL",
		"poll-marker|poll marker: A/USD|" + ts + "|NULL|NULL",
	}
	if got := rows(t, f.d, "A/USD"); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	var url string
	if err := f.d.QueryRow(`SELECT url FROM news WHERE source = 'poll-marker'`).Scan(&url); err != nil || url != "local://news-poll-marker/A/USD" {
		t.Errorf("marker url %q (%v)", url, err)
	}

	// within 8 minutes nothing is due
	f.at(pollNow.Add(8 * time.Minute))
	if err := f.p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.requests(); n != 4 {
		t.Fatalf("%d requests after the fresh tick, want the 4 of the first tick", n)
	}

	// every source fails: nothing is stored, but the marker advances
	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	later := pollNow.Add(9 * time.Minute)
	f.at(later)
	if err := f.p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	want[1] = "poll-marker|poll marker: A/USD|" + db.TS(later) + "|NULL|NULL"
	if got := rows(t, f.d, "A/USD"); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows after the failed fetch %q, want %q", got, want)
	}
}

func TestPollGoesOnPastAFailingInstrument(t *testing.T) {
	f := newFakePoll(t, "go", "A/USD,B/USD,C/USD", queriesFor("A/USD", "B/USD", "C/USD"))
	if _, err := f.d.Exec(`CREATE TRIGGER fail_b BEFORE INSERT ON news WHEN NEW.instrument = 'B/USD' AND NEW.source <> 'poll-marker'
		BEGIN SELECT RAISE(ABORT, 'store refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.p.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, inst := range []string{"A/USD", "C/USD"} {
		if got := rows(t, f.d, inst); len(got) != 2 || !strings.HasPrefix(got[1], "poll-marker|") {
			t.Errorf("%s rows %q, want an item and a marker", inst, got)
		}
	}
	if got := rows(t, f.d, "B/USD"); len(got) != 0 {
		t.Errorf("B/USD rows %q, want none", got)
	}
}

func TestLoadQueriesFailsOnAMissingFile(t *testing.T) {
	if _, err := LoadQueries(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("want an error")
	}
}
