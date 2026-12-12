// Package prediction requests advisory chart predictions from TypeSafe Jev.
package prediction

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
)

const iso = "2006-01-02T15:04:05.000Z"

var (
	ErrDisabled    = errors.New("prediction is disabled")
	ErrUnsupported = errors.New("unsupported prediction timeframe")
	ErrNoCandles   = errors.New("insufficient candle history")
	ErrStale       = errors.New("no current candle data")
	ErrProvider    = errors.New("prediction service unavailable or timed out")
	ErrAnswer      = errors.New("invalid prediction service answer")
)

type Request struct {
	Key                     string
	Enabled                 any
	Instrument, Granularity string
	Now                     time.Time
	Reuse                   bool
	Latest                  *Run
	LoadCandles             func(context.Context) ([]indicator.Candle, error)
}

type Run struct {
	Instrument     string             `json:"instrument"`
	Granularity    string             `json:"granularity"`
	CandleTime     string             `json:"candleTime"`
	Forming        bool               `json:"forming"`
	Price          float64            `json:"price"`
	HorizonBars    int                `json:"horizonBars"`
	AskedAt        string             `json:"askedAt"`
	ExpiresAt      string             `json:"expiresAt"`
	Valid          bool               `json:"valid"`
	Reused         bool               `json:"reused"`
	Provider       string             `json:"provider"`
	Model          *string            `json:"model"`
	Action         string             `json:"action"`
	Probabilities  map[string]float64 `json:"probabilities"`
	Confidence     *float64           `json:"confidence"`
	Quality        float64            `json:"quality"`
	TrendConfirmed float64            `json:"trendConfirmed"`
	LatencyMS      int64              `json:"latencyMs"`
	State          map[string]string  `json:"state"`
}

func (r Run) ForTool() map[string]any {
	return map[string]any{
		"advisory":   "Advisory prediction only. It never places or changes a trade; confirm with price action before any entry.",
		"instrument": r.Instrument, "granularity": r.Granularity, "action": r.Action,
		"probabilities": r.Probabilities, "confidence": r.Confidence, "setupQuality": r.Quality,
		"setupQualityScale": "0-4", "trendConfirmed": r.TrendConfirmed,
		"horizon":    fmt.Sprintf("next %d candles", r.HorizonBars),
		"candleTime": r.CandleTime, "candleForming": r.Forming, "price": r.Price,
		"askedAt": r.AskedAt, "expiresAt": r.ExpiresAt, "valid": r.Valid, "reused": r.Reused, "inputs": r.State,
	}
}

func Active(key string, enabled any) bool {
	return strings.TrimSpace(key) != "" && (enabled == true || enabled == "1")
}

// Predict checks reuse before loading the caller's chronological chart window.
// Only a successful fresh run needs storing.
func Predict(ctx context.Context, tr http.RoundTripper, q Request) (*Run, error) {
	if !Active(q.Key, q.Enabled) {
		return nil, ErrDisabled
	}
	if !domain.PredictionGranularity(q.Granularity) {
		return nil, ErrUnsupported
	}
	duration, _ := domain.GranularityDuration(q.Granularity)
	now := q.Now.UTC().Truncate(time.Millisecond)
	if r := q.Latest; q.Reuse && r != nil && r.Instrument == q.Instrument && r.Granularity == q.Granularity {
		asked, err := time.Parse(time.RFC3339, r.AskedAt)
		if err == nil && now.Before(asked.Add(duration)) {
			hit := *r
			hit.Valid, hit.Reused, hit.ExpiresAt = true, true, asked.Add(duration).UTC().Format(iso)
			return &hit, nil
		}
	}
	if q.LoadCandles == nil {
		return nil, ErrNoCandles
	}
	bars, err := q.LoadCandles(ctx)
	if err != nil || len(bars) < 15 {
		return nil, ErrNoCandles
	}
	last := bars[len(bars)-1]
	start, err := time.Parse(time.RFC3339, last.Time)
	if err != nil || !start.After(now.Add(-2*duration)) {
		return nil, ErrStale
	}
	r := &Run{Instrument: q.Instrument, Granularity: q.Granularity, CandleTime: last.Time, Forming: last.Forming,
		Price: last.Close, HorizonBars: 3, Provider: "typesafe-jev", AskedAt: now.Format(iso), ExpiresAt: now.Add(duration).Format(iso), Valid: true}
	r.State = chartState(r, bars, now.Sub(start), duration)
	body, err := json.Marshal(map[string]any{"model": "jev-latest", "state": r.State, "questions": questions(r)})
	if err != nil {
		return nil, ErrProvider
	}
	client := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	started := time.Now()
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		retry, err := r.ask(ctx, &client, strings.TrimSpace(q.Key), body)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			r.LatencyMS = time.Since(started).Milliseconds()
			return r, nil
		}
		if !retry || attempt == 1 {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (r *Run) ask(ctx context.Context, client *http.Client, key string, body []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.typesafe.ai/v1/systemone", bytes.NewReader(body))
	if err != nil {
		return false, ErrProvider
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return timeout(err), ErrProvider
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return res.StatusCode == 429 || res.StatusCode == 529, ErrProvider
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return timeout(err), ErrProvider
	}
	if len(data) > limit {
		return false, ErrAnswer
	}
	return false, r.decode(data)
}

func timeout(err error) bool {
	var e net.Error
	return errors.As(err, &e) && e.Timeout()
}

func (r *Run) decode(data []byte) error {
	var reply struct {
		Model   *string
		Answers struct {
			Action struct {
				Type, Choice  string
				Probabilities map[string]*float64
				Confidence    *float64
			}
			Quality struct {
				Type  string
				Score *float64
			} `json:"setup_quality"`
			Trend struct {
				Type string
				Noul *float64
			} `json:"trend_confirmed"`
		}
	}
	if json.Unmarshal(data, &reply) != nil {
		return ErrAnswer
	}
	a, q, t := reply.Answers.Action, reply.Answers.Quality, reply.Answers.Trend
	if a.Type != "choice" || q.Type != "score" || t.Type != "noul" ||
		q.Score == nil || *q.Score < 0 || *q.Score > 4 ||
		t.Noul == nil || *t.Noul < 0 || *t.Noul > 1 {
		return ErrAnswer
	}
	r.Probabilities = map[string]float64{}
	for _, name := range []string{"long", "short", "no_trade"} {
		p := a.Probabilities[name]
		if p == nil || *p < 0 || *p > 1 {
			return ErrAnswer
		}
		r.Probabilities[name] = *p
	}
	if _, ok := r.Probabilities[a.Choice]; !ok {
		return ErrAnswer
	}
	r.Model, r.Action, r.Confidence, r.Quality, r.TrendConfirmed = reply.Model, a.Choice, a.Confidence, *q.Score, *t.Noul
	return nil
}
