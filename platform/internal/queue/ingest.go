package queue

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// IngestInput is one immutable decision-point snapshot to fan out to agents.
type IngestInput struct {
	IdemKey     string
	Instrument  string
	Granularity string
	Event       string
	Source      string // engine | operator | monitor | demo
	Trigger     string // free-form: flip, impulse, review, operator, demo
	Payload     json.RawMessage
	AgentID     string // optional: restrict to one agent
	// NoRuns stores the snapshot and enqueues no run, AgentID included. A replayed key still returns the first runs.
	NoRuns bool
	// Digest, when set, is stored instead of Digest(Payload). The engine route hashes the producer payload before enrichment.
	Digest string
}

type RunRef struct {
	RunID   int64  `json:"runId"`
	AgentID string `json:"agentId"`
	Created bool   `json:"created"`
}

type IngestResult struct {
	SnapshotID int64    `json:"snapshotId"`
	NewSnap    bool     `json:"newSnapshot"`
	Runs       []RunRef `json:"runs"`
}

// Digest is the SHA-256 of the canonical JSON form of payload, or of the raw bytes when they are not JSON.
func Digest(payload json.RawMessage) string {
	var v any
	if json.Unmarshal(payload, &v) == nil {
		if b, err := json.Marshal(v); err == nil { // map keys are sorted: canonical
			payload = b
		}
	}
	return digestBytes(payload)
}

func digestBytes(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (s *Store) emit(ctx context.Context, tx *sql.Tx, runID int64, attemptID *int64, kind string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO run_events (run_id, attempt_id, kind, payload) VALUES ($1,$2,$3,$4)`, runID, attemptID, kind, string(b))
	return err
}

// Ingest stores the snapshot and enqueues one run per matching enabled agent (or the one agent an operator names) in
// a single transaction, so an accepted event can never exist without its runs.
// The same idempotency key returns the original snapshot and runs and enqueues nothing new,
// even for an agent that starts matching after the first delivery.
func (s *Store) Ingest(ctx context.Context, in IngestInput) (IngestResult, error) {
	if checkErr := in.check(); checkErr != nil {
		// Receiver enrichment can grow on retry. Only the original snapshot needs to fit.
		if errors.Is(checkErr, ErrSnapshotTooLarge) && in.Source == "engine" && in.Digest != "" {
			res, err := replayIngest(ctx, s.DB, in)
			if !errors.Is(err, sql.ErrNoRows) {
				return res, err
			}
		}
		return IngestResult{}, checkErr
	}
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (IngestResult, error) { return s.ingestTx(ctx, tx, in) })
}

// IngestTx is Ingest in the transaction of the caller. It refuses each snapshot over the limit, also a known one of the engine.
func (s *Store) IngestTx(ctx context.Context, tx *sql.Tx, in IngestInput) (IngestResult, error) {
	if err := in.check(); err != nil {
		return IngestResult{}, err
	}
	return s.ingestTx(ctx, tx, in)
}

func (in *IngestInput) check() error {
	if err := in.prepare(); err != nil {
		return err
	}
	// Also for an agent of an older store and the bundled demo snapshot. Only a paper decision, which does not come this way,
	// can be about such an instrument.
	if settings.NoSignals(in.Instrument) {
		return settings.ErrNoSignals
	}
	return checkSnapshotSize(in.Payload)
}

func (in *IngestInput) prepare() error {
	if in.IdemKey == "" || in.Instrument == "" || in.Granularity == "" || len(in.Payload) == 0 {
		return errors.New("idemKey, instrument, granularity and payload are required")
	}
	if in.Trigger == "" {
		in.Trigger = in.Event
	}
	return nil
}

func checkSnapshotSize(payload json.RawMessage) error {
	if len(payload) > MaxSnapshotBytes {
		return fmt.Errorf("%w: %d bytes, the limit is %d", ErrSnapshotTooLarge, len(payload), MaxSnapshotBytes)
	}
	return nil
}

func (s *Store) ingestTx(ctx context.Context, tx *sql.Tx, in IngestInput) (IngestResult, error) {
	var res IngestResult
	// one clock for taken_at and run_after, so every later comparison uses the Go clock
	now := db.TS(txNow())
	if in.Digest == "" {
		in.Digest = Digest(in.Payload)
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO snapshots (idem_key,instrument,granularity,event,source,payload,digest,taken_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (idem_key) DO NOTHING RETURNING id`,
		in.IdemKey, in.Instrument, in.Granularity, in.Event, in.Source, string(in.Payload), in.Digest, now).Scan(&res.SnapshotID)
	switch {
	case err == nil:
		res.NewSnap = true
	case errors.Is(err, sql.ErrNoRows):
		return replayIngest(ctx, tx, in)
	default:
		return res, err
	}

	targets, err := ingestTargets(ctx, tx, in)
	if err != nil {
		return res, err
	}
	for _, t := range targets {
		var runID int64
		err := tx.QueryRowContext(ctx, `INSERT INTO runs (agent_id,session_id,snapshot_id,trigger,max_attempts,strategy,run_after)
			VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (agent_id,snapshot_id) DO NOTHING RETURNING id`,
			t.agent, t.session, res.SnapshotID, in.Trigger, t.budgets.MaxAttempts, jsonArg(t.strategy), now).Scan(&runID)
		ref := RunRef{AgentID: t.agent}
		switch {
		case err == nil:
			ref.Created, ref.RunID = true, runID
			if err := s.emit(ctx, tx, runID, nil, "queued", map[string]any{"trigger": in.Trigger, "snapshotId": res.SnapshotID, "source": in.Source}); err != nil {
				return res, err
			}
		case errors.Is(err, sql.ErrNoRows):
			if err := tx.QueryRowContext(ctx, `SELECT id FROM runs WHERE agent_id=$1 AND snapshot_id=$2`, t.agent, res.SnapshotID).Scan(&ref.RunID); err != nil {
				return res, err
			}
		default:
			return res, err
		}
		res.Runs = append(res.Runs, ref)
	}
	return res, nil
}

