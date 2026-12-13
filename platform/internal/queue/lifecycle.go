package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
)

// txNow reads the clock at the microsecond precision used for stored times.
func txNow() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// jsonArg binds JSON as text, because a JSON column's CHECK refuses a BLOB; nil stays NULL.
func jsonArg(b []byte) any {
	if b == nil {
		return nil
	}
	return string(b)
}

// secs is n seconds as a duration.
func secs(n int) time.Duration { return time.Duration(n) * time.Second }

// inWrite runs fn in one serial write and returns its result with the write's error.
// An error listed in commitOn still commits fn's writes and is returned after the commit.
func inWrite[T any](ctx context.Context, d *sql.DB, fn func(*sql.Tx) (T, error), commitOn ...error) (T, error) {
	var out T
	var after error
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		var err error
		out, err = fn(tx)
		for _, e := range commitOn {
			if errors.Is(err, e) {
				after, err = err, nil
			}
		}
		return err
	})
	if err != nil {
		return out, err
	}
	return out, after
}

// RegisterWorker records a worker and its reported runtime capabilities.
func (s *Store) RegisterWorker(ctx context.Context, id string, runtimes []string, caps json.RawMessage) error {
	if len(caps) == 0 {
		caps = json.RawMessage(`{}`)
	}
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO workers (id,runtimes,capabilities,last_seen) VALUES ($1,$2,$3,$4)
			ON CONFLICT (id) DO UPDATE SET runtimes=$2, capabilities=$3, last_seen=$4`, id, jsonList(runtimes), string(caps), db.TS(txNow()))
		return err
	})
}

const runCols = `r.id,r.agent_id,r.snapshot_id,r.trigger,r.status,r.attempts_made,r.max_attempts,r.followups_used,r.cancel_requested,
	COALESCE(r.wait_reason,''),r.wait_until,COALESCE(r.stop_reason,''),r.proposal,r.validation,r.legacy_decision,r.comparison,r.usage,
	r.created_at,r.updated_at,r.finished_at,r.strategy`

func scanRun(r scanner) (Run, error) {
	var x Run
	var prop, val, leg, usage, strat []byte
	err := r.Scan(&x.ID, &x.AgentID, &x.SnapshotID, &x.Trigger, &x.Status, &x.AttemptsMade, &x.MaxAttempts, &x.FollowupsUsed, &x.CancelRequested,
		&x.WaitReason, &x.WaitUntil, &x.StopReason, &prop, &val, &leg, &x.Comparison, &usage, &x.CreatedAt, &x.UpdatedAt, &x.FinishedAt, &strat)
	x.Proposal, x.Validation, x.LegacyDecision, x.Usage, x.Strategy = prop, val, leg, usage, strategyRef(strat)
	if len(usage) == 0 {
		x.Usage = json.RawMessage(`{}`)
	}
	return x, err
}

// strategyRef is a run's frozen strategy without its prompt, or nil when the stored value is not an object.
func strategyRef(b []byte) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || m == nil {
		return nil
	}
	delete(m, "prompt")
	out, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return out
}

// Claim expires overdue candidates and leases the oldest remaining runnable run for this worker.
// db.Write runs one write at a time, so concurrent claimers pick different runs, never the same one.
func (s *Store) Claim(ctx context.Context, workerID string, runtimes []string) (*Claim, error) {
	if len(runtimes) == 0 {
		return nil, nil // no agent runtime can match an empty list
	}
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (*Claim, error) { return s.claimTx(ctx, tx, workerID, runtimes) })
}

func (s *Store) claimTx(ctx context.Context, tx *sql.Tx, workerID string, runtimes []string) (*Claim, error) {
	args := []any{db.TS(txNow())}
	marks := make([]string, len(runtimes))
	for i, rt := range runtimes {
		args = append(args, rt)
		marks[i] = fmt.Sprintf("$%d", i+2)
	}
	var c Claim
	var runID int64
	var now time.Time
	var err error
	// Match the partial runs_claim_idx predicate so each lookup skips terminal history.
	query := `SELECT r.id, r.run_after FROM runs r JOIN agents a ON a.id=r.agent_id
		WHERE r.status IN ('queued', 'waiting_for_event') AND r.status='queued' AND r.run_after<=$1
		AND (a.enabled OR r.trigger LIKE 'operator:%') AND a.runtime IN (` + strings.Join(marks, ",") + `)
		ORDER BY r.run_after, r.id LIMIT 1`
	for {
		var after time.Time
		err = tx.QueryRowContext(ctx, query, args...).Scan(&runID, &after)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if c.Agent, err = scanAgent(tx.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id=(SELECT agent_id FROM runs WHERE id=$1)`, runID)); err != nil {
			return nil, err
		}
		// Expiring earlier candidates can consume the next run's deadline or lease.
		now = txNow()
		if !queueExpired(after, c.Agent.Budgets, now) {
			break
		}
		if err := s.expireQueued(ctx, tx, runID, now); err != nil {
			return nil, err
		}
	}
	var attemptNo int
	if err := tx.QueryRowContext(ctx, `UPDATE runs SET status='running', attempts_made=attempts_made+1, updated_at=$2 WHERE id=$1 RETURNING attempts_made`, runID, db.TS(now)).Scan(&attemptNo); err != nil {
		return nil, err
	}
	// writes are serial, so the next fence above every earlier one is free
	var fence int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(fence),0)+1 FROM attempts`).Scan(&fence); err != nil {
		return nil, err
	}
	lease := now.Add(secs(c.Agent.Budgets.LeaseSeconds))
	c.Attempt = Attempt{RunID: runID, AttemptNo: attemptNo, WorkerID: workerID, Fence: fence, Status: "running", StartedAt: now, LeaseUntil: lease, Usage: json.RawMessage(`{}`)}
	if err := tx.QueryRowContext(ctx, `INSERT INTO attempts (run_id,attempt_no,worker_id,fence,lease_expires_at,started_at)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`, runID, attemptNo, workerID, fence, db.TS(lease), db.TS(now)).Scan(&c.Attempt.ID); err != nil {
		return nil, err
	}
	if c.Run, err = scanRun(tx.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs r WHERE r.id=$1`, runID)); err != nil {
		return nil, err
	}
	var payload []byte
	if err := tx.QueryRowContext(ctx, `SELECT id,idem_key,instrument,granularity,event,source,payload,digest,taken_at FROM snapshots WHERE id=$1`, c.Run.SnapshotID).
		Scan(&c.Snapshot.ID, &c.Snapshot.IdemKey, &c.Snapshot.Instrument, &c.Snapshot.Granularity, &c.Snapshot.Event, &c.Snapshot.Source, &payload, &c.Snapshot.Digest, &c.Snapshot.TakenAt); err != nil {
		return nil, err
	}
	var frozen []byte
	if err := tx.QueryRowContext(ctx, `SELECT strategy FROM runs WHERE id=$1`, runID).Scan(&frozen); err != nil {
		return nil, err
	}
	c.Snapshot.Payload = governed(payload, frozen)
	var notes []byte
	if err := tx.QueryRowContext(ctx, `SELECT notes FROM sessions WHERE id=(SELECT session_id FROM runs WHERE id=$1)`, runID).Scan(&notes); err != nil {
		return nil, err
	}
	c.Notes = notes
	if err := s.emit(ctx, tx, runID, &c.Attempt.ID, "claimed", map[string]any{"attempt": attemptNo, "worker": workerID}); err != nil {
		return nil, err
	}
	return &c, nil
}

