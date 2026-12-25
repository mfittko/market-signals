package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// RunRow is the list-view shape: a run joined to its agent and snapshot.
type RunRow struct {
	Run
	AgentName   string    `json:"agentName"`
	Runtime     string    `json:"runtime"`
	Instrument  string    `json:"instrument"`
	Granularity string    `json:"granularity"`
	Event       string    `json:"event"`
	Source      string    `json:"source"`
	SnapTakenAt time.Time `json:"snapshotTakenAt"`
}

type RunFilter struct {
	Status  string
	AgentID string
	Limit   int
}

func (s *Store) ListRuns(ctx context.Context, f RunFilter) ([]RunRow, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+runCols+`, a.name, a.runtime, sn.instrument, sn.granularity, sn.event, sn.source, sn.taken_at
		FROM runs r JOIN agents a ON a.id=r.agent_id JOIN snapshots sn ON sn.id=r.snapshot_id
		WHERE ($1='' OR r.status=$1) AND ($2='' OR r.agent_id=$2) ORDER BY r.id DESC LIMIT $3`, f.Status, f.AgentID, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunRow{}
	for rows.Next() {
		var x RunRow
		var prop, val, leg, usage, strat []byte
		if err := rows.Scan(&x.ID, &x.AgentID, &x.SnapshotID, &x.Trigger, &x.Status, &x.AttemptsMade, &x.MaxAttempts, &x.FollowupsUsed, &x.CancelRequested,
			&x.WaitReason, &x.WaitUntil, &x.StopReason, &prop, &val, &leg, &x.Comparison, &usage, &x.CreatedAt, &x.UpdatedAt, &x.FinishedAt, &strat,
			&x.AgentName, &x.Runtime, &x.Instrument, &x.Granularity, &x.Event, &x.Source, &x.SnapTakenAt); err != nil {
			return nil, err
		}
		x.Proposal, x.Validation, x.LegacyDecision, x.Usage, x.Strategy = prop, val, leg, usage, strategyRef(strat)
		out = append(out, x)
	}
	return out, rows.Err()
}

type RunDetail struct {
	Run      Run       `json:"run"`
	Agent    Agent     `json:"agent"`
	Snapshot Snapshot  `json:"snapshot"`
	Attempts []Attempt `json:"attempts"`
	Events   []Event   `json:"events"`
}

func (s *Store) GetRun(ctx context.Context, id int64) (*RunDetail, error) {
	var d RunDetail
	var err error
	if d.Run, err = scanRun(s.DB.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs r WHERE r.id=$1`, id)); err != nil {
		return nil, ErrNotFound
	}
	if d.Agent, err = s.GetAgent(ctx, d.Run.AgentID); err != nil {
		return nil, err
	}
	var payload []byte
	if err := s.DB.QueryRowContext(ctx, `SELECT id,idem_key,instrument,granularity,event,source,payload,digest,taken_at FROM snapshots WHERE id=$1`, d.Run.SnapshotID).
		Scan(&d.Snapshot.ID, &d.Snapshot.IdemKey, &d.Snapshot.Instrument, &d.Snapshot.Granularity, &d.Snapshot.Event, &d.Snapshot.Source, &payload, &d.Snapshot.Digest, &d.Snapshot.TakenAt); err != nil {
		return nil, err
	}
	d.Snapshot.Payload = payload
	ar, err := s.DB.QueryContext(ctx, `SELECT id,run_id,attempt_no,worker_id,status,tool_calls,started_at,ended_at,lease_expires_at,COALESCE(error,''),usage FROM attempts WHERE run_id=$1 ORDER BY attempt_no`, id)
	if err != nil {
		return nil, err
	}
	defer ar.Close()
	d.Attempts = []Attempt{}
	for ar.Next() {
		var a Attempt
		var usage []byte
		if err := ar.Scan(&a.ID, &a.RunID, &a.AttemptNo, &a.WorkerID, &a.Status, &a.ToolCalls, &a.StartedAt, &a.EndedAt, &a.LeaseUntil, &a.Error, &usage); err != nil {
			return nil, err
		}
		a.Usage = usage
		d.Attempts = append(d.Attempts, a)
	}
	if err := ar.Err(); err != nil {
		return nil, err
	}
	ar.Close()
	if d.Events, err = s.eventsQuery(ctx, `WHERE run_id=$1 ORDER BY id LIMIT $2`, id, 2000); err != nil {
		return nil, err
	}
	return &d, nil
}

// eventsQuery reads run events; rest is the WHERE, ORDER BY and LIMIT with their own placeholders.
func (s *Store) eventsQuery(ctx context.Context, rest string, args ...any) ([]Event, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,run_id,attempt_id,kind,payload,at FROM run_events `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var p []byte
		if err := rows.Scan(&e.ID, &e.RunID, &e.AttemptID, &e.Kind, &p, &e.At); err != nil {
			return nil, err
		}
		e.Payload = p
		out = append(out, e)
	}
	return out, rows.Err()
}

