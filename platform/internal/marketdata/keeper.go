package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// The Node keep-fresh sweep's rules, copied so both stacks fetch alike, and the idle probe size.
const (
	seedBars    = 500              // a combo with no stored bar
	probeBars   = 5                // an idle combo's probe
	maxBars     = 2500             // the provider's measured per-request cap
	freshBars   = 2                // a newest bar opened within 2 bars is fresh
	gapBars     = 3                // a step wider than 3 bars is a gap
	staleBars   = 3                // a combo whose newest bar opened more than 3 bars before the tick is stale
	maxRepairs  = 3                // per combo per tick; the rest stay unrepaired, as in Node
	zeroBackoff = 30 * time.Minute // after a seed or tail fetch with no complete row; a probe or repair sets none
	pause       = 250 * time.Millisecond
)

// Store is what the keeper reads and writes. PGStore is the database one.
type Store interface {
	Settings(ctx context.Context) (map[string]any, error)
	Pairs(ctx context.Context) ([]string, error) // stored and open-position "instrument|granularity" pairs
	Newest(ctx context.Context, instrument, granularity string) (time.Time, bool, error)
	Times(ctx context.Context, instrument, granularity string, from time.Time) ([]time.Time, error)
	Upsert(ctx context.Context, instrument, granularity string, candles []Candle) (int, error)
}

// Keeper keeps the stored candles of every watched, bot, stored and open-position combo fresh with the Node
// keep-fresh rules, and those of a new source by its calendar. It runs in the api process, which holds the stack lock, so
// one keeper fetches per database. Its marks live in memory, so a restart clears them. Feeds and Log must be non-nil, and
// Tick is not safe for concurrent use; Run calls it from one goroutine.
type Keeper struct {
	Store  Store
	Feeds  *Feeds
	Log    *slog.Logger
	Now    func() time.Time // nil means time.Now
	Pause  time.Duration    // between requests; 0 means 250 ms
	Health *FeedHealth      // receives a snapshot per tick; nil allowed
	// NewSources also fetches the pairs of the sources other than oanda. Without it, such a pair gets no request and is
	// neither failing nor stale. The program leaves it off, because a source that hangs still holds up a sweep.
	NewSources bool

	backoff    map[string]time.Time // combo to the end of its zero-row backoff
	idle       map[string]bool      // combos whose market looks closed
	probeError map[string]bool      // idle combos whose last probe failed; failing until a probe succeeds
	asked      map[string]time.Time // pair of a new source to the time, less the delay, that its good answers cover
	requested  bool                 // a request went out in this tick
}

// Run ticks 5 s after every whole minute until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	for {
		now := k.now()
		t := time.NewTimer(nextTick(now).Sub(now))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := k.Tick(ctx); err != nil && ctx.Err() == nil {
			k.Log.Error("candle keeper tick failed", "err", err)
		}
	}
}

// nextTick is the first time after now that is 5 s past a whole minute. The provider completes a bar about 1 s
// after its close, 2.2 s at most, so a completed bar is stored within its first minute.
func nextTick(now time.Time) time.Time {
	t := now.Truncate(time.Minute).Add(5 * time.Second)
	if !t.After(now) {
		t = t.Add(time.Minute)
	}
	return t
}

// Tick sweeps every combo once. It returns a settings or stored-pairs read error. A combo's own fetch, parse or
// store error is logged and sets no backoff, so the next tick retries it. A finished sweep stores a snapshot in
// Health; a read error or a cancelled sweep stores none.
func (k *Keeper) Tick(ctx context.Context) error {
	vals, err := k.Store.Settings(ctx)
	if err != nil {
		return err
	}
	stored, err := k.Store.Pairs(ctx)
	if err != nil {
		return err
	}
	if k.backoff == nil {
		k.backoff, k.idle = map[string]time.Time{}, map[string]bool{}
	}
	if k.probeError == nil {
		k.probeError = map[string]bool{}
	}
	if k.asked == nil {
		k.asked = map[string]time.Time{}
	}
	k.requested = false
	now := k.now()
	var failing, stale []string
	pairs, feeds := k.sweep(ctx, combos(vals, stored))
	for _, combo := range pairs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		inst, gran, _ := strings.Cut(combo, "|")
		bar, err := domain.GranularityDuration(gran)
		if err != nil || inst == "" {
			continue
		}
		var behind bool
		f := feeds[inst]
		switch {
		case f.err != nil:
			err = f.err
		case f.in.Source == SourceOanda:
			var newest time.Time
			newest, err = k.keep(ctx, inst, gran, bar, now)
			behind = !k.idle[combo] && now.Sub(newest) > staleBars*bar
		default:
			behind, err = k.keepSession(ctx, f, gran, bar, now)
		}
		if k.left(combo, err) {
			continue
		}
		if err != nil && ctx.Err() == nil {
			k.Log.Error("candle keep failed", "combo", combo, "err", err)
		}
		switch {
		case err != nil || now.Before(k.backoff[combo]) || k.probeError[combo]:
			failing = append(failing, combo)
		case behind:
			stale = append(stale, combo)
		}
	}
	// The operator can switch the prices of a combo off after its own step, so the instruments of the reported ones are read
	// again, each one once, because a read can take a second.
	allowed := map[string]error{}
	off := func(combo string) bool {
		inst, _, _ := strings.Cut(combo, "|")
		err, ok := allowed[inst]
		if !ok {
			err = k.Feeds.Allowed(ctx, inst)
			allowed[inst] = err
		}
		return k.left(combo, err)
	}
	failing, stale = slices.DeleteFunc(failing, off), slices.DeleteFunc(stale, off)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	k.Health.Store(FeedSnapshot{Started: now, At: k.now(), Failing: failing, Stale: stale})
	return nil
}

