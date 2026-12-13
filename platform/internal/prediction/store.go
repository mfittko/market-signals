package prediction

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"golang.org/x/sync/singleflight"
)

var (
	ErrPair  = errors.New("instrument and supported granularity are required")
	ErrStore = errors.New("prediction store unavailable")
)

type Service struct {
	LoadCandles func(context.Context, string, string) ([]indicator.Candle, error)
	Transport   http.RoundTripper
	Now         func() time.Time
	inflight    singleflight.Group
}

// Current shares reuse requests across the console and tools on one server.
// Check opt-in for every caller, including callers joining an in-flight run.
func (s *Service) Current(ctx context.Context, d *sql.DB, instrument, gran string, reuse bool) (*Run, error) {
	if !domain.InstrumentShape.MatchString(instrument) || !domain.PredictionGranularity(gran) {
		return nil, ErrPair
	}
	cfg, err := settings.Load(ctx, d)
	if err != nil {
		return nil, ErrStore
	}
	key, _ := cfg.Values["TYPESAFE_API_KEY"].(string)
	q := Request{Key: key, Enabled: cfg.Values["predictionEnabled"], Instrument: instrument, Granularity: gran, Reuse: reuse}
	if !Active(key, q.Enabled) {
		return nil, ErrDisabled
	}
	q.Now = time.Now()
	if s.Now != nil {
		q.Now = s.Now()
	}
	if s.LoadCandles != nil {
		q.LoadCandles = func(ctx context.Context) ([]indicator.Candle, error) {
			return s.LoadCandles(ctx, instrument, gran)
		}
	}
	run := func() (*Run, error) {
		r, err := Predict(ctx, s.Transport, q)
		if err != nil {
			return nil, err
		}
		if !r.Reused && save(ctx, d, r) != nil {
			return nil, ErrStore
		}
		return r, nil
	}
	if !reuse {
		return run()
	}
	v, err, _ := s.inflight.Do(instrument+"|"+gran, func() (any, error) {
		latest, err := List(ctx, d, instrument, gran, 1, false, q.Now)
		if err != nil {
			return nil, ErrStore
		}
		if len(latest) > 0 {
			q.Latest = &latest[0]
		}
		return run()
	})
	if err != nil {
		return nil, err
	}
	return v.(*Run), nil
}

func save(ctx context.Context, d *sql.DB, r *Run) error {
	probs, err := json.Marshal(r.Probabilities)
	if err != nil {
		return err
	}
	state, _ := json.Marshal(r.State) // map[string]string
	return d.QueryRowContext(ctx, `INSERT INTO predictions (instrument,granularity,candle_time,forming,price,horizon_bars,
		asked_at,provider,model,action,probabilities,confidence,quality,trend_confirmed,latency_ms,state)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id`,
		r.Instrument, r.Granularity, r.CandleTime, r.Forming, r.Price, r.HorizonBars, r.AskedAt, r.Provider, r.Model,
		r.Action, string(probs), r.Confidence, r.Quality, r.TrendConfirmed, r.LatencyMS, string(state)).Scan(&r.ID)
}

func List(ctx context.Context, d *sql.DB, instrument, gran string, limit int, directional bool, now time.Time) ([]Run, error) {
	if !domain.InstrumentShape.MatchString(instrument) || !domain.PredictionGranularity(gran) {
		return nil, ErrPair
	}
	duration, _ := domain.GranularityDuration(gran)
	rows, err := d.QueryContext(ctx, `SELECT id,candle_time,forming,price,horizon_bars,asked_at,provider,model,action,
		probabilities,confidence,quality,trend_confirmed,latency_ms,state FROM predictions
		WHERE instrument=? AND granularity=? AND (NOT ? OR action!='no_trade')
		ORDER BY asked_at DESC,id DESC LIMIT ?`, instrument, gran, directional, min(max(limit, 1), 100))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []Run{}
	for rows.Next() {
		r := Run{Instrument: instrument, Granularity: gran}
		var probs, state []byte
		if err := rows.Scan(&r.ID, &r.CandleTime, &r.Forming, &r.Price, &r.HorizonBars, &r.AskedAt, &r.Provider,
			&r.Model, &r.Action, &probs, &r.Confidence, &r.Quality, &r.TrendConfirmed, &r.LatencyMS, &state); err != nil {
			return nil, err
		}
		asked, err := time.Parse(time.RFC3339, r.AskedAt)
		if err != nil || json.Unmarshal(probs, &r.Probabilities) != nil || json.Unmarshal(state, &r.State) != nil {
			return nil, ErrStore
		}
		expires := asked.Truncate(time.Millisecond).Add(duration)
		r.ExpiresAt, r.Valid = expires.UTC().Format(iso), now.Before(expires)
		runs = append(runs, r)
	}
	return runs, rows.Err()
}
