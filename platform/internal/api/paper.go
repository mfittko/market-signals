package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
)

// PaperHook selects the last completed bar for one supplied paper event.
// Use one serial runner per granularity. Independent owners can race capture,
// and separate DB handles do not share RunDecision's in-flight coordination.
// A committed decision reuses its frozen observation times. Restore the original
// event on conflict. A crash or rollback before commit can cost another call.
func PaperHook(st *queue.Store, llm *runtime.LLM, event PaperEvent, timeout time.Duration) scheduler.Hook {
	return scheduler.Hook{Name: "paper", Run: func(ctx context.Context, c scheduler.Cycle) error {
		e := event
		if c.Granularity != e.Granularity {
			return nil
		}
		bar, err := domain.GranularityDuration(e.Granularity)
		if err != nil {
			return err
		}
		cs, err := marketdata.Through(ctx, st.DB, e.Instrument, e.Granularity, c.Start.Add(-bar), 1)
		if err != nil {
			return err
		}
		if len(cs) == 0 || !cs[0].Time.Add(2*bar).After(c.Start) {
			return nil
		}
		e.AsOf = cs[0].Time
		key := queue.PaperDecisionKey(e.Instrument, e.Granularity, e.AsOf)
		var raw []byte
		err = st.DB.QueryRowContext(ctx, "SELECT payload FROM snapshots WHERE idem_key=?", key).Scan(&raw)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// A catch-up bucket can predate our first observation of this bar.
			if e.AvailableAt.IsZero() {
				e.AvailableAt = time.Now()
			}
			raw, err = CapturePaperSnapshot(ctx, st.DB, e)
			if err != nil {
				return err
			}
		case err != nil:
			return err
		case !matchesPaperEvent(raw, e):
			return queue.ErrDigestConflict
		}
		_, err = llm.RunDecision(ctx, st, raw, e.Strategy.Prompt, timeout)
		return err
	}}
}

// Match the exact JSON keys RunDecision reads, ignoring volatile observation times.
func matchesPaperEvent(raw []byte, e PaperEvent) bool {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&m) != nil {
		return false
	}
	ref, _ := m["engineStrategy"].(map[string]any)
	return m["instrument"] == e.Instrument && m["granularity"] == e.Granularity &&
		m["asOf"] == e.AsOf.UTC().Format(marketdata.EngineTime) && m["feed"] == e.Feed && m["event"] == e.Event &&
		ref["name"] == e.Strategy.Name && ref["dbVersion"] == json.Number(strconv.Itoa(e.Strategy.Version)) &&
		ref["version"] == strategyReference(e.Strategy, e.ResolvedAt)["version"]
}
