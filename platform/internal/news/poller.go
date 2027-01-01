package news

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// The Node free-source poll rules.
const (
	staleAfter    = 8 * time.Minute  // an instrument whose newest row was fetched longer ago is due
	maxDue        = 4                // due instruments fetched per tick; the rest wait for a later tick
	sourceTimeout = 15 * time.Second // per source
	pollEvery     = time.Minute      // between the end of one tick and the start of the next
)

// The rules of an answer to a question.
const (
	latestFor   = 2 * time.Minute // a read that ended less long ago is the latest
	alwaysNew   = 5               // the newest items that are in each answer
	aboutWords  = 10
	answerChars = 7000 // of the JSON; the gateway cuts a result after 8,000
)

// The rules of the sources that stay in memory.
const (
	slowEvery   = 30 * time.Minute
	slowLatest  = 5 * time.Minute // a read that ended less long ago is the latest
	slowTimeout = 2 * time.Minute // the script of FXEmpire reads the pages of its articles one after another
)

// LoadQueries reads the per-instrument queries file, config/news-queries.json.
func LoadQueries(path string) (map[string]Query, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var q map[string]Query
	if err := json.Unmarshal(b, &q); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return q, nil
}

// Poller fetches the free sources for the watched instruments with the Node staleness rule. It runs in the api
// process, which holds the stack lock, so one poller writes per database. Log must be non-nil.
type Poller struct {
	DB      *sql.DB
	Sources *Sources
	Queries map[string]Query
	Log     *slog.Logger
	Now     func() time.Time // nil means time.Now
	GDELT   *Throttle        // shared by the poll and all questions; nil means no throttle
	// Slow reads the sources that are too slow for a question, by name. Each returns its items as a JSON array, or nil when
	// they did not change since its last good read. They stay in memory and never go into the table news.
	Slow map[string]func(ctx context.Context) ([]byte, error)

	mu    sync.Mutex
	run   context.Context // of Run, which owns each read; nil before and after it, and then no read starts
	reads map[string]*read
	slow  map[string]*slowRead
	wg    sync.WaitGroup
	save  func(ctx context.Context, instrument string, items []Item, at time.Time, last bool) error // nil means put
}

// slowRead is the running or the last read of one slow source. Poller.mu guards it.
type slowRead struct {
	done   chan struct{}
	ended  time.Time
	failed bool
	items  []byte    // of the last good read
	good   time.Time // the start of that read
}

// read is the running or the last read of one instrument.
type read struct {
	at          time.Time
	early, done chan struct{}        // closed after the first store, which a question waits for, and after the last one
	good        map[string]time.Time // per source, the start of the last read that answered and was stored; only the running read uses it
	ended       time.Time            // guarded by Poller.mu, as answered is
	answered    map[string]bool      // per source; GDELT keeps its last result until the new one is there
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now().Round(0) // drops the monotonic reading, which stands still while the computer sleeps
}

// start returns the running read of instrument, or its last one when that is the latest or no read can start. Otherwise
// it starts one. It returns nil when there is none.
func (p *Poller) start(instrument string) *read {
	p.mu.Lock()
	defer p.mu.Unlock()
	old, now := p.reads[instrument], p.now()
	if old != nil && (old.ended.IsZero() || now.Sub(old.ended) < latestFor) || p.run == nil || p.run.Err() != nil {
		return old
	}
	r := &read{at: now, early: make(chan struct{}), done: make(chan struct{}), good: map[string]time.Time{}, answered: map[string]bool{}}
	if old != nil {
		r.good = old.good
		if ok, ended := old.answered["gdelt"]; ended {
			r.answered["gdelt"] = ok
		}
	}
	if p.reads == nil {
		p.reads = map[string]*read{}
	}
	p.reads[instrument] = r
	ctx := p.run
	p.wg.Go(func() { p.fetch(ctx, instrument, r) })
	return r
}

