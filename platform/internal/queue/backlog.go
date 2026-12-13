package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

type ExpectedPaperBar struct {
	Instrument, Granularity string
	AsOf, Deadline          time.Time
}

type DecisionRow struct {
	ExpectedPaperBar
	Outcome     ledger.DecisionOutcome
	SnapshotID  int64
	JournalAt   *time.Time
	Delay       *time.Duration
	ExpiredRuns int
}

type DecisionBacklog struct {
	Rows                                                 []DecisionRow
	Expected, Successful, Failed, Missing, Unknown, Late int
}

// DecisionBacklog reports only the bars the caller knows are due. A single
// SELECT sees one SQLite snapshot, independent of agent fan-out or run status.
func (s *Store) DecisionBacklog(ctx context.Context, bars []ExpectedPaperBar) (DecisionBacklog, error) {
	var report DecisionBacklog
	keys := make([]string, 0, len(bars))
	seen := make(map[string]time.Time)
	for _, b := range bars {
		b.AsOf, b.Deadline = b.AsOf.UTC(), b.Deadline.UTC()
		duration, err := domain.GranularityDuration(b.Granularity)
		if err != nil || b.Instrument == "" || strings.TrimSpace(b.Instrument) != b.Instrument || !utf8.ValidString(b.Instrument) ||
			b.AsOf.IsZero() || b.AsOf.Year() < 0 || b.AsOf.Year() > 9999 {
			return DecisionBacklog{}, errors.New("invalid expected paper bar")
		}
		if b.Deadline.IsZero() || b.Deadline.Year() > 9999 || b.Deadline.Before(b.AsOf.Add(duration)) {
			return DecisionBacklog{}, errors.New("invalid paper decision deadline")
		}
		key := PaperDecisionKey(b.Instrument, b.Granularity, b.AsOf)
		if prior, ok := seen[key]; ok {
			if prior != b.Deadline {
				return DecisionBacklog{}, errors.New("conflicting paper decision deadlines")
			}
			continue
		}
		seen[key] = b.Deadline
		keys = append(keys, key)
		report.Rows = append(report.Rows, DecisionRow{ExpectedPaperBar: b})
	}
	report.Expected = len(keys)
	raw, _ := json.Marshal(keys) // strings only
	// SQLite accepts duplicate JSON keys. Reject ambiguous fields before
	// interpreting the first occurrence as the committed outcome.
	rows, err := s.DB.QueryContext(ctx, `SELECT k.key, s.id, s.source, j.id, CAST(j.at AS TEXT),
		json_type(j.context,'$.snapshotId')='integer' AND j.context->>'snapshotId'=s.id
		AND NOT EXISTS (SELECT 1 FROM json_each(j.context)
			WHERE key IN ('snapshotId','proposal','outcome') GROUP BY key HAVING count(*)>1)
		AND (SELECT count(*) FROM json_each(j.context,'$.proposal') WHERE key='action')=1,
		j.context->'outcome', j.context->>'$.proposal.action', coalesce(e.expired,0)
		FROM json_each($1) k
		LEFT JOIN snapshots s ON s.idem_key=k.value
		LEFT JOIN (SELECT snapshot_id, count(*) AS expired FROM runs
			WHERE status='expired' GROUP BY snapshot_id) e ON e.snapshot_id=s.id
		LEFT JOIN ledger_journal j ON j.action='decision' AND j.idempotency_key=k.value`, string(raw))
	if err != nil {
		return DecisionBacklog{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		var snapshot, journal sql.NullInt64
		var source, at, outcome, action sql.NullString
		var linked sql.NullBool
		var expired int
		if err := rows.Scan(&i, &snapshot, &source, &journal, &at, &linked, &outcome, &action, &expired); err != nil {
			return DecisionBacklog{}, err
		}
		r := &report.Rows[i]
		if !snapshot.Valid && !journal.Valid {
			r.Outcome = "missing"
			report.Missing++
			continue
		}
		if r.Outcome != "" || source.String != "engine" || !linked.Bool {
			return DecisionBacklog{}, errors.New("ambiguous or unlinked paper decision")
		}
		switch action.String {
		case "open", "close", "hold":
		default:
			return DecisionBacklog{}, errors.New("invalid paper decision action")
		}
		switch {
		case !outcome.Valid && action.String == "hold":
			r.Outcome = "unknown"
			report.Unknown++
		case !outcome.Valid || outcome.String == `"successful"`:
			r.Outcome = ledger.DecisionSuccessful
			report.Successful++
		case outcome.String == `"failed"` && action.String == "hold":
			r.Outcome = ledger.DecisionFailed
			report.Failed++
		default:
			return DecisionBacklog{}, errors.New("invalid paper decision outcome")
		}
		t, err := time.Parse(time.RFC3339Nano, at.String)
		if err != nil || t.IsZero() {
			return DecisionBacklog{}, errors.New("invalid paper decision journal time")
		}
		delay := t.Sub(r.Deadline)
		if !r.Deadline.Add(delay).Equal(t) {
			return DecisionBacklog{}, errors.New("paper decision delay out of range")
		}
		r.SnapshotID, r.JournalAt, r.Delay = snapshot.Int64, &t, &delay
		r.ExpiredRuns = expired
		if delay > 0 {
			report.Late++
		}
	}
	if err := rows.Err(); err != nil {
		return DecisionBacklog{}, err
	}
	return report, nil
}
