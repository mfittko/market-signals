package news

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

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

// Poller fetches the free sources for the watched instruments with the Node staleness rule while jobOwner.news is
// go. It runs in the api process, which holds the stack lock, so one poller writes per database. Log must be
// non-nil.
type Poller struct {
	DB      *sql.DB
	Sources *Sources
	Queries map[string]Query
	Log     *slog.Logger
	Now     func() time.Time    // nil means time.Now
	Sleep   func(time.Duration) // the GDELT throttle's sleep; nil means time.Sleep
}

// Run ticks one minute after the previous tick returned, until ctx ends.
func (p *Poller) Run(ctx context.Context) {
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

// Tick polls the first 4 due instruments, in sorted order, when Go owns news. An instrument is due when its newest
// row, poll marker included, was fetched more than 8 minutes ago or it has no row. Each one is fetched, stored and
// marked; a store error is logged, skips the marker and the tick goes on. It returns a settings or staleness read
// error, or the context error when ctx ends.
func (p *Poller) Tick(ctx context.Context) error {
	snap, err := settings.Load(ctx, p.DB)
	if err != nil {
		return err
	}
	if snap.Values[settings.JobOwnerKey("news")] != "go" {
		return nil
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	cutoff := db.TS(now.Add(-staleAfter))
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
	gdelt := &Throttle{Now: p.Now, Sleep: p.Sleep}
	for _, inst := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		items := p.Sources.Fetch(ctx, p.Queries[inst], sourceTimeout, gdelt)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := Store(ctx, p.DB, inst, items, now); err != nil {
			p.Log.Error("news store failed", "instrument", inst, "err", err)
			continue
		}
		if err := marker(ctx, p.DB, inst, now); err != nil {
			p.Log.Error("news poll marker failed", "instrument", inst, "err", err)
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