// fetch asks the sources, stores what arrives early and then the rest.
func (p *Poller) fetch(ctx context.Context, instrument string, r *read) {
	save := p.save
	if save == nil {
		save = p.put
	}
	keep := func(items []Item, answered map[string]bool, last bool) bool {
		err := save(ctx, instrument, items, r.at, last)
		if err != nil && ctx.Err() == nil {
			p.Log.Error("news store failed", "instrument", instrument, "err", err)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		for source, ok := range answered {
			r.answered[source] = ok && err == nil
		}
		return err == nil
	}
	items, answered := p.Sources.Fetch(ctx, p.Queries[instrument], r.good, sourceTimeout, p.GDELT, func(items []Item, answered map[string]bool) {
		keep(items, answered, false)
		close(r.early)
	})
	if keep(items, answered, true) {
		for source, ok := range answered {
			if ok {
				r.good[source] = r.at
			}
		}
	}
	p.mu.Lock()
	r.ended = p.now()
	p.mu.Unlock()
	close(r.done)
}

// put stores the items, and after the last ones the poll marker. It leaves out the copies of a stored headline, which can
// have another link: the sources have different windows, so merge does not see every copy.
func (p *Poller) put(ctx context.Context, instrument string, items []Item, at time.Time, last bool) error {
	stored, err := p.headlines(ctx, instrument, at)
	if err != nil {
		return err
	}
	items = slices.DeleteFunc(slices.Clone(items), func(it Item) bool { // Fetch still uses its slice
		return stored[normTitle(it.Title)]
	})
	if _, err := Store(ctx, p.DB, instrument, items, at); err != nil || !last {
		return err
	}
	return marker(ctx, p.DB, instrument, at)
}

// headlines are the normalized titles of the stored items of instrument with a time in the window that ends at the time
// at. Latest hides an item with a later time, so that item must not keep a copy with the correct time out.
func (p *Poller) headlines(ctx context.Context, instrument string, at time.Time) (map[string]bool, error) {
	rows, err := p.DB.QueryContext(ctx, `SELECT title FROM news WHERE instrument = ? AND time >= ? AND time <= ?`,
		instrument, db.TS(at.Add(-window)), db.TS(at))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stored := map[string]bool{}
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return nil, err
		}
		if title = normTitle(title); title != "" { // as in merge, a title without a letter or digit is no copy
			stored[title] = true
		}
	}
	return stored, rows.Err()
}