// governed returns the payload a worker sees. Its strategy is the run's frozen console
// strategy, or the engine's when the run has none, so one prompt governs entry and
// management. engineStrategy stays beside it as a reference without its prompt. Ingest
// checks the cap on this same output, so the claimed payload stays inside it. Every object
// payload is re-encoded compactly, so the claimed payload has one form whatever spacing the
// stored column text carries.
func governed(payload, frozen []byte) []byte {
	var m map[string]any
	if json.Unmarshal(payload, &m) != nil || m == nil {
		return payload
	}
	engine, hasEngine := m["engineStrategy"].(map[string]any)
	var f any
	if frozen != nil && string(frozen) != "null" && json.Unmarshal(frozen, &f) == nil {
		m["strategy"] = f
	} else if hasEngine {
		m["strategy"] = engine
	}
	if hasEngine {
		ref := map[string]any{}
		for k, v := range engine {
			if k != "prompt" {
				ref[k] = v
			}
		}
		m["engineStrategy"] = ref
	}
	out, err := domain.EncodeSnapshot(m)
	if err != nil {
		return payload
	}
	return out
}

type live struct {
	runID           int64
	attemptStatus   string
	live            bool
	cancelRequested bool
	runStatus       string
	pendingWait     []byte
	attemptNo       int
}

