package queue

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// PaperTerms supplies the entry terms, the sizing caps and the resolved drawdown limit for an offline cycle.
// A zero cap means no cap.
type PaperTerms struct {
	Spread, Commission, Leverage float64
	KillSwitchDrawdownPct        float64
	RiskPct, AllocationPct       float64
	MaxPositions                 int
}

// ResolvePaperTerms resolves the terms of the Node bot for one combo: botConfig in scripts/portfolio.mjs
// (leverage min(bot.leverage[instrument] or 10, 20), commission 0, bot.riskPct or 1, bot.maxPositions or 3),
// the per-combo riskPct, allocationPct and killSwitchDrawdownPct of b over the bot block, and the
// instrument spread of the spreads file (config/spreads.json). The file must exist and hold a JSON object,
// else it returns an error. Only the instrument key may be absent or not a number >= 0, which gives spread 0.
// A fund or a stock has the leverage 1 by default, and without a spread above 0 in the file it gets alpacaSpread at price,
// the close of the decision bar. Its largest trade is the smaller of 10 times riskPct and 100 divided by maxPositions, in
// percent of the account. RiskPct caps the margin, so it is this value divided by the leverage: an own leverage changes the
// locked money and not the size.
func ResolvePaperTerms(values map[string]any, b strategy.BotFor, instrument string, price float64, spreadsPath string) (PaperTerms, error) {
	raw, err := os.ReadFile(spreadsPath)
	if err != nil {
		return PaperTerms{}, err
	}
	var spreads map[string]any
	if err := json.Unmarshal(raw, &spreads); err != nil {
		return PaperTerms{}, fmt.Errorf("%s: %w", spreadsPath, err)
	} else if spreads == nil {
		return PaperTerms{}, fmt.Errorf("%s: want a JSON object", spreadsPath)
	}
	bot, _ := values["bot"].(map[string]any)
	leverage, _ := bot["leverage"].(map[string]any)
	alpaca, unset := settings.NoSignals(instrument), 10.0
	if alpaca {
		unset = 1
	}
	t := PaperTerms{
		Leverage:              math.Min(PositiveOr(leverage[instrument], unset), 20),
		RiskPct:               PositiveOr(bot["riskPct"], 1),
		MaxPositions:          int(PositiveOr(bot["maxPositions"], 3)),
		KillSwitchDrawdownPct: PositiveOr(bot["killSwitchDrawdownPct"], 20),
	}
	if s, ok := spreads[instrument].(float64); ok && s >= 0 {
		t.Spread = s
	}
	if b.RiskPct != nil {
		t.RiskPct = *b.RiskPct
	}
	if b.AllocationPct != nil {
		t.AllocationPct = *b.AllocationPct
	}
	if b.KillSwitchDrawdownPct != nil {
		t.KillSwitchDrawdownPct = *b.KillSwitchDrawdownPct
	}
	if alpaca {
		if t.Spread == 0 {
			t.Spread = alpacaSpread(instrument, price)
		}
		t.RiskPct = math.Min(10*t.RiskPct, 100/float64(t.MaxPositions)) / t.Leverage
	}
	return t, nil
}

// alpacaSpread is the assumed cost of a trade in dollars per share of a fund or a stock: a share of its price, at least one
// cent. The console shows the same numbers.
func alpacaSpread(instrument string, price float64) float64 {
	share := 0.001
	switch instrument {
	case "ALP/SPY", "ALP/QQQ", "ALP/GLD", "ALP/USO":
		share = 0.0003
	}
	return math.Max(0.01, share*price)
}

// PositiveOr reads v as the engine reads Number.isFinite(v) && v > 0, else it returns def.
func PositiveOr(v any, def float64) float64 {
	if n, ok := v.(float64); ok && n > 0 && !math.IsInf(n, 1) {
		return n
	}
	return def
}

