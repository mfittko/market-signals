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

// paperClose aligns the last full bar to the scheduler's Unix epoch grid.
func paperClose(start time.Time, bar time.Duration) time.Time {
	seconds := int64(bar / time.Second)
	remainder := start.Unix() % seconds
	if remainder < 0 {
		remainder += seconds
	}
	return time.Unix(start.Unix()-remainder, 0).UTC()
}

// ExpectedPaperBars projects the supplied cycle starts through the inclusive
// cutoff. Keep the original schedule and delay after close for retries. Pass
// combined results to DecisionBacklog to reject conflicting deadlines.
func ExpectedPaperBars(instrument, granularity string, schedule []scheduler.Cycle, through time.Time, afterClose time.Duration) ([]queue.ExpectedPaperBar, error) {
	bar, err := domain.GranularityDuration(granularity)
	if err != nil {
		return nil, err
	}
	if afterClose < 0 || through.IsZero() {
		return nil, errors.New("invalid paper deadline rule or cutoff")
	}
	var bars []queue.ExpectedPaperBar
	seen := make(map[time.Time]bool)
	for _, c := range schedule {
		if c.Granularity != granularity || c.Start.After(through) {
			continue
		}
		if c.Start.IsZero() {
			return nil, errors.New("missing paper cycle start")
		}
		closeAt := paperClose(c.Start, bar)
		if !seen[closeAt] {
			seen[closeAt] = true
			bars = append(bars, queue.ExpectedPaperBar{Instrument: instrument, Granularity: granularity,
				AsOf: closeAt.Add(-bar), Deadline: closeAt.Add(afterClose)})
		}
	}
	return bars, nil
}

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
		e.AsOf = paperClose(c.Start, bar).Add(-bar)
		key := queue.PaperDecisionKey(e.Instrument, e.Granularity, e.AsOf)
		var raw []byte
		err = st.DB.QueryRowContext(ctx, "SELECT payload FROM snapshots WHERE idem_key=?", key).Scan(&raw)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			cs, readErr := marketdata.Through(ctx, st.DB, e.Instrument, e.Granularity, e.AsOf, 1)
			if readErr != nil {
				return readErr
			}
			if len(cs) == 0 || !cs[0].Time.Equal(e.AsOf) {
				return nil
			}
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