// lockAttempt loads the attempt and its run inside a serial write. Anything but the
// current running, unexpired attempt with the matching fence is ErrStale.
func lockAttempt(ctx context.Context, tx *sql.Tx, now time.Time, attemptID, fence int64) (live, error) {
	var l live
	var f int64
	err := tx.QueryRowContext(ctx, `SELECT a.run_id,a.status,a.lease_expires_at > $2,r.cancel_requested,r.status,a.pending_wait,a.attempt_no,a.fence
		FROM attempts a JOIN runs r ON r.id=a.run_id WHERE a.id=$1`, attemptID, db.TS(now)).
		Scan(&l.runID, &l.attemptStatus, &l.live, &l.cancelRequested, &l.runStatus, &l.pendingWait, &l.attemptNo, &f)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrStale
	}
	if err != nil {
		return l, err
	}
	if f != fence {
		return l, ErrStale
	}
	return l, nil
}

func (l live) current() error {
	if l.attemptStatus != "running" || !l.live {
		return ErrStale
	}
	return nil
}

// Heartbeat extends the lease by the run's agent leaseSeconds budget and reports a pending cancellation.
func (s *Store) Heartbeat(ctx context.Context, attemptID, fence int64) (cancel bool, err error) {
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (bool, error) { return s.heartbeatTx(ctx, tx, attemptID, fence) })
}

func (s *Store) heartbeatTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64) (bool, error) {
	now := txNow()
	l, err := lockAttempt(ctx, tx, now, attemptID, fence)
	if err != nil {
		return false, err
	}
	if err := l.current(); err != nil {
		return false, err
	}
	ag, err := scanAgent(tx.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id=(SELECT agent_id FROM runs WHERE id=$1)`, l.runID))
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET lease_expires_at=$2 WHERE id=$1`, attemptID, db.TS(now.Add(secs(ag.Budgets.LeaseSeconds)))); err != nil {
		return false, err
	}
	// a worker with every slot busy sends no claim, so its heartbeat keeps it online
	if _, err := tx.ExecContext(ctx, `UPDATE workers SET last_seen=$2 WHERE id=(SELECT worker_id FROM attempts WHERE id=$1)`, attemptID, db.TS(now)); err != nil {
		return false, err
	}
	return l.cancelRequested, nil
}

// AppendEvent records a worker-side step for an attempt it still owns.
func (s *Store) AppendEvent(ctx context.Context, attemptID, fence int64, kind string, payload json.RawMessage) (cancel bool, err error) {
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (bool, error) { return s.appendEventTx(ctx, tx, attemptID, fence, kind, payload) })
}

func (s *Store) appendEventTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64, kind string, payload json.RawMessage) (bool, error) {
	l, err := lockAttempt(ctx, tx, txNow(), attemptID, fence)
	if err != nil {
		return false, err
	}
	if err := l.current(); err != nil {
		return false, err
	}
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_events (run_id,attempt_id,kind,payload) VALUES ($1,$2,$3,$4)`, l.runID, attemptID, kind, string(payload)); err != nil {
		return false, err
	}
	return l.cancelRequested, nil
}

// ToolContext is what the tool gateway needs after authorization.
type ToolContext struct {
	RunID    int64
	Agent    Agent
	Snapshot Snapshot
}

// AuthorizeTool enforces the allowlist and the tool budget of the current
// follow-up window (shared by retries) at execution time, so a model asking
// for an undeclared tool never reaches an executor. Denials are logged as events.
func (s *Store) AuthorizeTool(ctx context.Context, attemptID, fence int64, name string, args json.RawMessage) (*ToolContext, error) {
	// a denial's event commits, then the caller gets its sentinel
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (*ToolContext, error) {
		return s.authorizeToolTx(ctx, tx, attemptID, fence, name)
	}, ErrForbidden, ErrBudget)
}

func (s *Store) authorizeToolTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64, name string) (*ToolContext, error) {
	l, err := lockAttempt(ctx, tx, txNow(), attemptID, fence)
	if err != nil {
		return nil, err
	}
	if err := l.current(); err != nil {
		return nil, err
	}
	if l.cancelRequested {
		return nil, ErrCancelled
	}
	var tc ToolContext
	tc.RunID = l.runID
	var agentID string
	var frozen []byte
	if err := tx.QueryRowContext(ctx, `SELECT agent_id, snapshot_id, strategy FROM runs WHERE id=$1`, l.runID).Scan(&agentID, &tc.Snapshot.ID, &frozen); err != nil {
		return nil, err
	}
	if tc.Agent, err = scanAgent(tx.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id=$1`, agentID)); err != nil {
		return nil, err
	}
	deny := func(reason string, sentinel error) (*ToolContext, error) {
		if err := s.emit(ctx, tx, l.runID, &attemptID, "tool_denied", map[string]any{"tool": name, "reason": reason}); err != nil {
			return nil, err
		}
		return nil, sentinel
	}
	allowed := false
	for _, t := range tc.Agent.AllowedTools {
		if t == name {
			allowed = true
		}
	}
	if !allowed {
		return deny("not in the declared toolset", ErrForbidden)
	}
	// The budget window is every attempt after the last follow-up wait, so a retry
	// inherits the spent calls and a woken follow-up starts with the full budget.
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(sum(tool_calls),0) FROM attempts WHERE run_id=$1
		AND attempt_no > COALESCE((SELECT max(attempt_no) FROM attempts WHERE run_id=$1 AND status='waiting'),0)`, l.runID).Scan(&used); err != nil {
		return nil, err
	}
	if used >= tc.Agent.Budgets.MaxToolCalls {
		return deny(fmt.Sprintf("tool-call budget of %d exhausted", tc.Agent.Budgets.MaxToolCalls), ErrBudget)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET tool_calls=tool_calls+1 WHERE id=$1`, attemptID); err != nil {
		return nil, err
	}
	var payload []byte
	if err := tx.QueryRowContext(ctx, `SELECT instrument,granularity,payload,taken_at FROM snapshots WHERE id=$1`, tc.Snapshot.ID).
		Scan(&tc.Snapshot.Instrument, &tc.Snapshot.Granularity, &payload, &tc.Snapshot.TakenAt); err != nil {
		return nil, err
	}
	tc.Snapshot.Payload = governed(payload, frozen)
	return &tc, nil
}

