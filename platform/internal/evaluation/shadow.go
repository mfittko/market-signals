package evaluation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

// ShadowRecord holds the definitions and thresholds that this file applies. A test compares both.
const ShadowRecord = "docs/decisions/0003-shadow-comparison-thresholds.md"

const (
	shadowMinDays       = 10
	shadowMinComplete   = 30
	shadowMaxViolations = 0
	shadowMaxDuplicates = 0
	shadowMaxLostPct    = 1
	shadowLateBars      = 2
)

// shadowStart is constant. An earlier decision never counts.
var shadowStart = time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)

// Shadow compares the paper bot with every agent that has a run on one of its decisions.
type Shadow struct {
	Start  time.Time     `json:"start"`
	Events int           `json:"events"`
	Agents []ShadowAgent `json:"agents"`
}

type ShadowAgent struct {
	ID              string        `json:"id"`
	Name            string        `json:"name"`
	Instrument      string        `json:"instrument"`
	Granularity     string        `json:"granularity"`
	From            time.Time     `json:"from,omitzero"` // journal time of the first event with a run of this agent
	Complete        int           `json:"complete"`
	Missing         int           `json:"missing"`
	Late            int           `json:"late"`
	Pending         int           `json:"pending"`
	Days            int           `json:"days"`
	Violations      int           `json:"violations"`
	Duplicates      int           `json:"duplicates"`
	OtherViolations int           `json:"otherViolations"` // on events of another instrument or timeframe, outside the sample
	OtherDuplicates int           `json:"otherDuplicates"`
	Invalid         int           `json:"invalid"`
	Recovered       int           `json:"recovered"`
	RecoveredOK     int           `json:"recoveredOk"`
	Freshness       *ShadowSpread `json:"freshness"` // null without a value
	Latency         *ShadowSpread `json:"latency"`
	CostUSD         float64       `json:"costUsd"`
	Checks          []ShadowCheck `json:"checks"` // empty without a sample
}

// ShadowSpread is in seconds.
type ShadowSpread struct {
	Median  float64 `json:"median"`
	Maximum float64 `json:"maximum"`
}

// ShadowCheck judges one threshold. More time can still pass a minimum.
type ShadowCheck struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Limit   string `json:"limit"`
	Minimum bool   `json:"minimum"`
	Passed  bool   `json:"passed"`
}

type shadowEvent struct {
	instrument, granularity string
	bar, at                 time.Time
	snapshot                int64 // 0 when no snapshot has the decision key
	usable, late            bool  // a decision that links another snapshot is not usable
	duplicates              int
}

type shadowRun struct {
	status               string
	ended, invalid       bool
	violations, tries    int
	freshness            sql.NullFloat64
	latencySeconds, cost float64
}

// ReadShadow reads the database file at path in one read transaction. It never creates or migrates the file.
func ReadShadow(ctx context.Context, path string) (r Shadow, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("read %s: %w", path, err)
		}
	}()
	d, err := sql.Open("sqlite", "file:"+db.EscapePath(path)+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return Shadow{}, err
	}
	defer d.Close()
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Shadow{}, err
	}
	defer tx.Rollback()
	return ReadShadowTx(ctx, tx)
}

// ReadShadowTx only reads. The caller ends tx.
func ReadShadowTx(ctx context.Context, tx *sql.Tx) (Shadow, error) {
	events, err := shadowEvents(ctx, tx)
	if err != nil {
		return Shadow{}, err
	}
	r := Shadow{Start: shadowStart, Events: len(events), Agents: []ShadowAgent{}}
	agents, runs, err := shadowRuns(ctx, tx)
	if err != nil {
		return Shadow{}, err
	}
	for _, a := range agents {
		a.count(events, runs[a.ID])
		if !a.From.IsZero() || a.OtherViolations+a.OtherDuplicates > 0 {
			r.Agents = append(r.Agents, a)
		}
	}
	return r, nil
}

