package api

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
)

// Project only the supplied regular schedule. A cycle becomes due at its
// start, even if its decision deadline is later. The cutoff bounds cycle
// starts, not the current journal evidence returned for each key.
func coverageBars(raw string, now time.Time) ([]queue.ExpectedPaperBar, bool) {
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 6 {
		return nil, false
	}
	for _, values := range q {
		if len(values) != 1 {
			return nil, false
		}
	}
	instrument, granularity := q.Get("instrument"), q.Get("granularity")
	const utc = "2006-01-02T15:04:05Z"
	first, fErr := time.Parse(utc, q.Get("first"))
	through, tErr := time.Parse(utc, q.Get("through"))
	cadence, cErr := strconv.ParseUint(q.Get("cadence"), 10, 32)
	delay, dErr := strconv.ParseUint(q.Get("afterClose"), 10, 32)
	if !domain.InstrumentShape.MatchString(instrument) || fErr != nil || tErr != nil ||
		first.Year() < 1 || through.Before(first) || through.Sub(first) > 31*24*time.Hour ||
		cErr != nil || cadence == 0 || dErr != nil {
		return nil, false
	}
	step := time.Duration(cadence) * time.Second
	if through.Sub(first)/step >= 2000 {
		return nil, false
	}
	var schedule []scheduler.Cycle
	for at := first; !at.After(through) && !at.After(now); at = at.Add(step) {
		schedule = append(schedule, scheduler.Cycle{Granularity: granularity, Start: at})
	}
	bars, err := ExpectedPaperBars(instrument, granularity, schedule, through, time.Duration(delay)*time.Second)
	for _, bar := range bars {
		if bar.AsOf.IsZero() || bar.Deadline.IsZero() {
			return nil, false
		}
	}
	return bars, err == nil
}

func (s *Server) decisionCoverage(w http.ResponseWriter, r *http.Request) {
	bars, valid := coverageBars(r.URL.RawQuery, time.Now())
	if !valid {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid combo or schedule"})
		return
	}
	report, err := s.st.DecisionBacklog(r.Context(), bars)
	if err != nil {
		s.fail500(w, err)
		return
	}
	rows := make([]map[string]any, 0, report.Expected)
	for _, b := range report.Rows {
		row := map[string]any{
			"asOf": b.AsOf, "deadline": b.Deadline, "outcome": b.Outcome,
			"late": b.Delay != nil && *b.Delay > 0, "expiredRuns": b.ExpiredRuns,
		}
		if b.Delay != nil {
			row["snapshotId"], row["journalAt"], row["delay"] = b.SnapshotID, b.JournalAt.UTC(), b.Delay.String()
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"expected": report.Expected, "successful": report.Successful, "failed": report.Failed,
		"missing": report.Missing, "unknown": report.Unknown, "late": report.Late, "rows": rows,
	})
}