// FollowupMargin is the time a follow-up reserves for the resumed attempt to run.
const FollowupMargin = 60 * time.Second

// SetPendingWait stores a follow-up request made through the schedule_followup tool.
// The resumed attempt is validated and filled against this run's frozen snapshot,
// so the delay must end inside the agent's freshness budget, less FollowupMargin.
func (s *Store) SetPendingWait(ctx context.Context, attemptID, fence int64, seconds int, reason string) error {
	if seconds < 10 || seconds > 3600 {
		return fmt.Errorf("follow-up delay must be 10-3600 seconds, got %d", seconds)
	}
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error { return s.setPendingWaitTx(ctx, tx, attemptID, fence, seconds, reason) })
}

func (s *Store) setPendingWaitTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64, seconds int, reason string) error {
	now := txNow()
	l, err := lockAttempt(ctx, tx, now, attemptID, fence)
	if err != nil {
		return err
	}
	if err := l.current(); err != nil {
		return err
	}
	var agentID string
	var taken time.Time // stamped by Ingest from the same Go clock as now
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT r.agent_id, sn.taken_at, r.followups_used FROM runs r JOIN snapshots sn ON sn.id=r.snapshot_id WHERE r.id=$1`, l.runID).Scan(&agentID, &taken, &used); err != nil {
		return err
	}
	agent, err := scanAgent(tx.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id=$1`, agentID))
	if err != nil {
		return err
	}
	if used >= agent.Budgets.MaxFollowups {
		return fmt.Errorf("follow-up budget of %d exhausted; finish now with a final proposal", agent.Budgets.MaxFollowups)
	}
	budget := secs(agent.Budgets.FreshnessSeconds)
	limit := int((budget - now.Sub(taken) - FollowupMargin) / time.Second)
	if seconds > limit {
		return fmt.Errorf("follow-up delay of %d seconds is over the limit of %d seconds: the resumed attempt is judged against this run's snapshot, which must be under %d seconds old, and %d seconds are reserved for the resumed attempt; finish now or ask for a shorter delay",
			seconds, max(limit, 0), agent.Budgets.FreshnessSeconds, int(FollowupMargin/time.Second))
	}
	b, _ := json.Marshal(map[string]any{"seconds": seconds, "reason": reason})
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET pending_wait=$2 WHERE id=$1`, attemptID, string(b)); err != nil {
		return err
	}
	return nil
}

type CompleteInput struct {
	Proposal   *domain.Decision   `json:"proposal"`
	Usage      map[string]float64 `json:"usage"`
	StopReason string             `json:"stopReason"`
}

type CompleteOutcome struct {
	Status     string            `json:"status"` // succeeded | waiting_for_event
	Validation domain.Validation `json:"validation"`
	Duplicate  bool              `json:"duplicate,omitempty"`
}

func addUsage(existing []byte, add map[string]float64) []byte {
	m := map[string]float64{}
	_ = json.Unmarshal(existing, &m)
	for k, v := range add {
		m[k] += v
	}
	b, _ := json.Marshal(m)
	return b
}

// maxNotes is how many session notes a session keeps, newest last.
const maxNotes = 20

func (s *Store) touchSession(ctx context.Context, tx *sql.Tx, runID int64, note map[string]any) error {
	b, _ := json.Marshal(note)
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT notes FROM sessions WHERE id=(SELECT session_id FROM runs WHERE id=$1)`, runID).Scan(&raw); err != nil {
		return err
	}
	var notes []json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &notes); err != nil {
			return fmt.Errorf("session notes: %w", err)
		}
	}
	notes = append(notes, b)
	if len(notes) > maxNotes {
		notes = notes[len(notes)-maxNotes:]
	}
	nb, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE sessions SET notes=$2 WHERE id=(SELECT session_id FROM runs WHERE id=$1)`, runID, string(nb))
	return err
}

// Complete finishes an attempt. A cancelled run discards the proposal, a stale
// worker is rejected, and a repeat of an already-applied completion is a no-op.
func (s *Store) Complete(ctx context.Context, attemptID, fence int64, in CompleteInput) (*CompleteOutcome, error) {
	// a cancellation commits, then the caller gets ErrCancelled
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (*CompleteOutcome, error) {
		return s.completeTx(ctx, tx, attemptID, fence, in)
	}, ErrCancelled)
}

func (s *Store) completeTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64, in CompleteInput) (*CompleteOutcome, error) {
	now := txNow()
	l, err := lockAttempt(ctx, tx, now, attemptID, fence)
	if err != nil {
		return nil, err
	}
	if l.attemptStatus == "succeeded" || l.attemptStatus == "waiting" { // duplicate delivery of an applied completion
		var raw []byte
		_ = tx.QueryRowContext(ctx, `SELECT validation FROM runs WHERE id=$1`, l.runID).Scan(&raw)
		out := &CompleteOutcome{Status: map[string]string{"succeeded": "succeeded", "waiting": "waiting_for_event"}[l.attemptStatus], Duplicate: true}
		_ = json.Unmarshal(raw, &out.Validation)
		return out, nil
	}
	if err := l.current(); err != nil {
		return nil, err
	}
	if l.cancelRequested {
		if err := s.finishCancelled(ctx, tx, now, l.runID, attemptID, "cancelled while running; proposal discarded"); err != nil {
			return nil, err
		}
		return nil, ErrCancelled
	}

	var agent Agent
	var agentID string
	var payload []byte
	var taken time.Time // stamped by Ingest from the same Go clock as now
	var runUsage []byte
	var snapInstrument, snapGran, snapSource string
	var followups int
	if err := tx.QueryRowContext(ctx, `SELECT r.agent_id, sn.payload, sn.taken_at, sn.instrument, sn.granularity, sn.source, r.usage, r.followups_used FROM runs r JOIN snapshots sn ON sn.id=r.snapshot_id WHERE r.id=$1`, l.runID).
		Scan(&agentID, &payload, &taken, &snapInstrument, &snapGran, &snapSource, &runUsage, &followups); err != nil {
		return nil, err
	}
	if agent, err = scanAgent(tx.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id=$1`, agentID)); err != nil {
		return nil, err
	}
	proposal := domain.Hold("fail-safe hold: agent returned no proposal")
	if in.Proposal != nil {
		proposal = *in.Proposal
	}
	var pm map[string]any
	_ = json.Unmarshal(payload, &pm)
	maxAge := secs(agent.Budgets.FreshnessSeconds)
	var val domain.Validation
	// Only the monitor writes wake snapshots. Engine events are stored verbatim,
	// so a "wake" key in any other source is plain payload data.
	var wake *domain.WakePosition
	if snapSource == "monitor" {
		wake = domain.WakeFromPayload(pm)
	}
	if wake != nil {
		// a tripwire wake has its own, narrower action set
		val = domain.ValidateWake(proposal, *wake, taken, now, maxAge)
	} else {
		val = domain.ValidateProposal(proposal, domain.FactsFromPayload(snapInstrument, pm, taken), now, maxAge)
	}
	if !val.Valid {
		// an invalid proposal can never stand: record it, but the outcome is a hold
		if err := s.emit(ctx, tx, l.runID, &attemptID, "proposal_rejected", map[string]any{"proposal": proposal, "validation": val}); err != nil {
			return nil, err
		}
	}
	propJSON, _ := json.Marshal(proposal)
	valJSON, _ := json.Marshal(val)
	usageJSON := addUsage(runUsage, in.Usage)
	attemptUsage, _ := json.Marshal(in.Usage)

	out := &CompleteOutcome{Validation: val}
	var wait struct {
		Seconds int    `json:"seconds"`
		Reason  string `json:"reason"`
	}
	hasWait := len(l.pendingWait) > 0 && json.Unmarshal(l.pendingWait, &wait) == nil && wait.Seconds > 0
	if hasWait && followups < agent.Budgets.MaxFollowups {
		out.Status = "waiting_for_event"
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET status='waiting', ended_at=$3, usage=$2 WHERE id=$1`, attemptID, string(attemptUsage), db.TS(now)); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='waiting_for_event', followups_used=followups_used+1, wait_reason=$2,
			wait_until=$3, proposal=$4, validation=$5, usage=$6, updated_at=$7 WHERE id=$1`,
			l.runID, wait.Reason, db.TS(now.Add(secs(wait.Seconds))), string(propJSON), string(valJSON), string(usageJSON), db.TS(now)); err != nil {
			return nil, err
		}
		if err := s.emit(ctx, tx, l.runID, &attemptID, "interim_proposal", map[string]any{"proposal": proposal, "validation": val}); err != nil {
			return nil, err
		}
		if err := s.emit(ctx, tx, l.runID, &attemptID, "waiting", map[string]any{"seconds": wait.Seconds, "reason": wait.Reason}); err != nil {
			return nil, err
		}
	} else {
		out.Status = "succeeded"
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET status='succeeded', ended_at=$3, usage=$2 WHERE id=$1`, attemptID, string(attemptUsage), db.TS(now)); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='succeeded', stop_reason=$2, wait_until=NULL, wait_reason=NULL, proposal=$3, validation=$4, usage=$5,
			updated_at=$6, finished_at=$6 WHERE id=$1`, l.runID, orDefault(in.StopReason, "completed"), string(propJSON), string(valJSON), string(usageJSON), db.TS(now)); err != nil {
			return nil, err
		}
		if err := s.emit(ctx, tx, l.runID, &attemptID, "proposal", map[string]any{"proposal": proposal, "validation": val}); err != nil {
			return nil, err
		}
		// a final, valid result moves the shadow book: a wake acts on its position, an engine entry opens one
		switch {
		case wake != nil:
			// a run may only act on its own agent's position
			var owned bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shadow_positions WHERE id=$1 AND agent_id=$2)`, wake.ID, agentID).Scan(&owned); err != nil {
				return nil, err
			}
			switch {
			case !owned:
			case val.Valid:
				if err := applyWakeTx(ctx, tx, l.runID, *wake, proposal, val.PriceUsed, now); err != nil {
					return nil, err
				}
			default:
				if err := addPositionEvent(ctx, tx, wake.ID, "wake_hold", map[string]any{"runId": l.runID, "tripwire": wake.Alert, "rejected": val.Reasons}); err != nil {
					return nil, err
				}
			}
		case val.Valid && proposal.Action == "open" && snapSource == "engine":
			// the entry was validated against the snapshot, so the position sits on the snapshot market even if the agent was re-scoped since.
			// It starts at the decision time, not the snapshot time: the agent may have read candles newer than the snapshot,
			// and the monitor must only judge bars that closed after the agent decided. The freshness limit bounds the price gap.
			agent.Instrument, agent.Granularity = snapInstrument, snapGran
			if err := openPositionTx(ctx, tx, l.runID, agent, proposal, val.PriceUsed, now); err != nil {
				return nil, err
			}
		}
	}
	if err := s.recompute(ctx, tx, l.runID); err != nil {
		return nil, err
	}
	if err := s.touchSession(ctx, tx, l.runID, map[string]any{"run": l.runID, "at": now.Format(time.RFC3339), "action": proposal.Action, "reasoning": proposal.Reasoning, "followup": wait.Reason}); err != nil {
		return nil, err
	}
	if err := s.emit(ctx, tx, l.runID, &attemptID, "status", map[string]any{"status": out.Status}); err != nil {
		return nil, err
	}
	return out, nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

func (s *Store) finishCancelled(ctx context.Context, tx *sql.Tx, now time.Time, runID, attemptID int64, reason string) error {
	if attemptID > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET status='cancelled', ended_at=$2 WHERE id=$1 AND status='running'`, attemptID, db.TS(now)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='cancelled', stop_reason=$2, wait_until=NULL, updated_at=$3, finished_at=$3 WHERE id=$1`, runID, reason, db.TS(now)); err != nil {
		return err
	}
	if err := s.recompute(ctx, tx, runID); err != nil {
		return err
	}
	return s.emit(ctx, tx, runID, nil, "status", map[string]any{"status": "cancelled", "reason": reason})
}

// Fail ends an attempt with an error. Retryable failures requeue with backoff
// until attempts are exhausted; the terminal outcome is always a recorded hold.
func (s *Store) Fail(ctx context.Context, attemptID, fence int64, msg string, retryable bool) (string, error) {
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (string, error) { return s.failTx(ctx, tx, attemptID, fence, msg, retryable) })
}

func (s *Store) failTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64, msg string, retryable bool) (string, error) {
	now := txNow()
	l, err := lockAttempt(ctx, tx, now, attemptID, fence)
	if err != nil {
		return "", err
	}
	if err := l.current(); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attempts SET status='failed', ended_at=$3, error=$2 WHERE id=$1`, attemptID, msg, db.TS(now)); err != nil {
		return "", err
	}
	if l.cancelRequested {
		if err := s.finishCancelled(ctx, tx, now, l.runID, 0, "cancelled; attempt failed: "+msg); err != nil {
			return "", err
		}
		return "cancelled", nil
	}
	status, err := s.requeueOrFail(ctx, tx, now, l.runID, attemptID, msg, retryable)
	if err != nil {
		return "", err
	}
	return status, nil
}