// EventsAfter is the durable catch-up read behind the live stream.
func (s *Store) EventsAfter(ctx context.Context, after int64, limit int) ([]Event, error) {
	return s.eventsQuery(ctx, `WHERE id > $1 ORDER BY id LIMIT $2`, after, limit)
}

type WorkerInfo struct {
	ID           string          `json:"id"`
	Runtimes     []string        `json:"runtimes"`
	Capabilities json.RawMessage `json:"capabilities"`
	LastSeen     time.Time       `json:"lastSeen"`
	Online       bool            `json:"online"`
}

type Stats struct {
	ByStatus map[string]int `json:"byStatus"`
	// Shadow counts the comparisons of succeeded runs, without the runs that ended in a fail-safe hold.
	Shadow    map[string]int `json:"shadow"`
	Invalid   int            `json:"invalidProposals"`
	QueueDeep int            `json:"queueDepth"`
	Workers   []WorkerInfo   `json:"workers"`
	LatestEvt int64          `json:"latestEventId"`
	// OldestQueued is the age of the oldest claimable run, from its run_after; 0 when none is claimable.
	OldestQueued float64 `json:"oldestQueuedSeconds"`
	Leases       Leases  `json:"leases"`
	// CancelRequested counts unfinished runs whose cancel the worker has not acknowledged yet.
	CancelRequested int `json:"cancelRequested"`
	// LateEvents24h counts engine events stored in the last 24 h with the late label; they enqueued no run.
	LateEvents24h int `json:"lateEvents24h"`
}

// Leases counts running attempts by lease state.
type Leases struct {
	Running      int `json:"running"`
	ExpiringSoon int `json:"expiringSoon"` // expires within 15 s
	Expired      int `json:"expired"`      // not reaped yet
}

func (s *Store) Stats(ctx context.Context) (*Stats, error) {
	st := &Stats{ByStatus: map[string]int{}, Shadow: map[string]int{}, Workers: []WorkerInfo{}}
	now := txNow()
	rows, err := s.DB.QueryContext(ctx, `SELECT status, count(*), count(*) FILTER (WHERE cancel_requested AND status NOT IN ('succeeded','failed','cancelled','expired'))
		FROM runs GROUP BY status`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var n, c int
		if err := rows.Scan(&k, &n, &c); err != nil {
			rows.Close()
			return nil, err
		}
		st.ByStatus[k] = n
		st.CancelRequested += c
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var oldest time.Time
	err = s.DB.QueryRowContext(ctx, `SELECT run_after FROM runs WHERE status='queued' AND run_after<=$1 ORDER BY run_after LIMIT 1`, db.TS(now)).Scan(&oldest)
	switch {
	case err == nil:
		st.OldestQueued = max(now.Sub(oldest).Seconds(), 0)
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE lease_expires_at > $1 AND lease_expires_at <= $2),
		count(*) FILTER (WHERE lease_expires_at <= $1)
		FROM attempts WHERE status='running'`, db.TS(now), db.TS(now.Add(15*time.Second))).Scan(&st.Leases.Running, &st.Leases.ExpiringSoon, &st.Leases.Expired); err != nil {
		return nil, err
	}
	// a fail-safe hold is no decision of the agent, so it neither agrees nor differs; a model can write the same text into another action
	rows, err = s.DB.QueryContext(ctx, `SELECT comparison, count(*) FROM runs
		WHERE status='succeeded' AND NOT (proposal->>'action' IS 'hold' AND COALESCE(proposal->>'reasoning','') GLOB 'fail-safe hold:*') GROUP BY comparison`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, err
		}
		st.Shadow[k] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM runs WHERE validation->'valid' = 'false'`).Scan(&st.Invalid); err != nil {
		return nil, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM snapshots WHERE source='engine' AND taken_at > $1 AND payload->'late' = 'true'`,
		db.TS(now.Add(-24*time.Hour))).Scan(&st.LateEvents24h); err != nil {
		return nil, err
	}
	st.QueueDeep = st.ByStatus["queued"]
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(max(id),0) FROM run_events`).Scan(&st.LatestEvt); err != nil {
		return nil, err
	}
	wr, err := s.DB.QueryContext(ctx, `SELECT id,runtimes,capabilities,last_seen FROM workers ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer wr.Close()
	for wr.Next() {
		var w WorkerInfo
		var rt, c []byte
		if err := wr.Scan(&w.ID, &rt, &c, &w.LastSeen); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(rt, &w.Runtimes)
		w.Capabilities = c
		w.Online = now.Sub(w.LastSeen) < 15*time.Second
		st.Workers = append(st.Workers, w)
	}
	return st, wr.Err()
}
