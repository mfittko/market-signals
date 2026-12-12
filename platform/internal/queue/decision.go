package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

// RecordDecision freezes a prepared engine snapshot and journals the paper
// proposal with its runs. A replay must match both parts of the decision.
func (s *Store) RecordDecision(ctx context.Context, key string, snapshot json.RawMessage, proposal domain.Decision) (IngestResult, error) {
	if err := checkSnapshotSize(snapshot); err != nil {
		return IngestResult{}, err
	}
	var m map[string]any
	if err := json.Unmarshal(snapshot, &m); err != nil {
		return IngestResult{}, err
	}
	in := IngestInput{IdemKey: key, Source: "engine", Payload: snapshot}
	in.Instrument, _ = m["instrument"].(string)
	in.Granularity, _ = m["granularity"].(string)
	in.Event, _ = m["event"].(string)
	if err := in.prepare(); err != nil {
		return IngestResult{}, err
	}
	status := "missing"
	if m["indicators"] != nil && (m["indicatorsSource"] == nil || m["indicatorsSource"] == "store") {
		status = "complete"
	}
	if m["late"] == true {
		return IngestResult{}, errors.New("late engine events cannot enqueue decision runs")
	}
	if in.Event == "" || m["envelopeVersion"] != float64(1) || m["contextStatus"] != status {
		return IngestResult{}, errors.New("invalid version 1 engine snapshot")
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
		if len(res.Runs) == 0 {
			return IngestResult{}, errors.New("decision requires a matching run")
		}
		if err := ledger.JournalDecision(ctx, tx, key, res.SnapshotID, proposal, res.NewSnap); err != nil {
			return IngestResult{}, err
		}
		return res, nil
	})
}