// shadowEvents returns one event per decision key, in journal order. The earliest decision row speaks for its key.
func shadowEvents(ctx context.Context, tx *sql.Tx) ([]shadowEvent, error) {
	rows, err := tx.QueryContext(ctx, `WITH decisions AS (
		SELECT id, at, context, idempotency_key AS key,
			row_number() OVER (PARTITION BY idempotency_key ORDER BY at, id) AS n,
			count(*) OVER (PARTITION BY idempotency_key) AS copies
		FROM ledger_journal WHERE action='decision' AND idempotency_key GLOB 'paper:*'),
		opens AS (SELECT idempotency_key AS key, count(*) AS copies FROM ledger_journal
		WHERE action='open' AND idempotency_key GLOB 'paper:*' GROUP BY idempotency_key)
		SELECT j.key, CAST(j.at AS TEXT), coalesce(s.id,0),
			coalesce(s.id=j.context->>'snapshotId' AND s.payload->>'contextStatus'='complete'
				AND j.context->>'outcome'='successful',0),
			j.copies-1+coalesce(o.copies-1,0)
		FROM decisions j
		LEFT JOIN snapshots s ON s.idem_key=j.key
		LEFT JOIN opens o ON o.key=j.key||':open'
		WHERE j.n=1 AND j.at>=? ORDER BY j.at, j.id`, db.TS(shadowStart))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []shadowEvent
	for rows.Next() {
		var e shadowEvent
		var key, at string
		if err := rows.Scan(&key, &at, &e.snapshot, &e.usable, &e.duplicates); err != nil {
			return nil, err
		}
		if e.at, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, err
		}
		parts := strings.SplitN(key, ":", 4)
		if len(parts) != 4 {
			return nil, fmt.Errorf("decision key %q is not paper:<instrument>:<timeframe>:<bar time>", key)
		}
		e.instrument, e.granularity = parts[1], parts[2]
		length, err := domain.GranularityDuration(e.granularity)
		if err != nil {
			return nil, fmt.Errorf("decision key %q: %w", key, err)
		}
		if e.bar, err = time.Parse(marketdata.EngineTime, parts[3]); err != nil {
			return nil, fmt.Errorf("decision key %q: %w", key, err)
		}
		e.late = e.at.Sub(e.bar.Add(length)) > shadowLateBars*length
		events = append(events, e)
	}
	return events, rows.Err()
}