// left reports whether err says that the prices of combo are off. The sweep then leaves the combo out and clears its marks,
// so the first sweep after the return asks at once.
func (k *Keeper) left(combo string, err error) bool {
	if !IsPricesOff(err) {
		return false
	}
	delete(k.idle, combo)
	delete(k.backoff, combo)
	delete(k.probeError, combo)
	return true
}

// sweep returns pairs in the order of a tick: the pairs of oanda, then the others, each group in the order of pairs.
// It leaves out the pairs of new sources while NewSources is off. feeds holds the source of each instrument, or its error.
// It reads each instrument once, also after a failed read, so slow reads delay the first request as little as possible.
func (k *Keeper) sweep(ctx context.Context, pairs []string) (order []string, feeds map[string]feed) {
	feeds = map[string]feed{}
	var others []string
	for _, combo := range pairs {
		inst, _, _ := strings.Cut(combo, "|")
		f, ok := feeds[inst]
		if !ok {
			f.in, f.source, f.err = k.Feeds.find(ctx, inst)
			feeds[inst] = f
		}
		switch {
		case f.err == nil && f.in.Source == SourceOanda:
			order = append(order, combo)
		case f.err != nil || k.NewSources:
			others = append(others, combo)
		}
	}
	return append(order, others...), feeds
}

// feed is an instrument with its source, or the error of a refusal.
type feed struct {
	in     Instrument
	source Source
	err    error
}

// keepSession asks a new source only when a bar is due that no good answer covers yet, and once more after each close for
// late corrections. A pair without a stored bar gets its newest bars. Else the request starts two bars before the newest
// stored bar, so it loads each later bar and replaces corrected ones. When the newest bar is missing in the answer, the
// next round asks again in two cases: the bar ended less than a minute ago and can be late, or the answer brought newer
// bars, so a source that cuts a long answer continues there. After an error the next round asks again as well. behind
// reports that more than staleBars bars of the session are missing.
func (k *Keeper) keepSession(ctx context.Context, f feed, gran string, bar time.Duration, now time.Time) (behind bool, err error) {
	if _, err := barLength(f.in.Kind, gran); err != nil {
		return false, err
	}
	inst, kind := f.in.Symbol, f.in.Kind
	newest, stored, err := k.Store.Newest(ctx, inst, gran)
	if err != nil {
		return false, err
	}
	delay, _ := f.source.Delay(kind)
	ended := now.Add(-delay).Round(0) // Round drops the monotonic reading, so barsDue sees a wall clock that went back
	if key := inst + "|" + gran; barsDue(kind, bar, k.asked[key], ended) {
		var from time.Time
		if stored {
			from = newest.Add(-2 * bar)
		}
		if err := k.wait(ctx); err != nil {
			return false, err
		}
		rows, _, late, err := sessionBars(ctx, now, f.source, f.in, gran, seedBars, from)
		if err != nil {
			return false, err
		}
		if _, err := k.Store.Upsert(ctx, inst, gran, rows); err != nil {
			return false, err
		}
		before := newest
		newest = newestRow(newest, rows)
		recent := ended.Sub(barsBack(kind, bar, 1, ended).Add(bar)) < time.Minute
		if !late || !recent && !newest.After(before) {
			k.asked[key] = ended
		}
	}
	return newest.Before(barsBack(kind, bar, staleBars+1, ended)), nil
}

