package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/prediction"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func (s *Server) predictionCandles(ctx context.Context, symbol, gran string) ([]indicator.Candle, error) {
	duration, _ := domain.GranularityDuration(gran)
	count := max(400, int(13*time.Hour/duration)) // enough M1 bars for the H1 trend
	stored := marketdata.Owned(ctx, s.st.DB, symbol, gran, count, 3)
	if stored == nil {
		return nil, prediction.ErrNoCandles
	}
	extra, forming := newerBars(ctx, &s.tails, symbol, gran, stored[len(stored)-1].Time)
	window := append(stored, extra...)
	if forming != nil {
		window = append(window, *forming)
	}
	bars := indicatorBars(window[max(0, len(window)-count):])
	bars[len(bars)-1].Forming = forming != nil
	return bars, nil
}

func (s *Server) predict(w http.ResponseWriter, r *http.Request) {
	// Reject unknown fields and malformed reuse before defaulting to a paid fresh call.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	var body map[string]any
	if err != nil || json.Unmarshal(raw, &body) != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid JSON body"})
		return
	}
	instrument, _ := body["instrument"].(string)
	gran, _ := body["granularity"].(string)
	reuse, valid := body["reuse"].(bool)
	_, supplied := body["reuse"]
	delete(body, "reuse")
	if len(body) != 2 || supplied && !valid {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "expected instrument, granularity and optional boolean reuse"})
		return
	}
	if settings.NoSignals(instrument) {
		writeJSON(w, 400, map[string]any{"ok": false, "error": settings.ErrNoSignals.Error()})
		return
	}
	run, err := s.gw.Predictions.Current(r.Context(), s.st.DB, instrument, gran, reuse)
	if err != nil {
		s.predictionError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "prediction": run})
}

func (s *Server) predictions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 {
		limit = 20
	}
	runs, err := prediction.List(r.Context(), s.st.DB, q.Get("instrument"), q.Get("granularity"), limit, q.Get("directional") == "1", time.Now())
	if err != nil {
		s.predictionError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "predictions": runs})
}

func (s *Server) predictionError(w http.ResponseWriter, err error) {
	var code int
	switch err {
	case prediction.ErrPair:
		code = http.StatusBadRequest
	case prediction.ErrDisabled:
		code = http.StatusConflict
	case prediction.ErrNoCandles:
		code = http.StatusNotFound
	case prediction.ErrStale:
		code = http.StatusServiceUnavailable
	case prediction.ErrProvider, prediction.ErrAnswer:
		code = http.StatusBadGateway
	default:
		s.fail500(w, err)
		return
	}
	writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
}