// Headline is one stored item in an answer.
type Headline struct {
	Title      string `json:"title"`
	Source     string `json:"source"`
	Time       string `json:"time,omitempty"` // RFC 3339 in UTC with seconds, so the text order is the time order
	URL        string `json:"url,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Escalation bool   `json:"escalation"`
	Rejected   bool   `json:"rejected,omitempty"` // by the news triage; Choose clears it
}

// Feed is the stored news of one instrument, and after Choose the answer to a question.
type Feed struct {
	Escalation bool       `json:"escalation"`
	Newest     string     `json:"newest,omitempty"`
	Oldest     string     `json:"oldest,omitempty"`
	LastRead   string     `json:"lastRead,omitempty"`
	Missing    []string   `json:"missing"` // the sources that failed or are late
	LeftOut    int        `json:"leftOut"`
	Items      []Headline `json:"items"`
	Query      string     `json:"query,omitempty"` // of the instrument; Choose clears it
}

// refresh waits for the early items of the latest read. GDELT is missing only when its last finished read failed.
func (p *Poller) refresh(ctx context.Context, instrument string) (Feed, error) {
	q := p.Queries[instrument]
	feed, answered := Feed{Query: q.Query, Missing: []string{}, Items: []Headline{}}, map[string]bool{}
	if r := p.start(instrument); r != nil {
		select {
		case <-ctx.Done():
			return feed, ctx.Err()
		case <-r.early:
		}
		p.mu.Lock()
		answered = maps.Clone(r.answered)
		p.mu.Unlock()
		feed.LastRead = r.at.UTC().Format(time.RFC3339)
	}
	for _, source := range []string{"google-news", "gdelt", "al-jazeera", "oilprice", "yahoo"} {
		ok, ended := answered[source]
		if !ok && (ended || source != "gdelt") && (source != "yahoo" || q.YahooSymbol != "") {
			feed.Missing = append(feed.Missing, source)
		}
	}
	return feed, nil
}

// storedSQL reads in the order of the index news_time_idx. Rows without a time, such as the poll marker, and with a
// later time than now stay out.
const storedSQL = `SELECT n.title, n.source, n.time, n.url, COALESCE(substr(n.summary, 1, 240), ''), n.escalation, t.relevant IS 0
	FROM news n LEFT JOIN news_triage t ON t.instrument = n.instrument AND t.title = n.title
	WHERE n.instrument = ? AND n.time >= ? AND n.time <= ? ORDER BY n.time DESC`

// Latest returns the news of the last hours of instrument with what a read of the sources gives within a few seconds.
func (p *Poller) Latest(ctx context.Context, instrument string, hours int) (Feed, error) {
	feed, err := p.refresh(ctx, instrument)
	if err != nil {
		return feed, err
	}
	now := p.now()
	rows, err := p.DB.QueryContext(ctx, storedSQL, instrument, db.TS(now.Add(-time.Duration(hours)*time.Hour)), db.TS(now))
	if err != nil {
		return feed, err
	}
	defer rows.Close()
	for rows.Next() {
		var h Headline
		var at time.Time
		if err := rows.Scan(&h.Title, &h.Source, &at, &h.URL, &h.Summary, &h.Escalation, &h.Rejected); err != nil {
			return feed, err
		}
		h.Time = at.UTC().Format(time.RFC3339)
		feed.Items = append(feed.Items, h)
	}
	return feed, rows.Err()
}

func newestFirst(a, b Headline) int {
	return cmp.Or(cmp.Compare(b.Time, a.Time), cmp.Compare(a.URL, b.URL), cmp.Compare(a.Title, b.Title))
}

// words are the lowercase words of s without single letters and without the OR of a query.
func words(s string) []string {
	all := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return slices.DeleteFunc(all, func(w string) bool { return len(w) < 2 || w == "or" })
}

// Choose returns at most maxItems whole items, newest first. The newest that the triage did not reject come first into the
// choice, then those with a word of about, then those with a word of the query, then the others and last the rejected ones.
func (f Feed) Choose(about string, maxItems int) Feed {
	asked, query := words(about), words(f.Query)
	asked = asked[:min(len(asked), aboutWords)]
	var groups [5][]Headline
	seen := map[string]bool{}
	acceptedFirst := func(a, b Headline) int { // so a rejected copy of a title never hides an accepted one
		if a.Rejected == b.Rejected {
			return newestFirst(a, b)
		} else if a.Rejected {
			return 1
		}
		return -1
	}
	for _, h := range slices.SortedFunc(slices.Values(f.Items), acceptedFirst) {
		title := normTitle(h.Title)
		if title != "" && seen[title] {
			continue
		}
		seen[title] = true
		text := words(h.Title + " " + h.Summary)
		has := func(terms []string) bool { // a longer word also finds its plural
			return slices.ContainsFunc(terms, func(term string) bool {
				return slices.ContainsFunc(text, func(w string) bool { return w == term || len(term) > 3 && strings.HasPrefix(w, term) })
			})
		}
		group := 3
		switch {
		case h.Rejected:
			group = 4
		case len(groups[0]) < alwaysNew:
			group = 0
		case has(asked):
			group = 1
		case has(query):
			group = 2
		}
		h.Rejected = false
		groups[group] = append(groups[group], h)
	}
	all := slices.Concat(groups[:]...)
	f.Query, f.Items, f.LeftOut = "", []Headline{}, len(all)
	for _, h := range all[:min(len(all), maxItems)] {
		next := f
		next.Items = slices.SortedFunc(slices.Values(append(slices.Clone(f.Items), h)), newestFirst)
		next.Newest, next.Oldest = next.Items[0].Time, next.Items[len(next.Items)-1].Time
		next.Escalation = f.Escalation || h.Escalation
		next.LeftOut--
		if data, err := json.Marshal(next); err == nil && len(data) <= answerChars { // bytes, so never more characters
			f = next
		}
	}
	return f
}

// startSlow is start for a slow source.
func (p *Poller) startSlow(source string) *slowRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	old, now := p.slow[source], p.now()
	if old != nil && (old.ended.IsZero() || now.Sub(old.ended) < slowLatest) || p.run == nil || p.run.Err() != nil {
		return old
	}
	r := &slowRead{done: make(chan struct{})}
	if old != nil {
		r.items, r.good = old.items, old.good
	}
	if p.slow == nil {
		p.slow = map[string]*slowRead{}
	}
	p.slow[source] = r
	ctx := p.run
	p.wg.Go(func() {
		items, err := p.load(ctx, source)
		if err != nil && ctx.Err() == nil {
			p.Log.Warn("news source failed", "source", source, "err", err)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if r.failed = err != nil; !r.failed {
			r.good = now
			if items != nil {
				r.items = items
			}
		}
		r.ended = p.now()
		close(r.done)
	})
	return r
}

// load returns a panic as an error, because in this goroutine it would end the api.
func (p *Poller) load(ctx context.Context, source string) (items []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, slowTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return p.Slow[source](ctx)
}

// Kept is the answer of a slow source. The items stand last, because the gateway cuts the end of a long result.
type Kept struct {
	Missing  []string        `json:"missing"`            // the source, when its last read failed or is late
	LastRead string          `json:"lastRead,omitempty"` // the start of the read that gave the items
	Items    json.RawMessage `json:"items"`
}

// Kept returns the items of the last good read of a slow source. It waits at most earlyLimit for the latest read.
func (p *Poller) Kept(ctx context.Context, source string) (Kept, error) {
	kept := Kept{Missing: []string{source}, Items: json.RawMessage("[]")}
	r := p.startSlow(source)
	if r == nil {
		return kept, nil
	}
	select {
	case <-ctx.Done():
		return kept, ctx.Err()
	case <-r.done:
	case <-time.After(earlyLimit):
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !r.ended.IsZero() && !r.failed {
		kept.Missing = []string{}
	}
	if r.items != nil {
		kept.Items, kept.LastRead = r.items, r.good.UTC().Format(time.RFC3339)
	}
	return kept, nil
}

// pollSlow reads the slow sources now and then every 30 minutes, until ctx ends.
func (p *Poller) pollSlow(ctx context.Context) {
	for ctx.Err() == nil {
		for source := range p.Slow {
			p.startSlow(source)
		}
		select {
		case <-ctx.Done():
		case <-time.After(slowEvery):
		}
	}
}

// Run ticks one minute after the previous tick returned, until ctx ends. It then waits for the reads that still run. The
// slow sources have their own loop, so they hold up no tick.
func (p *Poller) Run(ctx context.Context) {
	p.mu.Lock()
	p.run = ctx
	p.mu.Unlock()
	p.wg.Go(func() { p.pollSlow(ctx) })
	defer func() {
		p.mu.Lock()
		p.run = nil // no read starts from here on
		p.mu.Unlock()
		p.wg.Wait()
	}()
	for {
		t := time.NewTimer(pollEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := p.Tick(ctx); err != nil && ctx.Err() == nil {
			p.Log.Error("news poll tick failed", "err", err)
		}
	}
}

// Tick polls the first 4 due instruments, in sorted order. An instrument is due when its newest
// row, poll marker included, was fetched more than 8 minutes ago or it has no row. Each one is fetched, stored and
// marked; a store error is logged, skips the marker and the tick goes on. It returns a settings or staleness read
// error, or the context error when ctx ends.
func (p *Poller) Tick(ctx context.Context) error {
	snap, err := settings.Load(ctx, p.DB)
	if err != nil {
		return err
	}
	cutoff := db.TS(p.now().Add(-staleAfter))
	var due []string
	for _, inst := range p.instruments(snap.Values) {
		var newest sql.NullString
		if err := p.DB.QueryRowContext(ctx, `SELECT MAX(fetched_at) FROM news WHERE instrument = ?`, inst).Scan(&newest); err != nil {
			return err
		}
		// stored times are fixed-width text, so the text order is the time order
		if !newest.Valid || newest.String < cutoff {
			due = append(due, inst)
		}
		if len(due) == maxDue {
			break
		}
	}
	for _, inst := range due {
		if r := p.start(inst); r != nil {
			<-r.done // soon after ctx ends, because the read has the same one
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// instruments is the sorted set of the watched instruments that have a query.
func (p *Poller) instruments(vals map[string]any) []string {
	set := map[string]bool{}
	for pair := range marketdata.WatchedPairs(vals) {
		inst, _, _ := strings.Cut(pair, "|")
		if _, ok := p.Queries[inst]; ok {
			set[inst] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// marker upserts the Node poll marker row, so a poll that stored nothing still counts for the staleness rule. Its
// NULL time keeps it out of every news read.
func marker(ctx context.Context, d *sql.DB, instrument string, now time.Time) error {
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO news (instrument, source, title, time, summary, url, tone, themes, escalation, fetched_at, provider)
			VALUES (?, 'poll-marker', ?, NULL, NULL, ?, NULL, NULL, 0, ?, NULL)
			ON CONFLICT (instrument, url) DO UPDATE SET fetched_at = excluded.fetched_at`,
			instrument, "poll marker: "+instrument, "local://news-poll-marker/"+instrument, db.TS(now))
		return err
	})
}
