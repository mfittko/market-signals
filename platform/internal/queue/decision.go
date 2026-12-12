package queue

import (
	"bytes"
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
	dec := json.NewDecoder(bytes.NewReader(snapshot))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return IngestResult{}, err
	}
	if len(bytes.Trim(snapshot[dec.InputOffset():], " \t\r\n")) != 0 {
		return IngestResult{}, errors.New("unexpected data after engine snapshot")
	}
	in := IngestInput{IdemKey: key, Source: "engine", Payload: snapshot}
	in.Instrument, _ = m["instrument"].(string)
	in.Granularity, _ = m["granularity"].(string)
	in.Event, _ = m["event"].(string)
	if err := in.prepare(); err != nil {
		return IngestResult{}, err
	}
	if _, reserved := m["strategy"]; reserved {
		return IngestResult{}, errors.New("strategy is reserved for the claimed run")
	}
	if m["wake"] != nil {
		return IngestResult{}, errors.New("wake is reserved for monitor runs")
	}
	if m["late"] == true {
		return IngestResult{}, errors.New("late engine events cannot enqueue decision runs")
	}
	if in.Event == "" || m["envelopeVersion"] != json.Number("1") || m["contextStatus"] != domain.ContextStatus(m, true) {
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
	// SQLite reads the first duplicate key, Go the last. Freeze only the values we validated.
	payload, err := domain.EncodeSnapshot(m)
	if err != nil {
		return IngestResult{}, err
	}
	if err := checkSnapshotSize(payload); err != nil {
		return IngestResult{}, err
	}
	// Check the worker's float64 decode without rounding the stored numbers or digest.
	if err := json.Unmarshal(payload, new(map[string]any)); err != nil {
		return IngestResult{}, err
	}
	in.Payload = payload
	// EncodeSnapshot sorted the keys. A second decode in Digest would round large integers.
	in.Digest = digestBytes(payload)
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
