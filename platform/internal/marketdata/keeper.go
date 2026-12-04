package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"net/http"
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
// keep-fresh rules, while jobOwner.candles is go. It runs in the api process, which holds the stack lock, so one keeper fetches
// per database. Its backoff and idle marks live in memory, so a restart clears them. Log must be non-nil, and Tick
// is not safe for concurrent use; Run calls it from one goroutine.
type Keeper struct {
	Store   Store
	Client  *http.Client
	Log     *slog.Logger
	BaseURL string           // "" means Endpoint; tests point it at a fake provider
	Now     func() time.Time // nil means time.Now
	Pause   time.Duration    // between requests; 0 means 250 ms

	backoff   map[string]time.Time // combo to the end of its zero-row backoff
	idle      map[string]bool      // combos whose market looks closed
	requested bool                 // a request went out in this tick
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

// Tick sweeps every combo once when Go owns candles. It returns a settings or stored-pairs read error. A combo's
// own fetch, parse or store error is logged and sets no backoff, so the next tick retries it.
func (k *Keeper) Tick(ctx context.Context) error {
	vals, err := k.Store.Settings(ctx)
	if err != nil || vals[settings.JobOwnerKey("candles")] != "go" {
		return err
	}
	stored, err := k.Store.Pairs(ctx)
	if err != nil {
		return err
	}
	if k.backoff == nil {
		k.backoff, k.idle = map[string]time.Time{}, map[string]bool{}
	}
	k.requested = false
	now := k.now()
	for _, combo := range combos(vals, stored) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		inst, gran, _ := strings.Cut(combo, "|")
		bar, err := domain.GranularityDuration(gran)
		if err != nil || inst == "" {
			continue
		}
		if err := k.keep(ctx, inst, gran, bar, now); err != nil && ctx.Err() == nil {
			k.Log.Error("candle keep failed", "combo", combo, "err", err)
		}
	}
	return nil
}

// combos is the sorted set of watcher pairs, bot.bots keys and the store's pairs.
func combos(vals map[string]any, stored []string) []string {
	set := map[string]bool{}
	if w, ok := vals["watchers"].(string); ok {
		maps.Copy(set, settings.PairSet(w))
	}
	if b, ok := vals["bot"].(map[string]any); ok {
		if bots, ok := b["bots"].(map[string]any); ok {
			for key := range bots {
				set[settings.NormPair(key)] = true
			}
		}
	}
	for _, p := range stored {
		set[p] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// keep seeds a combo with no stored bar, or fetches the tail of a stale one and repairs the gaps in it. A tail
// with complete bars but none newer than the stored newest and no bar opened within two bars of now marks the combo
// idle: its market is closed or the provider stalled.
func (k *Keeper) keep(ctx context.Context, inst, gran string, bar time.Duration, now time.Time) error {
	key := inst + "|" + gran
	if now.Before(k.backoff[key]) {
		return nil
	}
	if k.idle[key] {
		return k.probe(ctx, inst, gran, bar, now)
	}
	newest, ok, err := k.Store.Newest(ctx, inst, gran)
	if err != nil {
		return err
	}
	count := seedBars
	if ok {
		if now.Sub(newest) <= freshBars*bar {
			return nil
		}
		count = barsForSpan(now.Sub(newest), bar)
	}
	rows, err := k.fetch(ctx, inst, gran, count, time.Time{})
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete }) {
		k.backoff[key] = now.Add(zeroBackoff)
		return nil
	}
	if _, err := k.Store.Upsert(ctx, inst, gran, rows); err != nil || !ok {
		return err // a seed has no earlier window to scan
	}
	if !slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete && c.Time.After(newest) }) && !live(rows, now, 2*bar) {
		k.idle[key] = true
		return nil
	}
	return k.repairGaps(ctx, inst, gran, bar, newest.Add(-bar))
}

// probe asks an idle combo for its last bars only on the ticks at minute 1, 16, 31 and 46, as markets reopen on a
// quarter hour. It stores the complete bars, so a bar completed at the reopen is stored by minute 1 after its
// close; it sets no backoff. A complete bar newer than the stored newest bar, or a bar opened within two bars of
// now, clears the mark, as in keep; the probe then repairs the gaps from the pre-probe newest bar on, so the hole
// before the stored probe bars is scanned, and the next ticks fetch the tail as usual. A probe that keeps the mark
// runs no gap scan.
func (k *Keeper) probe(ctx context.Context, inst, gran string, bar time.Duration, now time.Time) error {
	if now.UTC().Minute()%15 != 1 {
		return nil
	}
	newest, ok, err := k.Store.Newest(ctx, inst, gran)
	if err != nil {
		return err
	}
	rows, err := k.fetch(ctx, inst, gran, probeBars, time.Time{})
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete }) {
		if _, err := k.Store.Upsert(ctx, inst, gran, rows); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(rows, func(c Candle) bool { return c.Complete && c.Time.After(newest) }) && !live(rows, now, 2*bar) {
		return nil
	}
	delete(k.idle, inst+"|"+gran)
	if !ok {
		return nil
	}
	return k.repairGaps(ctx, inst, gran, bar, newest.Add(-bar))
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

// fetch pauses between the requests of a tick and returns early when ctx ends during the pause.
func (k *Keeper) fetch(ctx context.Context, inst, gran string, count int, from time.Time) ([]Candle, error) {
	if k.requested {
		d := k.Pause
		if d == 0 {
			d = pause
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(d):
		}
	}
	k.requested = true
	base := k.BaseURL
	if base == "" {
		base = Endpoint
	}
	return Fetch(ctx, k.Client, base, inst, gran, count, from)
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
// stay fresh.
func (s PGStore) Pairs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT instrument || '|' || granularity FROM candles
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