func (s *Store) requeueOrFail(ctx context.Context, tx *sql.Tx, now time.Time, runID, attemptID int64, msg string, retryable bool) (string, error) {
	var made, max int
	// follow-up wakes are not retries, so they do not count against max_attempts
	if err := tx.QueryRowContext(ctx, `SELECT attempts_made - followups_used, max_attempts FROM runs WHERE id=$1`, runID).Scan(&made, &max); err != nil {
		return "", err
	}
	if retryable && made < max {
		backoff := float64(int(2) << made) // 4s, 8s, 16s
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='queued', run_after=$2, updated_at=$3 WHERE id=$1`, runID, db.TS(now.Add(time.Duration(backoff)*time.Second)), db.TS(now)); err != nil {
			return "", err
		}
		return "queued", s.emit(ctx, tx, runID, &attemptID, "retry", map[string]any{"error": msg, "backoffSeconds": backoff})
	}
	hold := domain.Hold("fail-safe hold: " + msg)
	pj, _ := json.Marshal(hold)
	vj, _ := json.Marshal(domain.Validation{Valid: true, Reasons: []string{"fail-safe hold recorded; nothing to execute"}, Committed: false})
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='failed', stop_reason=$2, proposal=$3, validation=$4, updated_at=$5, finished_at=$5 WHERE id=$1`, runID, msg, string(pj), string(vj), db.TS(now)); err != nil {
		return "", err
	}
	if err := s.recompute(ctx, tx, runID); err != nil {
		return "", err
	}
	return "failed", s.emit(ctx, tx, runID, &attemptID, "status", map[string]any{"status": "failed", "reason": msg})
}

