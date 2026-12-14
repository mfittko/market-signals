package api

import (
	"cmp"
	"net/http"
	"strconv"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/evaluation"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func (s *Server) evaluation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	q := r.URL.Query()
	inst, _ := snap.Values["instrument"].(string)
	gran, _ := snap.Values["granularity"].(string)
	inst = cmp.Or(q.Get("instrument"), inst, "WTICO/USD")
	gran = cmp.Or(q.Get("granularity"), gran, "M5")
	strategy, err := strconv.ParseInt(q.Get("strategy"), 10, 64)
	if err != nil || strategy <= 0 {
		strategy = 0
	}
	report, err := evaluation.Read(ctx, s.st.DB, inst, gran, strategy)
	if err != nil {
		s.fail500(w, err)
		return
	}
	var stale *bool
	if bar, err := domain.GranularityDuration(gran); err == nil && !report.NewestCandle.IsZero() {
		stale = new(s.tails.clock().Sub(report.NewestCandle) > 3*bar)
	}
	writeJSON(w, http.StatusOK, struct {
		OK    bool  `json:"ok"`
		Stale *bool `json:"stale"`
		evaluation.Report
	}{true, stale, report})
}
