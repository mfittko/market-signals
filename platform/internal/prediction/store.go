package prediction

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

var (
	ErrPair  = errors.New("instrument and supported granularity are required")
	ErrStore = errors.New("prediction store unavailable")
	errPanic = errors.New("prediction failed")
)

// matchesConsent checks that prediction is enabled for the same credential.
func matchesConsent(values map[string]any, key string) bool {
	current, _ := values["TYPESAFE_API_KEY"].(string)
	return Active(current, values["predictionEnabled"]) && trimKey(current) == trimKey(key)
}

type Service struct {
	LoadCandles func(context.Context, string, string) ([]indicator.Candle, error)
	Transport   http.RoundTripper
	Now         func() time.Time
	mu          sync.Mutex
	inflight    map[string]*flight
}

type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	run     *Run
	err     error
}

// Each caller can leave immediately. Only the last one cancels the shared work.
func (s *Service) share(ctx context.Context, pair string, run func(context.Context) (*Run, error)) (*Run, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.inflight == nil {
		s.inflight = make(map[string]*flight)
	}
	f := s.inflight[pair]
	if f == nil {
		// Allow a 5s live tail and two 5s attempts plus the retry delay and storage.
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		f = &flight{done: make(chan struct{}), cancel: cancel}
		s.inflight[pair] = f
		go func() {
			defer cancel()
			defer func() {
				// No caller can recover a panic of this goroutine, so it would end the api.
				if p := recover(); p != nil {
					f.err = errPanic
					slog.Error("prediction panic", "error", p, "stack", string(debug.Stack()))
				}
				s.mu.Lock()
				if s.inflight[pair] == f {
					delete(s.inflight, pair)
				}
				close(f.done)
				s.mu.Unlock()
			}()
			f.run, f.err = run(shared)
		}()
	}
	f.waiters++
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.run, f.err
	case <-ctx.Done():
		s.mu.Lock()
		f.waiters--
		if f.waiters == 0 && s.inflight[pair] == f {
			delete(s.inflight, pair)
			f.cancel()
		}
		s.mu.Unlock()
		return nil, ctx.Err()
	}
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
	run := func(ctx context.Context) (*Run, error) {
		if reuse {
			latest, err := List(ctx, d, instrument, gran, 1, false, q.Now)
			if err != nil {
				return nil, ErrStore
			}
			if len(latest) > 0 {
				q.Latest = &latest[0]
			}
		}
		// A settings change can revoke consent between attempts.
		q.allowAttempt = func() bool {
			store, err := settings.Load(ctx, d)
			return err == nil && matchesConsent(store.Values, key)
		}
		r, err := Predict(ctx, s.Transport, q)
		if err != nil {
			return nil, err
		}
		if !r.Reused && save(ctx, d, r) != nil {
			return nil, ErrStore
		}
		return r, nil
	}
	if reuse {
		return s.share(ctx, instrument+"|"+gran, run)
	}
	return run(ctx)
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
