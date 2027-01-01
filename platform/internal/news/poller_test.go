package news

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var pollNow = time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)

// fakePoll is a poller on a fresh database with watchers stored. Every google-news
// request is recorded by its query, and answers one item per query; the other sources fail unless fail is false.
type fakePoll struct {
	p    *Poller
	d    *sql.DB
	mu   sync.Mutex
	asks []string // google-news queries, in request order
	all  int      // requests to any source
	fail bool     // every source answers 500
	hang bool     // GDELT ends only with its context
}

func newFakePoll(t *testing.T, watchers string, queries map[string]Query) *fakePoll {
	t.Helper()
	f := &fakePoll{d: testutil.DB(t)}
	if _, _, err := settings.Write(context.Background(), f.d, settings.FromAPI, map[string]any{"watchers": watchers}, nil); err != nil {
		t.Fatal(err)
	}
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if source == "gdelt" && f.hang {
			f.mu.Unlock()
			<-r.Context().Done()
			f.mu.Lock()
			return
		}
		f.all++
		q, _, _ := strings.Cut(r.URL.Query().Get("q"), " when:")
		if source == "google-news" {
			f.asks = append(f.asks, q)
		}
		if f.fail || source != "google-news" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `<rss><item><title>Story %s</title><link>https://n.example/%s</link></item></rss>`, q, q)
	})
	now := pollNow
	f.p = &Poller{DB: f.d, Sources: s, Queries: queries, Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return now }, run: t.Context()}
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

func TestPollFetchesTheFirstFourDueInstrumentsInSortedOrder(t *testing.T) {
	// 0/USD sorts first and is watched without a query; A/USD is watched on two timeframes
	f := newFakePoll(t, "F/USD|M5,B/USD,A/USD|H1,A/USD|M5,C/USD,D/USD,E/USD,0/USD",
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
	f := newFakePoll(t, "A/USD", queriesFor("A/USD"))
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
	f := newFakePoll(t, "A/USD,B/USD,C/USD", queriesFor("A/USD", "B/USD", "C/USD"))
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

// questions is a poller for A/USD, B/USD and C/USD without a database, for the clock of synctest.
type questions struct {
	*Poller
	mu    sync.Mutex
	asked []string // "source at the seconds since the start", in order
	saved []string // the titles of the stored items
}

// newQuestions answers a source after wait of its name, and with an error 500 when wait says so.
func newQuestions(t *testing.T, wait func(r *http.Request, source string) (time.Duration, bool)) *questions {
	q, start := &questions{}, time.Now()
	s := sources(t, func(source string, w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		q.asked = append(q.asked, fmt.Sprint(source, " at ", time.Since(start).Seconds()))
		q.mu.Unlock()
		pause, ok := wait(r, source)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(pause):
		}
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
		} else if source == "gdelt" {
			fmt.Fprint(w, `{"articles":[{"title":"gdelt","url":"https://n.example/gdelt"}]}`)
		} else {
			fmt.Fprintf(w, `<rss><item><title>%[1]s</title><link>https://n.example/%[1]s</link></item></rss>`, source)
		}
	})
	query := Query{Query: "oil", YahooSymbol: "CL=F"}
	q.Poller = &Poller{Sources: s, Queries: map[string]Query{"A/USD": query, "B/USD": query, "C/USD": query}, Log: slog.New(slog.DiscardHandler),
		GDELT: new(Throttle), run: t.Context(), save: func(ctx context.Context, _ string, items []Item, _ time.Time, _ bool) error {
			q.mu.Lock()
			defer q.mu.Unlock()
			for _, it := range items {
				if !slices.Contains(q.saved, it.Title) && ctx.Err() == nil {
					q.saved = append(q.saved, it.Title)
				}
			}
			return ctx.Err()
		}}
	return q
}