// BookPaperDecision applies one frozen decision. The single offline writer supplies
// completed candles through asOf (the bar start) and finishes any interrupted cycle
// with identical terms before advancing. It settles the bar with SettlePaperBar, which
// a caller may already have run, and books nothing on a halted account. Each ledger
// operation commits separately.
// An open the ledger refuses, also because its pair is not watched any more, and a close
// of a position outside the combo book nothing and journal one skip with the reason, once per bar.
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
	var skip string
	switch d.Action {
	case "open":
		entry = ledger.OpenInput{
			Instrument: instrument, Granularity: &granularity, Price: price,
			Side: d.Side, Notional: d.Notional, Stop: d.Stop, Target: d.Target,
			Leverage: terms.Leverage, Spread: terms.Spread, Commission: terms.Commission,
			RiskPct: terms.RiskPct, AllocationPct: terms.AllocationPct, MaxPositions: terms.MaxPositions,
			// The operator can stop watching the pair during the model call, and no later step would judge the stop.
			WatchedPair: settings.NormPair(instrument + "|" + granularity),
		}
		// Invalid terms stop before any ledger write; a misplaced stop or target is the decision's refusal.
		if err := entry.Validate(at); errors.Is(err, ledger.ErrSide) {
			skip = strings.TrimPrefix(err.Error(), ledger.ErrSide.Error()+": ")
		} else if err != nil {
			return err
		}
	case "close":
		var id int64
		err := s.DB.QueryRowContext(ctx, `SELECT id FROM ledger_positions
			WHERE id=? AND instrument=? AND granularity=? AND entry_time<?`,
			d.PositionID, instrument, granularity, db.TS(at)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			skip = fmt.Sprintf("close target %d is no position of the combo", d.PositionID)
		} else if err != nil {
			return err
		}
	}

	halted, err := s.SettlePaperBar(ctx, instrument, granularity, asOf, terms)
	if err != nil || halted {
		return err
	}
	switch {
	case skip != "":
		err = ledger.Skip(ctx, s.DB, key+":skip", skip, at)
	case d.Action == "open":
		if _, err = ledger.Open(ctx, s.DB, key+":open", entry, at); errors.Is(err, ledger.ErrRefused) {
			return nil // The ledger journaled the reason.
		}
	case d.Action == "close":
		err = ledger.Close(ctx, s.DB, key+":close", d.PositionID, price, "decision", at)
		if errors.Is(err, ledger.ErrClosed) {
			return nil // Replay or margin liquidation took precedence.
		}
	}
	return err
}

// SettlePaperBar replays the open positions of the combo through the stored bar asOf, then marks the combo at the
// bar's close with the drawdown kill switch and the bot loss limit of terms. It uses the keys of BookPaperDecision, so a
// settled bar is never replayed or marked again, and it returns the account halt at that bar, also on a rerun.
func (s *Store) SettlePaperBar(ctx context.Context, instrument, granularity string, asOf time.Time, terms PaperTerms) (bool, error) {
	length, err := domain.GranularityDuration(granularity)
	if err != nil {
		return false, err
	}
	var bar time.Time
	var price float64
	err = s.DB.QueryRowContext(ctx, `SELECT time, close FROM candles WHERE instrument=? AND granularity=? AND time=?`,
		instrument, granularity, db.TS(asOf)).Scan(&bar, &price)
	if err == nil && !bar.Equal(asOf) {
		err = sql.ErrNoRows // the store keeps microseconds
	}
	if err != nil {
		return false, fmt.Errorf("missing paper bar: %w", err)
	}
	key := PaperDecisionKey(instrument, granularity, asOf)
	// A committed mark proves replay finished. Never enumerate positions opened
	// by this or a later cycle on a retry.
	markKey := key + ":mark"
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM ledger_positions
		WHERE instrument=? AND granularity=? AND closed_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM ledger_requests WHERE idempotency_key=? AND op='mark')
		ORDER BY id`, instrument, granularity, markKey)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, id := range ids {
		if _, err := ledger.Replay(ctx, s.DB, fmt.Sprintf("%s:replay:%d", key, id), id, asOf); err != nil && !errors.Is(err, ledger.ErrClosed) { // closed after the list was read
			return false, err
		}
	}
	return ledger.MarkCombo(ctx, s.DB, markKey, instrument, granularity, price, terms.KillSwitchDrawdownPct, terms.MaxPositions, asOf, asOf.UTC().Add(length))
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
