package queue

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const paperTime = marketdata.EngineTime

// time.Parse also accepts out-of-range offsets and silently truncates sub-nanoseconds.
var barTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9}0*)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

// PreparePaperDecision derives identity from the bar before freezing the model input.
func PreparePaperDecision(snapshot json.RawMessage) (IngestInput, error) {
	return prepareDecision("", snapshot)
}

func prepareDecision(key string, snapshot json.RawMessage) (IngestInput, error) {
	if err := checkSnapshotSize(snapshot); err != nil {
		return IngestInput{}, err
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(snapshot))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return IngestInput{}, err
	}
	if len(bytes.Trim(snapshot[dec.InputOffset():], " \t\r\n")) != 0 {
		return IngestInput{}, errors.New("unexpected data after engine snapshot")
	}
	in := IngestInput{IdemKey: key, Source: "engine", Payload: snapshot}
	in.Instrument, _ = m["instrument"].(string)
	in.Granularity, _ = m["granularity"].(string)
	in.Event, _ = m["event"].(string)
	if key == "" {
		if strings.TrimSpace(in.Instrument) != in.Instrument {
			return IngestInput{}, errors.New("padded instrument")
		}
		if _, err := domain.GranularityDuration(in.Granularity); err != nil {
			return IngestInput{}, err
		}
		raw, _ := m["asOf"].(string)
		at, err := time.Parse(time.RFC3339Nano, raw)
		at = at.UTC()
		if err != nil || !barTime.MatchString(raw) || at.IsZero() || at.Year() < 0 || at.Year() > 9999 {
			return IngestInput{}, errors.New("invalid paper bar asOf")
		}
		m["asOf"] = at.Format(paperTime)
		in.IdemKey = PaperDecisionKey(in.Instrument, in.Granularity, at)
	}
	if err := in.prepare(); err != nil {
		return IngestInput{}, err
	}
	in.NoRuns = settings.NoSignals(in.Instrument) // an older store can hold an agent of it, which must not run
	if _, reserved := m["strategy"]; reserved {
		return IngestInput{}, errors.New("strategy is reserved for the claimed run")
	}
	if m["wake"] != nil {
		return IngestInput{}, errors.New("wake is reserved for monitor runs")
	}
	if m["late"] == true {
		return IngestInput{}, errors.New("late engine events cannot enqueue decision runs")
	}
	if in.Event == "" || m["envelopeVersion"] != json.Number("1") || m["contextStatus"] != domain.ContextStatus(m, true) {
		return IngestInput{}, errors.New("invalid version 1 engine snapshot")
	}
	// SQLite reads the first duplicate key, Go the last. Freeze only the values we validated.
	payload, err := domain.EncodeSnapshot(m)
	if err != nil {
		return IngestInput{}, err
	}
	if err := checkSnapshotSize(payload); err != nil {
		return IngestInput{}, err
	}
	// Check the worker's float64 decode without rounding the stored numbers or digest.
	if err := json.Unmarshal(payload, new(map[string]any)); err != nil {
		return IngestInput{}, err
	}
	in.Payload = payload
	// EncodeSnapshot sorted the keys. A second decode in Digest would round large integers.
	in.Digest = digestBytes(payload)
	return in, nil
}

// PaperDecisionKey identifies a frozen input before a scheduler retry captures it again.
func PaperDecisionKey(instrument, granularity string, at time.Time) string {
	return "paper:" + instrument + ":" + granularity + ":" + at.UTC().Format(paperTime)
}

