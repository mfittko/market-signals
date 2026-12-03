package api

import (
	"net/http"
	"strings"

	"github.com/mfittko/market-signals/platform/internal/alert"
)

// alertDeliveries reports the delivery outcome of one alert per adapter. The alert id is a query parameter
// because instruments such as WTICO/USD carry a slash.
func (s *Server) alertDeliveries(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("alert")
	if strings.TrimSpace(id) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "alert is required"})
		return
	}
	ds, err := alert.Deliveries(r.Context(), s.st.Pool, id)
	if err != nil {
		s.fail500(w, err)
		return
	}
	if len(ds) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"alert": id, "deliveries": ds})
}