// AckCancel is the worker confirming it stopped after a cancel request.
func (s *Store) AckCancel(ctx context.Context, attemptID, fence int64) error {
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error { return s.ackCancelTx(ctx, tx, attemptID, fence) })
}

func (s *Store) ackCancelTx(ctx context.Context, tx *sql.Tx, attemptID, fence int64) error {
	now := txNow()
	l, err := lockAttempt(ctx, tx, now, attemptID, fence)
	if err != nil {
		return err
	}
	if l.attemptStatus != "running" {
		return nil // already resolved (lease reaper or duplicate ack)
	}
	if err := s.finishCancelled(ctx, tx, now, l.runID, attemptID, "cancelled by operator"); err != nil {
		return err
	}
	return nil
}

// Cancel stops a run. Runs that are not executing end immediately; a running
// attempt is told at its next heartbeat, tool call or completion.
func (s *Store) Cancel(ctx context.Context, runID int64) (string, error) {
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (string, error) { return s.cancelTx(ctx, tx, runID) })
}

func (s *Store) cancelTx(ctx context.Context, tx *sql.Tx, runID int64) (string, error) {
	now := txNow()
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM runs WHERE id=$1`, runID).Scan(&status); err != nil {
		return "", ErrNotFound
	}
	switch status {
	case "queued", "waiting_for_event", "awaiting_approval":
		if err := s.finishCancelled(ctx, tx, now, runID, 0, "cancelled by operator"); err != nil {
			return "", err
		}
		return "cancelled", nil
	case "running":
		if _, err := tx.ExecContext(ctx, `UPDATE runs SET cancel_requested=true, updated_at=$2 WHERE id=$1`, runID, db.TS(now)); err != nil {
			return "", err
		}
		if err := s.emit(ctx, tx, runID, nil, "cancel_requested", map[string]any{}); err != nil {
			return "", err
		}
		return "cancel_requested", nil
	}
	return status, ErrTerminal
}

type ReapResult struct{ Expired, Woken, Aged int }

// Reap resolves expired leases, wakes due follow-ups and expires runs that
// waited in the queue past their deadline.
func (s *Store) Reap(ctx context.Context) (ReapResult, error) {
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (ReapResult, error) { return s.reapTx(ctx, tx) })
}

func (s *Store) reapTx(ctx context.Context, tx *sql.Tx) (ReapResult, error) {
	var r ReapResult
	now := txNow()
	rows, err := tx.QueryContext(ctx, `SELECT a.id, a.run_id FROM attempts a WHERE a.status='running' AND a.lease_expires_at < $1`, db.TS(now))
	if err != nil {
		return r, err
	}
	type pair struct{ attempt, run int64 }
	var dead []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.attempt, &p.run); err != nil {
			rows.Close()
			return r, err
		}
		dead = append(dead, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return r, err
	}
	for _, p := range dead {
		var cancel bool
		if err := tx.QueryRowContext(ctx, `SELECT cancel_requested FROM runs WHERE id=$1`, p.run).Scan(&cancel); err != nil {
			return r, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE attempts SET status='expired', ended_at=$2, error='lease expired' WHERE id=$1`, p.attempt, db.TS(now)); err != nil {
			return r, err
		}
		if cancel {
			if err := s.finishCancelled(ctx, tx, now, p.run, 0, "cancelled; worker lease expired"); err != nil {
				return r, err
			}
		} else if _, err := s.requeueOrFail(ctx, tx, now, p.run, p.attempt, "worker lease expired", true); err != nil {
			return r, err
		}
		r.Expired++
	}
	woke, err := tx.QueryContext(ctx, `UPDATE runs SET status='queued', run_after=$1, wait_until=NULL, updated_at=$1
		WHERE status='waiting_for_event' AND wait_until <= $1 RETURNING id, COALESCE(wait_reason,'')`, db.TS(now))
	if err != nil {
		return r, err
	}
	type w struct {
		id     int64
		reason string
	}
	var ws []w
	for woke.Next() {
		var x w
		if err := woke.Scan(&x.id, &x.reason); err != nil {
			woke.Close()
			return r, err
		}
		ws = append(ws, x)
	}
	woke.Close()
	if err := woke.Err(); err != nil {
		return r, err
	}
	for _, x := range ws {
		if err := s.emit(ctx, tx, x.id, nil, "woken", map[string]any{"reason": x.reason}); err != nil {
			return r, err
		}
		r.Woken++
	}
	aged, err := tx.QueryContext(ctx, `SELECT r.id, r.run_after, a.budgets FROM runs r JOIN agents a ON a.id=r.agent_id WHERE r.status='queued'`)
	if err != nil {
		return r, err
	}
	var old []int64
	for aged.Next() {
		var id int64
		var after time.Time
		var budgets []byte
		if err := aged.Scan(&id, &after, &budgets); err != nil {
			aged.Close()
			return r, err
		}
		var b Budgets
		_ = json.Unmarshal(budgets, &b)
		if queueExpired(after, b, now) {
			old = append(old, id)
		}
	}
	aged.Close()
	if err := aged.Err(); err != nil {
		return r, err
	}
	for _, id := range old {
		if err := s.expireQueued(ctx, tx, id, now); err != nil {
			return r, err
		}
		r.Aged++
	}
	return r, nil
}

func queueExpired(after time.Time, b Budgets, now time.Time) bool {
	return after.Add(secs(b.WithDefaults().DeadlineSeconds)).Before(now)
}

func (s *Store) expireQueued(ctx context.Context, tx *sql.Tx, id int64, now time.Time) error {
	hold := domain.Hold("fail-safe hold: expired in the queue before any worker claimed it")
	pj, _ := json.Marshal(hold)
	vj, _ := json.Marshal(domain.Validation{Valid: true, Reasons: []string{"expired before execution; nothing to execute"}})
	if _, err := tx.ExecContext(ctx, `UPDATE runs SET status='expired', stop_reason='expired in queue', proposal=$2, validation=$3, updated_at=$4, finished_at=$4 WHERE id=$1`, id, string(pj), string(vj), db.TS(now)); err != nil {
		return err
	}
	if err := s.recompute(ctx, tx, id); err != nil {
		return err
	}
	return s.emit(ctx, tx, id, nil, "status", map[string]any{"status": "expired", "reason": "expired in queue"})
}