// ask returns the missing sources and the stored titles at the time of the answer.
func (q *questions) ask(t *testing.T, instrument string) (missing, saved string) {
	t.Helper()
	feed, err := q.refresh(t.Context(), instrument)
	if err != nil {
		t.Error(err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return strings.Join(feed.Missing, " "), strings.Join(slices.Sorted(slices.Values(q.saved)), " ")
}

func (q *questions) count(prefix string) (n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, a := range q.asked {
		if strings.HasPrefix(a, prefix) {
			n++
		}
	}
	return n
}

const never = time.Hour

func TestAReadAsksOnlyForTheTimeSinceTheLastGoodOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var google, gdelt string
		broken := ""
		var mu sync.Mutex
		q := newQuestions(t, func(r *http.Request, source string) (time.Duration, bool) {
			mu.Lock()
			defer mu.Unlock()
			switch source {
			case "google-news":
				google = strings.TrimPrefix(r.URL.Query().Get("q"), "oil when:")
			case "gdelt":
				gdelt = r.URL.Query().Get("timespan")
			}
			return 0, source != broken
		})
		q.save = func(_ context.Context, _ string, _ []Item, _ time.Time, last bool) error {
			if last && broken == "last store" {
				return errors.New("disk full")
			}
			return nil
		}
		for _, c := range []struct {
			step         string
			pause        time.Duration
			broken       string // a source or "last store"
			restart      bool
			google, last string
		}{
			{"the first read", 0, "", false, "12h", "12h"},
			{"30 minutes later", 30 * time.Minute, "gdelt", false, "2h", "2h"},
			{"after a failed read of GDELT", time.Hour, "", false, "2h", "3h"},
			{"after 11 hours", 11 * time.Hour, "", false, "12h", "12h"},
			{"after a good read", 10 * time.Minute, "", false, "2h", "2h"},
			{"90 minutes later", 90 * time.Minute, "last store", false, "3h", "3h"},
			{"after a failed store", time.Hour, "", false, "4h", "4h"},
			{"after 13 hours", 13 * time.Hour, "", false, "12h", "12h"},
			{"after a restart", 30 * time.Minute, "", true, "12h", "12h"},
		} {
			time.Sleep(c.pause)
			broken = c.broken
			if c.restart {
				q.reads = nil
			}
			r := q.start("A/USD")
			<-r.done
			if r.at != r.at.Round(0) {
				t.Errorf("%s: the start %v has a monotonic reading, which stands still while the computer sleeps", c.step, r.at)
			}
			if google != c.google || gdelt != c.last {
				t.Errorf("%s: Google News %s and GDELT %s, want %s and %s", c.step, google, gdelt, c.google, c.last)
			}
		}
	})
}

func TestAQuestionDoesNotWaitForAHangingSource(t *testing.T) {
	for _, c := range []struct {
		yahoo         time.Duration
		took          time.Duration
		missing, late string
		saved         string
	}{
		{800 * time.Millisecond, 800 * time.Millisecond, "", "gdelt", "al-jazeera google-news oilprice yahoo"},
		{never, earlyLimit, "yahoo", "gdelt yahoo", "al-jazeera google-news oilprice"},
		{6 * time.Second, earlyLimit, "yahoo", "gdelt", "al-jazeera google-news oilprice"},
	} {
		synctest.Test(t, func(t *testing.T) {
			q := newQuestions(t, func(_ *http.Request, source string) (time.Duration, bool) {
				return map[string]time.Duration{"gdelt": never, "yahoo": c.yahoo, "oilprice": 800 * time.Millisecond}[source], true
			})
			start := time.Now()
			missing, saved := q.ask(t, "A/USD")
			if took := time.Since(start); took != c.took || missing != c.missing || saved != c.saved {
				t.Errorf("answer after %v without %q, stored %q; want %v, %q and %q", took, missing, saved, c.took, c.missing, c.saved)
			}
			time.Sleep(20 * time.Second)
			missing, saved = q.ask(t, "A/USD") // a late item is there now
			if missing != c.late || strings.Contains(saved, "yahoo") != (c.yahoo != never) || q.count("yahoo") != 1 {
				t.Errorf("after the end of the read %q is missing, want %q; stored %q", missing, c.late, saved)
			}
			if feed, err := q.refresh(t.Context(), "A/USD"); err != nil || feed.LastRead != start.UTC().Format(time.RFC3339) {
				t.Errorf("last read %s, want its start %v (%v)", feed.LastRead, start, err)
			}
			time.Sleep(3 * time.Minute) // GDELT stays missing while a new read runs, because its last finished one failed
			if missing, _ := q.ask(t, "A/USD"); missing != strings.TrimSpace("gdelt "+c.missing) {
				t.Errorf("during the next read %q is missing, want GDELT and %q", missing, c.missing)
			}
		})
	}
}