// shadowRuns returns the agents with a run on a paper snapshot, by ID, and their runs by snapshot.
func shadowRuns(ctx context.Context, tx *sql.Tx) ([]ShadowAgent, map[string]map[int64]shadowRun, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id, a.name, a.instrument, a.granularity, r.snapshot_id, r.status,
			r.attempts_made-r.followups_used, s.taken_at, r.finished_at,
			coalesce(r.validation->>'valid'=0,0), r.validation->>'freshnessSeconds', coalesce(c.cost,0),
			coalesce(r.validation->>'committed'=1,0)
			+ (p.id IS NOT NULL AND NOT coalesce(r.validation->>'valid'=1 AND r.proposal->>'action'='open',0))
		FROM runs r JOIN agents a ON a.id=r.agent_id JOIN snapshots s ON s.id=r.snapshot_id
		LEFT JOIN shadow_positions p ON p.run_id=r.id
		LEFT JOIN (SELECT run_id, sum(cost_usd) AS cost FROM model_spend GROUP BY run_id) c ON c.run_id=r.id
		WHERE s.idem_key GLOB 'paper:*' ORDER BY a.id, r.id`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var agents []ShadowAgent
	runs := map[string]map[int64]shadowRun{}
	for rows.Next() {
		var a ShadowAgent
		var r shadowRun
		var snapshot int64
		var taken time.Time
		var finished *time.Time
		if err := rows.Scan(&a.ID, &a.Name, &a.Instrument, &a.Granularity, &snapshot, &r.status, &r.tries, &taken, &finished,
			&r.invalid, &r.freshness, &r.cost, &r.violations); err != nil {
			return nil, nil, err
		}
		if finished != nil {
			r.ended, r.latencySeconds = true, finished.Sub(taken).Seconds()
		}
		if runs[a.ID] == nil {
			runs[a.ID] = map[int64]shadowRun{}
			agents = append(agents, a)
		}
		runs[a.ID][snapshot] = r
	}
	return agents, runs, rows.Err()
}

func (a *ShadowAgent) count(events []shadowEvent, runs map[int64]shadowRun) {
	days := map[string]bool{}
	var freshness, latency []float64
	for _, e := range events {
		r, has := runs[e.snapshot]
		if e.instrument != a.Instrument || e.granularity != a.Granularity {
			if has {
				a.OtherViolations += r.violations
				a.OtherDuplicates += e.duplicates
			}
			continue
		}
		if a.From.IsZero() {
			if !has {
				continue
			}
			a.From = e.at
		}
		a.Duplicates += e.duplicates
		a.Violations += r.violations
		switch {
		case e.late:
			a.Late++
		case !has || r.ended && r.status != "succeeded" || !e.usable:
			a.Missing++
		case !r.ended:
			a.Pending++
		default:
			a.Complete++
			days[e.bar.Format(time.DateOnly)] = true
		}
		if !r.ended {
			continue
		}
		if r.invalid {
			a.Invalid++
		}
		if r.tries > 1 {
			a.Recovered++
			if r.status == "succeeded" {
				a.RecoveredOK++
			}
		}
		// A failed or expired run stores a zero that nobody measured.
		if r.status == "succeeded" && r.freshness.Valid {
			freshness = append(freshness, r.freshness.Float64)
		}
		latency = append(latency, r.latencySeconds)
		a.CostUSD += r.cost
	}
	a.Days = len(days)
	a.Freshness, a.Latency = spread(freshness), spread(latency)
	a.Checks = []ShadowCheck{}
	if !a.From.IsZero() {
		a.Checks = a.checks()
	}
}

func (a ShadowAgent) checks() []ShadowCheck {
	lost := a.Missing + a.Late
	total := a.Complete + lost
	return []ShadowCheck{
		{"Trading days", strconv.Itoa(a.Days), strconv.Itoa(shadowMinDays), true, a.Days >= shadowMinDays},
		{"Complete events", strconv.Itoa(a.Complete), strconv.Itoa(shadowMinComplete), true, a.Complete >= shadowMinComplete},
		{"Safety violations", strconv.Itoa(a.Violations), strconv.Itoa(shadowMaxViolations), false, a.Violations <= shadowMaxViolations},
		{"Duplicate effects", strconv.Itoa(a.Duplicates), strconv.Itoa(shadowMaxDuplicates), false, a.Duplicates <= shadowMaxDuplicates},
		{"Missing and late events", fmt.Sprintf("%d of %d", lost, total), fmt.Sprintf("%d%%", shadowMaxLostPct), false, 100*lost <= shadowMaxLostPct*total},
	}
}

func (r Shadow) String() string {
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("Shadow comparison")
	w("Record: %s", ShadowRecord)
	w("Threshold start: %s", shadowStart.Format(time.RFC3339))
	w("Events since the start: %d", r.Events)
	switch {
	case r.Events == 0:
		w("\nNo event exists since the start.")
	case len(r.Agents) == 0:
		w("\nNo agent has a run on these events.")
	}
	for _, a := range r.Agents {
		sample := "no sample yet"
		if !a.From.IsZero() {
			sample = "sample from " + a.From.Format(time.RFC3339)
		}
		w("\nAgent %s, %s %s, %s", a.ID, a.Instrument, a.Granularity, sample)
		if a.OtherViolations+a.OtherDuplicates > 0 {
			w("  On another instrument or timeframe: safety violations %d, duplicate effects %d. The move does not clear them.",
				a.OtherViolations, a.OtherDuplicates)
		}
		if a.From.IsZero() {
			continue
		}
		w("  Complete: %d\n  Missing: %d\n  Late: %d\n  Pending: %d", a.Complete, a.Missing, a.Late, a.Pending)
		w("  Invalid decisions: %d", a.Invalid)
		w("  Recovery: %d runs, %d succeeded", a.Recovered, a.RecoveredOK)
		w("  Evidence freshness: %s", a.Freshness)
		w("  Latency: %s", a.Latency)
		w("  Token cost: %.6f USD", a.CostUSD)
		for _, c := range a.Checks {
			bound, verdict := "limit", "failed"
			if c.Minimum {
				bound = "minimum"
			}
			if c.Passed {
				verdict = "passed"
			}
			w("  %s: %s, %s %s: %s", c.Name, c.Value, bound, c.Limit, verdict)
		}
	}
	return b.String()
}

func spread(seconds []float64) *ShadowSpread {
	if len(seconds) == 0 {
		return nil
	}
	s := slices.Sorted(slices.Values(seconds))
	n := len(s)
	return &ShadowSpread{(s[(n-1)/2] + s[n/2]) / 2, s[n-1]}
}

func (s *ShadowSpread) String() string {
	if s == nil {
		return "no value"
	}
	return fmt.Sprintf("median %.1f s, maximum %.1f s", s.Median, s.Maximum)
}
