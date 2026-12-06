package scheduler

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

// CycleState is the cursor row of one served granularity, as health reads it.
type CycleState struct {
	Granularity string
	Minutes     int // the cadence of the last started cycle
	Cadence     int // the cadence the settings give now
	StartedAt   time.Time
	Finished    bool   // the last started cycle has finished
	Outcome     string // of the last finished cycle: ok, hook_error, deadline, or "" before the first finish
	Detail      string // for hook_error, the comma-joined names of the failed hooks
}

// Health returns the cursor rows of the granularities the runner serves now, sorted by granularity. A served
// granularity with no row is left out, and so is a row of a granularity that is no longer served.
func Health(ctx context.Context, d *sql.DB) ([]CycleState, error) {
	snap, err := settings.Load(ctx, d)
	if err != nil {
		return nil, err
	}
	grans := Granularities(snap.Values)
	args := make([]any, len(grans))
	for i, g := range grans {
		args[i] = g
	}
	rows, err := d.QueryContext(ctx, `SELECT granularity, minutes, started_at, finished_at IS NOT NULL, COALESCE(outcome, ''),
		COALESCE(detail, '') FROM cycle_cursor WHERE granularity IN (?`+strings.Repeat(", ?", len(grans)-1)+`) ORDER BY granularity`,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CycleState
	for rows.Next() {
		var s CycleState
		if err := rows.Scan(&s.Granularity, &s.Minutes, &s.StartedAt, &s.Finished, &s.Outcome, &s.Detail); err != nil {
			return nil, err
		}
		s.StartedAt = s.StartedAt.UTC()
		s.Cadence = Cadence(snap.Values, s.Granularity)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