// LookupDecision returns a zero result only on a miss. A snapshot alone cannot prove a decision.
func (s *Store) LookupDecision(ctx context.Context, in IngestInput) (IngestResult, error) {
	var res IngestResult
	var digest string
	var linked bool
	err := s.DB.QueryRowContext(ctx, `SELECT s.id, s.digest, EXISTS (
		SELECT 1 FROM ledger_journal j WHERE j.action='decision' AND j.idempotency_key=s.idem_key
		AND j.context->>'snapshotId'=s.id) FROM snapshots s WHERE s.idem_key=$1`, in.IdemKey).Scan(&res.SnapshotID, &digest, &linked)
	if errors.Is(err, sql.ErrNoRows) {
		// Check each worker's payload before inference. Ingest rechecks in the
		// transaction because targets or strategies can change during the call.
		_, err = ingestTargets(ctx, s.DB, in)
		return IngestResult{}, err
	}
	if err != nil {
		return IngestResult{}, err
	}
	if !linked || digest != in.Digest {
		return IngestResult{}, ErrDigestConflict
	}
	return originalRuns(ctx, s.DB, res, "")
}

// RecordDecision records a valid paper proposal supplied directly by the caller.
func (s *Store) RecordDecision(ctx context.Context, key string, snapshot json.RawMessage, proposal domain.Decision) (IngestResult, error) {
	return s.RecordDecisionOutcome(ctx, key, snapshot, proposal, ledger.DecisionSuccessful)
}

// RecordDecisionOutcome freezes the engine snapshot and journals the proposal
// and its runtime outcome. Each enabled agent of the combo gets one run; a
// decision without such an agent has none, since agent runs are opt-in.
// Replays must match the original.
func (s *Store) RecordDecisionOutcome(ctx context.Context, key string, snapshot json.RawMessage, proposal domain.Decision, outcome ledger.DecisionOutcome) (IngestResult, error) {
	if key == "" {
		return IngestResult{}, errors.New("decision key is required")
	}
	in, err := prepareDecision(key, snapshot)
	if err != nil {
		return IngestResult{}, err
	}
	switch proposal.Action {
	case "open", "close", "hold":
		if err := proposal.CheckShape(); err != nil {
			return IngestResult{}, err
		}
	default:
		return IngestResult{}, errors.New("expected an open, close or hold decision")
	}
	return inWrite(ctx, s.DB, func(tx *sql.Tx) (IngestResult, error) {
		res, err := s.ingestTx(ctx, tx, in)
		if err != nil {
			return IngestResult{}, err
		}
		var blocked *domain.Decision
		if proposal.Action == "open" {
			reason, err := paperGate(ctx, tx, in, res.NewSnap)
			if err != nil {
				return IngestResult{}, err
			}
			if reason != "" {
				original := proposal
				blocked, proposal = &original, domain.Hold(reason)
			}
		}
		if err := ledger.JournalDecision(ctx, tx, key, res.SnapshotID, proposal, blocked, outcome, res.NewSnap); err != nil {
			return IngestResult{}, err
		}
		return res, nil
	})
}

func paperGate(ctx context.Context, tx *sql.Tx, in IngestInput, fresh bool) (string, error) {
	if !fresh {
		// Reuse the frozen verdict. JournalDecision still compares the exact original open.
		var reason string
		err := tx.QueryRowContext(ctx, `SELECT coalesce(max(reason),'') FROM ledger_journal
			WHERE action='decision' AND idempotency_key=? AND context->'blockedOpen' IS NOT NULL`, in.IdemKey).Scan(&reason)
		return reason, err
	}
	// Match the exact key PreparePaperDecision validated, even with other case variants present.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(in.Payload, &fields); err != nil {
		return "", err
	}
	var at time.Time
	if err := json.Unmarshal(fields["asOf"], &at); err != nil || at.IsZero() {
		return "", nil // legacy direct decisions may lack a bar and cannot be booked
	}
	snap, err := settings.Load(ctx, tx)
	if err != nil {
		return "", err
	}
	cs, err := marketdata.Through(ctx, tx, in.Instrument, in.Granularity, at, marketdata.SignalWindow)
	if err != nil {
		return "", err
	}
	return marketdata.NoTradeReason(snap.Values, in.Instrument, in.Granularity, at, cs), nil
}