// WatchedPairs is the pairs of settings.WatchedPairs, the default pair included, and the bot.bots keys as
// "instrument|granularity"; a bare symbol is M5.
func WatchedPairs(vals map[string]any) map[string]bool {
	set := settings.WatchedPairs(vals)
	if b, ok := vals["bot"].(map[string]any); ok {
		if bots, ok := b["bots"].(map[string]any); ok {
			for key := range bots {
				set[settings.NormPair(key)] = true
			}
		}
	}
	return set
}

// combos is the sorted set of the watched pairs and the store's pairs.
func combos(vals map[string]any, stored []string) []string {
	set := WatchedPairs(vals)
	for _, p := range stored {
		set[p] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// keep seeds a combo with no stored bar, or fetches the tail of a stale one and repairs the gaps in it. A tail
// with complete bars but none newer than the stored newest and no bar opened within two bars of now marks the combo
// idle: its market is closed or the provider stalled. A seed with no bar opened within two bars of now marks it idle
// too. It returns the newest bar time after the step: the larger of the stored newest bar and the newest row
// fetched, complete or forming; zero when it read nothing.
func (k *Keeper) keep(ctx context.Context, inst, gran string, bar time.Duration, now time.Time) (time.Time, error) {
	key := inst + "|" + gran
	if now.Before(k.backoff[key]) {
		return time.Time{}, nil
	}
	if k.idle[key] {
		return k.probe(ctx, inst, gran, bar, now)
	}
	newest, ok, err := k.Store.Newest(ctx, inst, gran)
	if err != nil {
		return time.Time{}, err
	}
	count := seedBars
	if ok {
		if now.Sub(newest) <= freshBars*bar {
			return newest, nil
		}
		count = barsForSpan(now.Sub(newest), bar)
	}
	rows, err := k.fetch(ctx, inst, gran, count, time.Time{})
	if err != nil {
		return newest, err
	}
	after := newestRow(newest, rows)
	if !slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete }) {
		k.backoff[key] = now.Add(zeroBackoff)
		return after, nil
	}
	if _, err := k.Store.Upsert(ctx, inst, gran, rows); err != nil {
		return after, err
	}
	if !ok { // a seed has no earlier window to scan
		k.idle[key] = !live(rows, now, 2*bar)
		return after, nil
	}
	if !slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete && c.Time.After(newest) }) && !live(rows, now, 2*bar) {
		k.idle[key] = true
		return after, nil
	}
	return after, k.repairGaps(ctx, inst, gran, bar, newest.Add(-bar))
}

// probe asks an idle combo for its last bars only on the ticks at minute 1, 16, 31 and 46, as markets reopen on a
// quarter hour. It stores the complete bars, so a bar completed at the reopen is stored by minute 1 after its
// close; it sets no backoff. A complete bar newer than the stored newest bar, or a bar opened within two bars of
// now, clears the mark, as in keep; the probe then repairs the gaps from the pre-probe newest bar on, so the hole
// before the stored probe bars is scanned, and the next ticks fetch the tail as usual. A probe that keeps the mark
// runs no gap scan. It returns the newest bar time after the step, as keep does. A probe that fails while the combo
// stays idle sets its probe error mark, which keeps the combo failing on the non-probe ticks; any other probe clears it.
func (k *Keeper) probe(ctx context.Context, inst, gran string, bar time.Duration, now time.Time) (_ time.Time, err error) {
	if now.UTC().Minute()%15 != 1 {
		return time.Time{}, nil
	}
	key := inst + "|" + gran
	defer func() {
		if err != nil && k.idle[key] {
			k.probeError[key] = true
		} else {
			delete(k.probeError, key)
		}
	}()
	newest, ok, err := k.Store.Newest(ctx, inst, gran)
	if err != nil {
		return time.Time{}, err
	}
	rows, err := k.fetch(ctx, inst, gran, probeBars, time.Time{})
	if err != nil {
		return newest, err
	}
	after := newestRow(newest, rows)
	if slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete }) {
		if _, err := k.Store.Upsert(ctx, inst, gran, rows); err != nil {
			return after, err
		}
	}
	if !slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete && c.Time.After(newest) }) && !live(rows, now, 2*bar) {
		return after, nil
	}
	delete(k.idle, key)
	if !ok {
		return after, nil
	}
	return after, k.repairGaps(ctx, inst, gran, bar, newest.Add(-bar))
}

// newestRow is the later of newest and the newest row's open time.
func newestRow(newest time.Time, rows []Candle) time.Time {
	for _, c := range rows {
		if c.Time.After(newest) {
			newest = c.Time
		}
	}
	return newest
}

