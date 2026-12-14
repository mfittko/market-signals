package api

import (
	"net/http"
	"strconv"

	"github.com/mfittko/market-signals/platform/internal/watch"
)

func (s *Server) watches(w http.ResponseWriter, r *http.Request) {
	ws, err := watch.List(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "watches": ws})
}

func (s *Server) watchAudit(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, 400, map[string]any{"error": "invalid watch id"})
		return
	}
	rows, err := watch.Audit(r.Context(), s.st.DB, id)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "audit": rows})
}