func TestGDELTIsNotMissingDuringAReadAfterAGoodOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q *questions
		q = newQuestions(t, func(_ *http.Request, source string) (time.Duration, bool) {
			if source == "gdelt" && q.count("gdelt") > 1 {
				return never, true
			}
			return 0, true
		})
		q.ask(t, "A/USD")
		synctest.Wait()
		time.Sleep(3 * time.Minute)
		missing, _ := q.ask(t, "A/USD")
		synctest.Wait()
		if n := q.count("gdelt"); missing != "" || n != 2 {
			t.Errorf("during the second read %q is missing after %d requests to GDELT, want none and 2", missing, n)
		}
	})
}

func TestQuestionsShareOneRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQuestions(t, func(*http.Request, string) (time.Duration, bool) { return time.Second, true })
		var both sync.WaitGroup
		for range 2 {
			both.Go(func() { q.ask(t, "A/USD") })
		}
		both.Wait()
		time.Sleep(90 * time.Second)
		q.ask(t, "A/USD")
		if n := q.count(""); n != 5 {
			t.Errorf("%d requests, want one for each of the 5 sources", n)
		}
		time.Sleep(time.Minute)
		q.ask(t, "A/USD")
		if n := q.count(""); n != 10 {
			t.Errorf("%d requests after 2 minutes, want 10", n)
		}
	})
}

func TestAQuestionThatStopsDoesNotStopTheRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQuestions(t, func(*http.Request, string) (time.Duration, bool) { return 2 * time.Second, true })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := q.refresh(ctx, "A/USD"); err != context.DeadlineExceeded {
			t.Errorf("err = %v", err)
		}
		if missing, saved := q.ask(t, "A/USD"); missing != "" || !strings.Contains(saved, "yahoo") || q.count("yahoo") != 1 {
			t.Errorf("next answer: %q is missing, stored %q", missing, saved)
		}
	})
}

func TestAllReadsKeepTheGapOfGDELT(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQuestions(t, func(_ *http.Request, source string) (time.Duration, bool) {
			return map[string]time.Duration{"gdelt": 12 * time.Second}[source], true
		})
		q.DB = testutil.DB(t)
		if _, _, err := settings.Write(t.Context(), q.DB, settings.FromAPI, map[string]any{"watchers": "A/USD"}, nil); err != nil {
			t.Fatal(err)
		}
		ticked := make(chan error, 1)
		go func() { ticked <- q.Tick(t.Context()) }()
		synctest.Wait()
		q.ask(t, "B/USD")
		q.ask(t, "C/USD")
		if len(ticked) != 0 {
			t.Error("the tick ended before the questions")
		}
		if err := <-ticked; err != nil {
			t.Error(err)
		}
		time.Sleep(20 * time.Second)
		if q.count("gdelt") != 3 || q.count("gdelt at 0") != 1 || q.count("gdelt at 5") != 1 || q.count("gdelt at 10") != 1 {
			t.Errorf("requests %q, want GDELT after 0, 5 and 10 seconds", q.asked)
		}
	})
}

func TestAStopEndsTheReadsAndNothingIsStoredLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQuestions(t, func(_ *http.Request, source string) (time.Duration, bool) {
			return map[string]time.Duration{"yahoo": 10 * time.Second, "gdelt": 10 * time.Second}[source], true
		})
		var log bytes.Buffer
		q.DB, q.Log = testutil.DB(t), slog.New(slog.NewTextHandler(&log, nil))
		var closed atomic.Bool
		q.save = func(ctx context.Context, instrument string, items []Item, at time.Time, last bool) error {
			if closed.Load() { // the log is silent about an error after the stop
				t.Error("a store after the end of Run")
			}
			return q.put(ctx, instrument, items, at, last)
		}
		ctx, stop := context.WithCancel(t.Context())
		returned := make(chan struct{})
		go func() { q.Run(ctx); close(returned) }()
		synctest.Wait()
		q.ask(t, "A/USD")
		q.ask(t, "B/USD")
		q.start("C/USD") // its GDELT request still waits for its place
		synctest.Wait()
		start, asked := time.Now(), q.count("")
		stop()
		<-returned
		closed.Store(true)
		if took := time.Since(start); took != 0 {
			t.Errorf("Run returned after %v", took)
		}
		if got := rows(t, q.DB, "A/USD"); len(got) != 3 {
			t.Errorf("rows %q, want the items of the 3 sources that answered", got)
		}
		if err := q.DB.Close(); err != nil {
			t.Error(err)
		}
		if missing, _ := q.ask(t, "A/USD"); !strings.Contains(missing, "yahoo") {
			t.Errorf("after the stop %q is missing", missing)
		}
		time.Sleep(time.Minute)
		if n := q.count(""); n != asked {
			t.Errorf("%d requests after the stop", n-asked)
		}
		synctest.Wait()
		if log.Len() != 0 {
			t.Errorf("log %s", log.String())
		}
	})
}

func TestASlowSourceAnswersFromTheMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var took time.Duration
		var items []byte
		var failure error
		var reads atomic.Int32
		p := &Poller{Log: slog.New(slog.DiscardHandler), Slow: map[string]func(context.Context) ([]byte, error){
			"slow": func(ctx context.Context) ([]byte, error) {
				read := reads.Add(1)
				took, items, failure := took, items, failure // of the start of this read
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(took):
				}
				if read == 7 {
					panic("changed form")
				}
				return items, failure
			},
		}}
		start := time.Now()
		ask := func(step string, wait time.Duration, want string, wantReads int32) {
			t.Helper()
			asked := time.Now()
			kept, err := p.Kept(t.Context(), "slow")
			data, _ := json.Marshal(kept)
			synctest.Wait() // a running read has its copy of the next values now
			if err != nil || string(data) != want || time.Since(asked) != wait || reads.Load() != wantReads {
				t.Errorf("%s: %s after %v and %d reads (%v), want %s after %v and %d", step, data, time.Since(asked), reads.Load(), err, want, wait, wantReads)
			}
		}
		answer := func(missing, items string, at time.Duration) string {
			return fmt.Sprintf(`{"missing":[%s],"lastRead":%q,"items":[%s]}`, missing, start.Add(at).UTC().Format(time.RFC3339), items)
		}
		const none = `{"missing":["slow"],"items":[]}`
		ask("before the start", 0, none, 0)
		ctx, stop := context.WithCancel(t.Context())
		p.run = ctx
		took, items = 5*time.Second, []byte(`["a"]`)
		go p.pollSlow(ctx)
		synctest.Wait()
		ask("during the first read", earlyLimit, none, 1)
		time.Sleep(2 * time.Second)
		ask("after the late read", 0, answer("", `"a"`, 0), 1)
		time.Sleep(4 * time.Minute)
		ask("before 5 minutes", 0, answer("", `"a"`, 0), 1)
		time.Sleep(time.Minute) // 5:05.5 after the start
		second := time.Since(start)
		items = []byte(`["b"]`)
		ask("during a later read", earlyLimit, answer(`"slow"`, `"a"`, 0), 2)
		time.Sleep(2 * time.Second)
		ask("after the later read", 0, answer("", `"b"`, second), 2)
		time.Sleep(6 * time.Minute)
		took, failure = time.Second, errors.New("HTTP 503")
		ask("a failed read", time.Second, answer(`"slow"`, `"b"`, second), 3)
		time.Sleep(6 * time.Minute)
		took, items, failure = never, nil, nil
		ask("a hanging read", earlyLimit, answer(`"slow"`, `"b"`, second), 4)
		time.Sleep(slowTimeout)
		ask("after the limit of a read", 0, answer(`"slow"`, `"b"`, second), 4)
		time.Sleep(6 * time.Minute)
		took = time.Second
		fifth := time.Since(start)
		ask("an unchanged source", time.Second, answer("", `"b"`, fifth), 5)
		time.Sleep(time.Until(start.Add(2*slowEvery + 2*time.Second))) // the poll after 30 minutes finds a latest read
		ask("after the poll", 0, answer("", `"b"`, 2*slowEvery), 6)
		time.Sleep(6 * time.Minute)
		ask("a panic", time.Second, answer(`"slow"`, `"b"`, 2*slowEvery), 7)
		time.Sleep(6 * time.Minute)
		took = never
		p.startSlow("slow")
		synctest.Wait()
		stopped := time.Now()
		stop()
		p.wg.Wait()
		if time.Since(stopped) != 0 {
			t.Errorf("the read ended %v after the stop", time.Since(stopped))
		}
	})
}