type ingestTarget struct {
	agent    string
	budgets  Budgets
	session  int64
	strategy []byte // nil when the engine's strategy governs
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ingestTargets(ctx context.Context, q rowQuerier, in IngestInput) ([]ingestTarget, error) {
	if in.NoRuns {
		return nil, nil
	}
	// Each run freezes its agent's console strategy now: the active, unarchived version of the assigned name.
	// Without such a version the engine's strategy governs, so an inactive draft never reaches a run.
	// The shared snapshot stays as the event delivered it, so one event can serve agents with different strategies.
	rows, err := q.QueryContext(ctx, `SELECT a.id, a.budgets, s.id, st.name, st.version, st.prompt FROM agents a JOIN sessions s ON s.agent_id=a.id
		LEFT JOIN strategies st ON st.name=a.strategy_name
			AND st.version=(SELECT max(version) FROM strategies WHERE name=a.strategy_name AND active AND NOT archived)
		WHERE (a.enabled OR $3<>'') AND a.instrument=$1 AND a.granularity=$2 AND ($3='' OR a.id=$3) ORDER BY a.id`,
		in.Instrument, in.Granularity, in.AgentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []ingestTarget
	for rows.Next() {
		var t ingestTarget
		var b []byte
		var name, prompt *string
		var version *int
		if err := rows.Scan(&t.agent, &b, &t.session, &name, &version, &prompt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(b, &t.budgets)
		t.budgets = t.budgets.WithDefaults()
		if name != nil {
			if t.strategy, err = domain.EncodeSnapshot(map[string]any{"name": *name, "version": *version, "prompt": *prompt}); err != nil {
				return nil, err
			}
		}
		// the cap counts exactly the payload the worker claims, so get_snapshot always returns whole JSON
		if n := len(governed(in.Payload, t.strategy)); n > MaxSnapshotBytes {
			return nil, fmt.Errorf("%w: %d bytes with the strategy of agent %s, the limit is %d", ErrSnapshotTooLarge, n, t.agent, MaxSnapshotBytes)
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}

func replayIngest(ctx context.Context, q rowQuerier, in IngestInput) (IngestResult, error) {
	var res IngestResult
	var stored string
	if err := q.QueryRowContext(ctx, `SELECT id, digest FROM snapshots WHERE idem_key=$1`, in.IdemKey).Scan(&res.SnapshotID, &stored); err != nil {
		return res, err
	}
	// An engine key names one producer payload. Monitor wakes can replay with a fresh price.
	if in.Source == "engine" && stored != in.Digest {
		return res, ErrDigestConflict
	}
	return originalRuns(ctx, q, res, in.AgentID)
}

func originalRuns(ctx context.Context, q rowQuerier, res IngestResult, agentID string) (IngestResult, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, agent_id FROM runs WHERE snapshot_id=$1 AND ($2='' OR agent_id=$2) ORDER BY agent_id`, res.SnapshotID, agentID)
	if err != nil {
		return res, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref RunRef
		if err := rows.Scan(&ref.RunID, &ref.AgentID); err != nil {
			return res, err
		}
		res.Runs = append(res.Runs, ref)
	}
	return res, rows.Err()
}

// SetLegacy records the engine's own decision for a snapshot and refreshes the
// shadow comparison on every run of that snapshot.
func (s *Store) SetLegacy(ctx context.Context, idemKey string, legacy json.RawMessage) (int, error) {
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (int, error) { return s.setLegacyTx(ctx, tx, idemKey, legacy) })
}

func (s *Store) setLegacyTx(ctx context.Context, tx *sql.Tx, idemKey string, legacy json.RawMessage) (int, error) {
	var snapID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM snapshots WHERE idem_key=$1`, idemKey).Scan(&snapID); err != nil {
		return 0, ErrNotFound
	}
	rows, err := tx.QueryContext(ctx, `UPDATE runs SET legacy_decision=$2, updated_at=$3 WHERE snapshot_id=$1 RETURNING id`, snapID, jsonArg(legacy), db.TS(txNow()))
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := s.recompute(ctx, tx, id); err != nil {
			return 0, err
		}
		if err := s.emit(ctx, tx, id, nil, "legacy_decision", json.RawMessage(legacy)); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// recompute derives comparison from proposal and legacy decision.
func (s *Store) recompute(ctx context.Context, tx *sql.Tx, runID int64) error {
	var proposal, validation, legacy []byte
	var source string
	if err := tx.QueryRowContext(ctx, `SELECT r.proposal, r.validation, r.legacy_decision, sn.source FROM runs r JOIN snapshots sn ON sn.id=r.snapshot_id WHERE r.id=$1`, runID).Scan(&proposal, &validation, &legacy, &source); err != nil {
		return err
	}
	cmp := "pending"
	switch {
	case proposal != nil && legacy != nil:
		cmp = compareJSON(proposal, validation, legacy)
	case proposal != nil && source != "engine":
		cmp = "no_legacy"
	}
	_, err := tx.ExecContext(ctx, `UPDATE runs SET comparison=$2 WHERE id=$1`, runID, cmp)
	return err
}

// compareJSON compares the effective outcome with the engine's decision. A
// rejected proposal never stands, so its effective outcome is a hold.
func compareJSON(proposal, validation, legacy []byte) string {
	var p struct {
		Action string `json:"action"`
		Side   string `json:"side"`
	}
	var v struct {
		Valid *bool `json:"valid"`
	}
	var l struct {
		Decision struct {
			Action string `json:"action"`
			Side   string `json:"side"`
		} `json:"decision"`
		Action string `json:"action"`
		Side   string `json:"side"`
	}
	if json.Unmarshal(proposal, &p) != nil || json.Unmarshal(legacy, &l) != nil {
		return "pending"
	}
	if validation != nil && json.Unmarshal(validation, &v) == nil && v.Valid != nil && !*v.Valid {
		p.Action, p.Side = "hold", ""
	}
	la, ls := l.Decision.Action, l.Decision.Side
	if la == "" { // bare decision object
		la, ls = l.Action, l.Side
	}
	if p.Action != la || (la == "open" && p.Side != ls) {
		return "differ"
	}
	return "agree"
}

var _ = fmt.Sprintf