// live reports whether a bar, complete or forming, opened within window of now.
func live(rows []Candle, now time.Time, window time.Duration) bool {
	return slices.ContainsFunc(rows, func(c Candle) bool { return now.Sub(c.Time) <= window })
}

// repairGaps refetches up to maxRepairs gaps among the stored bars from from on. A failed repair is logged.
func (k *Keeper) repairGaps(ctx context.Context, inst, gran string, bar time.Duration, from time.Time) error {
	times, err := k.Store.Times(ctx, inst, gran, from)
	if err != nil {
		return err
	}
	repairs := 0
	for i := 1; i < len(times) && repairs < maxRepairs; i++ {
		start, end := times[i-1], times[i]
		if end.Sub(start) <= gapBars*bar {
			continue
		}
		repairs++
		if err := k.repair(ctx, inst, gran, bar, start, end); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			k.Log.Error("candle gap repair failed", "combo", inst+"|"+gran, "from", start, "err", err)
		}
	}
	return nil
}

// repair fetches from the gap start and stores only the complete bars before the gap end.
func (k *Keeper) repair(ctx context.Context, inst, gran string, bar time.Duration, start, end time.Time) error {
	rows, err := k.fetch(ctx, inst, gran, barsForSpan(end.Sub(start), bar), start)
	if err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(c Candle) bool { return !c.Complete || !c.Time.Before(end) })
	if len(rows) == 0 {
		return nil
	}
	_, err = k.Store.Upsert(ctx, inst, gran, rows)
	return err
}

func (k *Keeper) fetch(ctx context.Context, inst, gran string, count int, from time.Time) ([]Candle, error) {
	if err := k.wait(ctx); err != nil {
		return nil, err
	}
	return k.Feeds.Bars(ctx, k.now(), inst, gran, count, from)
}

// wait pauses between the requests of a tick and returns early when ctx ends during the pause.
func (k *Keeper) wait(ctx context.Context) error {
	if k.requested {
		d := k.Pause
		if d == 0 {
			d = pause
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
	k.requested = true
	return nil
}

func (k *Keeper) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

// barsForSpan is the bars covering span plus 2, clamped to 1..maxBars.
func barsForSpan(span, bar time.Duration) int {
	return max(min(int((span+bar-1)/bar)+2, maxBars), 1)
}

// PGStore is the database Store: it reads the settings and the candles from DB.
type PGStore struct {
	DB *sql.DB
}

func (s PGStore) Settings(ctx context.Context) (map[string]any, error) {
	snap, err := settings.Load(ctx, s.DB)
	return snap.Values, err
}

// Pairs adds the M1 and own pairs of every open shadow position to the stored pairs, so the monitor's store reads
// stay fresh. It finds each next stored instrument and granularity with one index search. A comparison of both as a row
// value would search by the instrument alone and read all its bars.
func (s PGStore) Pairs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `WITH RECURSIVE i(s) AS (
			SELECT min(instrument) FROM candles
			UNION ALL SELECT (SELECT min(instrument) FROM candles c WHERE c.instrument > i.s) FROM i WHERE i.s IS NOT NULL),
		g(s, gran) AS (
			SELECT i.s, (SELECT min(granularity) FROM candles c WHERE c.instrument = i.s) FROM i WHERE i.s IS NOT NULL
			UNION ALL SELECT g.s, (SELECT min(granularity) FROM candles c WHERE c.instrument = g.s AND c.granularity > g.gran)
				FROM g WHERE g.gran IS NOT NULL)
		SELECT s || '|' || gran FROM g WHERE gran IS NOT NULL
		UNION SELECT instrument || '|M1' FROM shadow_positions WHERE status = 'open'
		UNION SELECT instrument || '|' || granularity FROM shadow_positions WHERE status = 'open'`)
	if err != nil {
		return nil, err
	}
	return collect[string](rows)
}

func (s PGStore) Newest(ctx context.Context, inst, gran string) (time.Time, bool, error) {
	var t time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT time FROM candles WHERE instrument = $1 AND granularity = $2
		ORDER BY time DESC LIMIT 1`, inst, gran).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

func (s PGStore) Times(ctx context.Context, inst, gran string, from time.Time) ([]time.Time, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT time FROM candles WHERE instrument = $1 AND granularity = $2 AND time >= $3
		ORDER BY time`, inst, gran, db.TS(from))
	if err != nil {
		return nil, err
	}
	return collect[time.Time](rows)
}

// collect scans one column of every row.
func collect[T any](rows *sql.Rows) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s PGStore) Upsert(ctx context.Context, inst, gran string, candles []Candle) (int, error) {
	return Upsert(ctx, s.DB, inst, gran, candles)
}