func TestAHangingSlowSourceDoesNotStopThePoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQuestions(t, func(*http.Request, string) (time.Duration, bool) { return 0, true })
		q.DB = testutil.DB(t)
		if _, _, err := settings.Write(t.Context(), q.DB, settings.FromAPI, map[string]any{"watchers": "A/USD"}, nil); err != nil {
			t.Fatal(err)
		}
		var hanging atomic.Int32
		q.Slow = map[string]func(context.Context) ([]byte, error){"slow": func(ctx context.Context) ([]byte, error) {
			hanging.Add(1)
			defer hanging.Add(-1)
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		q.run = nil
		ctx, stop := context.WithCancel(t.Context())
		returned := make(chan struct{})
		go func() { q.Run(ctx); close(returned) }()
		time.Sleep(pollEvery + time.Second)
		if n := q.count("yahoo"); n != 1 || hanging.Load() != 1 {
			t.Errorf("%d polls during %d hanging reads, want 1 and 1", n, hanging.Load())
		}
		stop()
		<-returned
		if hanging.Load() != 0 {
			t.Error("Run returned before its slow read")
		}
	})
}

func TestAQuestionDuringThePollAsksEachSourceOnce(t *testing.T) {
	f := newFakePoll(t, "A/USD", queriesFor("A/USD"))
	var both sync.WaitGroup
	both.Go(func() {
		if err := f.p.Tick(t.Context()); err != nil {
			t.Error(err)
		}
	})
	if _, err := f.p.Latest(t.Context(), "A/USD", 12); err != nil {
		t.Error(err)
	}
	both.Wait()
	<-f.p.start("A/USD").done // the poll does not wait for a read that is not due any more
	if n, _ := f.requests(); n != 4 {
		t.Errorf("%d requests, want one for each of the 4 sources", n)
	}
}

func TestAReadAfterACrashBetweenTwoStores(t *testing.T) {
	f := newFakePoll(t, "A/USD", queriesFor("A/USD"))
	f.hang = true
	ctx, stop := context.WithCancel(t.Context())
	f.p.run = ctx
	returned := make(chan struct{})
	go func() { f.p.Run(ctx); close(returned) }()
	if _, err := f.p.Latest(t.Context(), "A/USD", 12); err != nil {
		t.Fatal(err)
	}
	stop()
	<-returned
	item := "google-news|Story qA|" + db.TS(pollNow) + "|google-news|NULL"
	if got := rows(t, f.d, "A/USD"); !reflect.DeepEqual(got, []string{item}) {
		t.Fatalf("rows after the first store %q", got)
	}
	f.mu.Lock()
	f.hang = false
	f.mu.Unlock()
	next := &Poller{DB: f.d, Sources: f.p.Sources, Queries: f.p.Queries, Log: f.p.Log, Now: f.p.Now, run: t.Context()}
	if _, err := next.Latest(t.Context(), "A/USD", 12); err != nil {
		t.Fatal(err)
	}
	<-next.start("A/USD").done
	want := []string{item, "poll-marker|poll marker: A/USD|" + db.TS(pollNow) + "|NULL|NULL"}
	if got := rows(t, f.d, "A/USD"); !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
	if _, asks := f.requests(); len(asks) != 2 {
		t.Errorf("asked %q, want a second read", asks)
	}
}

