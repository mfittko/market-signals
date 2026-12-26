package api

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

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
	strategy := memoryNumber(q.Get("strategy"))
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

// shadowComparison returns what cmd/shadow-report prints, for the database of the api.
func (s *Server) shadowComparison(w http.ResponseWriter, r *http.Request) {
	tx, err := s.st.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		s.fail500(w, err)
		return
	}
	defer tx.Rollback()
	shadow, err := evaluation.ReadShadowTx(r.Context(), tx)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		OK bool `json:"ok"`
		evaluation.Shadow
	}{true, shadow})
}

// strategyReviews returns every stored weekly review, newest first. The entries pass through as stored.
func (s *Server) strategyReviews(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.DB.QueryContext(r.Context(), "SELECT due_at, reviewed_at, balance_reset_at, entries FROM strategy_reviews ORDER BY due_at DESC")
	if err != nil {
		s.fail500(w, err)
		return
	}
	defer rows.Close()
	type review struct {
		DueAt          time.Time       `json:"dueAt"`
		ReviewedAt     time.Time       `json:"reviewedAt"`
		BalanceResetAt *time.Time      `json:"balanceResetAt"` // the trades count from here; null without a balance reset
		Entries        json.RawMessage `json:"entries"`
	}
	reviews := []review{}
	for rows.Next() {
		var v review
		if err := rows.Scan(&v.DueAt, &v.ReviewedAt, &v.BalanceResetAt, (*[]byte)(&v.Entries)); err != nil {
			s.fail500(w, err)
			return
		}
		reviews = append(reviews, v)
	}
	if err := rows.Err(); err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reviews": reviews})
}
