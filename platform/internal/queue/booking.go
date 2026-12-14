package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

// PaperTerms supplies synthetic entry terms and the resolved drawdown limit for an offline cycle.
type PaperTerms struct {
	Spread, Commission, Leverage float64
	KillSwitchDrawdownPct        float64
}

// BookPaperDecision applies one frozen decision. The single offline writer supplies
// completed candles through asOf (the bar start) and finishes any interrupted cycle
// with identical terms before advancing. Each ledger operation commits separately.
func (s *Store) BookPaperDecision(ctx context.Context, instrument, granularity string, asOf time.Time, terms PaperTerms) error {
	length, err := domain.GranularityDuration(granularity)
	if err != nil {
		return err
	}
	at := asOf.UTC().Add(length)
	key := PaperDecisionKey(instrument, granularity, asOf)
	d, price, err := s.bookingDecision(ctx, key, instrument, granularity, asOf)
	if err != nil {
		return err
	}
	var entry ledger.OpenInput
	switch d.Action {
	case "open":
		entry = ledger.OpenInput{
			Instrument: instrument, Granularity: &granularity, Price: price,
			Side: d.Side, Notional: d.Notional, Stop: d.Stop, Target: d.Target,
			Leverage: terms.Leverage, Spread: terms.Spread, Commission: terms.Commission,
		}
		if err := entry.Validate(at); err != nil {
			return err
		}
	case "close":
		var id int64
		if err := s.DB.QueryRowContext(ctx, `SELECT id FROM ledger_positions
			WHERE id=? AND instrument=? AND granularity=? AND entry_time<?`,
			d.PositionID, instrument, granularity, db.TS(at)).Scan(&id); err != nil {
			return fmt.Errorf("invalid paper close target: %w", err)
		}
	}

	// A committed mark proves replay finished. Never enumerate positions opened
	// by this or a later cycle on a retry.
	markKey := key + ":mark"
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM ledger_positions
		WHERE instrument=? AND granularity=? AND closed_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM ledger_requests WHERE idempotency_key=? AND op='mark')
		ORDER BY id`, instrument, granularity, markKey)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := ledger.Replay(ctx, s.DB, fmt.Sprintf("%s:replay:%d", key, id), id, asOf); err != nil {
			return err
		}
	}
	halted, err := ledger.MarkCombo(ctx, s.DB, markKey, instrument, granularity, price, terms.KillSwitchDrawdownPct, asOf, at)
	if err != nil || halted {
		return err
	}
	switch d.Action {
	case "open":
		_, err = ledger.Open(ctx, s.DB, key+":open", entry, at)
	case "close":
		err = ledger.Close(ctx, s.DB, key+":close", d.PositionID, price, "decision", at)
		if errors.Is(err, ledger.ErrClosed) {
			return nil // Replay or margin liquidation took precedence.
		}
	}
	return err
}

func (s *Store) bookingDecision(ctx context.Context, key, instrument, granularity string, asOf time.Time) (domain.Decision, float64, error) {
	var raw, journal []byte
	var event, reason string
	var price float64
	var candleTime time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT s.payload, s.event, j.context, coalesce(j.reason,''), c.close, c.time
		FROM snapshots s JOIN ledger_journal j ON j.idempotency_key=s.idem_key AND j.action='decision'
		JOIN candles c ON c.instrument=s.instrument AND c.granularity=s.granularity AND c.time=?
		WHERE s.idem_key=? AND s.source='engine' AND s.instrument=? AND s.granularity=?
		AND (SELECT count(*) FROM ledger_journal WHERE action='decision' AND idempotency_key=s.idem_key)=1
		AND s.payload->>'close'=c.close AND json_type(s.payload,'$.close') IN ('integer','real') AND c.close>0`,
		db.TS(asOf), key, instrument, granularity).Scan(&raw, &event, &journal, &reason, &price, &candleTime)
	if err != nil {
		return domain.Decision{}, 0, fmt.Errorf("missing or ambiguous paper decision: %w", err)
	}
	in, err := PreparePaperDecision(raw)
	if err != nil || !candleTime.Equal(asOf) || in.IdemKey != key || in.Event != event || !bytes.Equal(raw, in.Payload) {
		return domain.Decision{}, 0, ErrDigestConflict
	}
	res, err := s.LookupDecision(ctx, in)
	if err != nil {
		return domain.Decision{}, 0, err
	}
	var detail struct {
		Proposal domain.Decision        `json:"proposal"`
		Blocked  *domain.Decision       `json:"blockedOpen"`
		Outcome  ledger.DecisionOutcome `json:"outcome"`
	}
	if err := json.Unmarshal(journal, &detail); err != nil {
		return domain.Decision{}, 0, err
	}
	d := detail.Proposal
	// Rebuild with the linked snapshot ID so byte equality also verifies the link.
	canonical, err := ledger.DecisionDetail(res.SnapshotID, d, detail.Blocked, detail.Outcome)
	if err != nil {
		return domain.Decision{}, 0, ErrDigestConflict
	}
	want, err := json.Marshal(canonical)
	if err != nil || !bytes.Equal(want, journal) || reason != d.Reasoning ||
		(d.Action != "open" && d.Action != "close" && d.Action != "hold") {
		return domain.Decision{}, 0, ErrDigestConflict
	}
	return d, price, d.CheckShape()
}