func TestTheSecondReadStoresLateItemsWithoutCopies(t *testing.T) {
	d := testutil.DB(t)
	item := func(title, link string, age time.Duration) string {
		return fmt.Sprintf(`<item><title>%s</title><link>https://n.example/%s</link><pubDate>%s</pubDate></item>`, title, link, pollNow.Add(-age).Format(time.RFC1123Z))
	}
	var second atomic.Bool
	s := sources(t, func(source string, w http.ResponseWriter, _ *http.Request) {
		if source == "google-news" && !second.Load() {
			fmt.Fprint(w, "<rss>"+item("Oil rises - Reuters", "a", time.Hour)+item("Gas falls - Reuters", "e", 2*time.Hour)+"</rss>")
		} else if source == "gdelt" && !second.Load() {
			w.WriteHeader(http.StatusTooManyRequests)
		} else if source == "gdelt" {
			seen := pollNow.Add(-2 * time.Hour).Format("20060102T150405Z")
			fmt.Fprintf(w, `{"articles":[{"title":"Gas falls","url":"https://n.example/gas-copy","seendate":%[1]q},
				{"title":"Coal story","url":"https://n.example/f","seendate":%[1]q},
				{"title":"Steel jumps","url":"https://n.example/h","seendate":%[1]q}]}`, seen)
		} else if source == "yahoo" && second.Load() {
			fmt.Fprint(w, "<rss>"+item("Oil rises", "copy", time.Hour)+item("Late story", "c", 3*time.Hour)+item("Daily report", "d", time.Hour)+"</rss>")
		}
	})
	now := pollNow
	s.Now = func() time.Time { return now }
	p := &Poller{DB: d, Sources: s, Queries: map[string]Query{"A/USD": {Query: "oil", YahooSymbol: "CL=F"}}, Log: slog.New(slog.DiscardHandler),
		Now: s.Now, run: t.Context()}
	outside := []Item{{Source: "yahoo", Title: "Daily report", URL: "https://n.example/b", Time: pollNow.Add(-13 * time.Hour)},
		{Source: "yahoo", Title: "Steel jumps", URL: "https://n.example/g", Time: pollNow.Add(24 * time.Hour)}}
	if _, err := Store(t.Context(), d, "A/USD", outside, pollNow); err != nil {
		t.Fatal(err)
	}
	<-p.start("A/USD").done
	now = pollNow.Add(9 * time.Minute)
	second.Store(true)
	<-p.start("A/USD").done
	var got []string
	for _, row := range rows(t, d, "A/USD") {
		got = append(got, strings.Join(strings.Split(row, "|")[:2], "|"))
	}
	want := []string{"google-news|Oil rises - Reuters", "yahoo|Daily report", "yahoo|Late story", "yahoo|Daily report",
		"google-news|Gas falls - Reuters", "gdelt|Coal story", "yahoo|Steel jumps", "gdelt|Steel jumps", "poll-marker|poll marker: A/USD"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

func TestLatestReadsTheStoredNewsOfThePeriod(t *testing.T) {
	d := testutil.DB(t)
	p := &Poller{DB: d, Queries: map[string]Query{"A/USD": {Query: "oil"}}, Now: func() time.Time { return pollNow }}
	day := func(n int) time.Time { return pollNow.AddDate(0, 0, -n) }
	for instrument, items := range map[string][]Item{
		"A/USD": {{Source: "gdelt", Title: "Thirteen", URL: "https://n.example/13", Time: day(13), Escalation: true},
			{Source: "yahoo", Title: "One", URL: "https://n.example/1", Time: day(1), Summary: strings.Repeat("ü", 300)},
			{Source: "yahoo", Title: "Fifteen", URL: "https://n.example/15", Time: day(15)}, {Source: "yahoo", Title: "Undated", URL: "https://n.example/0"},
			{Source: "yahoo", Title: "Tomorrow", URL: "https://n.example/tomorrow", Time: day(-1)}},
		"B/USD": {{Source: "yahoo", Title: "Other", URL: "https://n.example/other", Time: day(1)}},
	} {
		if err := p.put(t.Context(), instrument, items, pollNow, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO news_triage (instrument, title, relevant) VALUES ('A/USD', 'Thirteen', 0), ('A/USD', 'One', 1), ('B/USD', 'One', 0)`); err != nil {
		t.Fatal(err)
	}
	feed, err := p.Latest(t.Context(), "A/USD", 336)
	want := []Headline{{Title: "One", Source: "yahoo", Time: "2026-03-01T12:00:00Z", URL: "https://n.example/1", Summary: strings.Repeat("ü", 240)},
		{Title: "Thirteen", Source: "gdelt", Time: "2026-02-17T12:00:00Z", URL: "https://n.example/13", Escalation: true, Rejected: true}}
	if err != nil || !reflect.DeepEqual(feed.Items, want) {
		t.Errorf("items %+v, want %+v (%v)", feed.Items, want, err)
	}

	plan, err := d.Query("EXPLAIN QUERY PLAN "+storedSQL, "A/USD", db.TS(day(14)), db.TS(pollNow))
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	var steps string
	for plan.Next() {
		var id, parent, unused int
		var detail string
		if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		steps += detail + "\n"
	}
	if !strings.Contains(steps, "news_time_idx") || strings.Contains(steps, "USE TEMP B-TREE") {
		t.Errorf("plan %s", steps)
	}
}

// headline has the time of minute, so a higher one is newer.
func headline(minute int, title string) Headline {
	return Headline{Title: title, Source: "x", Time: pollNow.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339), URL: "https://n.example/" + title}
}

func titles(f Feed) (out []string) {
	for _, h := range f.Items {
		out = append(out, h.Title)
	}
	return out
}

func TestChooseKeepsTheFiveNewest(t *testing.T) {
	f := Feed{Query: "(oil OR gas)"}
	for i := range 30 {
		f.Items = append(f.Items, headline(i, fmt.Sprintf("Hormuz %02d", i)))
	}
	rejected := headline(200, "rejected")
	rejected.Rejected = true
	f.Items = append(f.Items, rejected)
	for i := range 5 {
		f.Items = append(f.Items, headline(100+i, fmt.Sprintf("new %d", i)))
	}
	got := f.Choose("the Hormuz tanker", 8)
	want := []string{"new 4", "new 3", "new 2", "new 1", "new 0", "Hormuz 29", "Hormuz 28", "Hormuz 27"}
	if !reflect.DeepEqual(titles(got), want) || got.LeftOut != 28 || got.Newest != f.Items[35].Time || got.Oldest != f.Items[27].Time {
		t.Errorf("%q of %s to %s, %d left out; want %q", titles(got), got.Oldest, got.Newest, got.LeftOut, want)
	}
}

func TestChooseFollowsTheOrderOfTheGroups(t *testing.T) {
	f := Feed{Query: `(crude OR "supply disruption")`}
	for i := range 5 {
		f.Items = append(f.Items, headline(10, fmt.Sprint("new ", i)))
	}
	rejected := headline(0, "Hormuz recipe with crude")
	rejected.Rejected = true
	newerCopy := headline(1, "Crude rises - Rejected Paper")
	newerCopy.Rejected = true
	f.Items = append(f.Items, headline(0, "Football or crudity final"), rejected, newerCopy, headline(0, "Crude rises"), headline(0, "Tankers leave Hormuz"),
		headline(0, "Crude rises - Another Paper"))
	for n, want := range map[int]string{6: "Tankers leave Hormuz", 7: "Crude rises", 8: "Football or crudity final", 9: "Hormuz recipe with crude"} {
		var first []string
		for turn := range f.Items { // each turn is another order of the rows
			turned := f
			turned.Items = slices.Concat(f.Items[turn:], f.Items[:turn])
			slices.Reverse(turned.Items)
			got := turned.Choose("tanker or HORMUZ?", n)
			if first == nil {
				first = titles(got)
			}
			if !slices.Contains(titles(got), want) || !reflect.DeepEqual(titles(got), first) || got.LeftOut != 9-n {
				t.Errorf("%d items, turn %d: %q, %d left out; want also %q", n, turn, titles(got), got.LeftOut, want)
			}
		}
	}
}

func TestChooseReadsTenWordsOfAbout(t *testing.T) {
	f := Feed{Items: []Headline{headline(0, "eleven"), headline(1, "none")}}
	for i := range 5 {
		f.Items = append(f.Items, headline(9, fmt.Sprint("new ", i)))
	}
	if got := titles(f.Choose("a1 a2 a3 a4 a5 a6 a7 a8 a9 a10 eleven", 6)); got[5] != "none" {
		t.Errorf("%q", got)
	}
}

func TestChooseGivesWholeItemsWithinTheLimit(t *testing.T) {
	var f Feed
	for i := range 60 {
		h := headline(i, fmt.Sprintf("%02d %s", i, strings.Repeat(`"long" & <title> ü `, 5)))
		h.Summary = strings.Repeat("ß", 240)
		f.Items = append(f.Items, h)
	}
	got := f.Choose("", 30)
	data, err := json.Marshal(got)
	if err != nil || len(data) > 7000 || len(data) < 6000 || len(got.Items) < 5 || got.LeftOut != 60-len(got.Items) {
		t.Errorf("%d bytes with %d items, %d left out, %v", len(data), len(got.Items), got.LeftOut, err)
	}
	for i, h := range got.Items {
		if !reflect.DeepEqual(h, f.Items[59-i]) {
			t.Errorf("item %d is %+v", i, h)
		}
	}
}

func TestChooseCountsTheFlagsOfItsItems(t *testing.T) {
	flagged := headline(0, "older")
	flagged.Escalation = true
	f := Feed{Items: []Headline{flagged, headline(1, "newer")}}
	for n, want := range map[int]bool{1: false, 2: true} {
		if got := f.Choose("", n); got.Escalation != want || len(got.Items) != n {
			t.Errorf("%d items: %+v", n, got)
		}
	}
}

func TestLoadQueriesFailsOnAMissingFile(t *testing.T) {
	if _, err := LoadQueries(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("want an error")
	}
}
