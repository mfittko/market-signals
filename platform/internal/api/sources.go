package api

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

type sourceInstrument struct {
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
}

func (s *Server) sourceInstruments(ctx context.Context, source string) ([]sourceInstrument, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT symbol, name FROM instruments WHERE source=$1 ORDER BY symbol`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []sourceInstrument{}
	for rows.Next() {
		var in sourceInstrument
		if err := rows.Scan(&in.Symbol, &in.Name); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// getSources answers the state of the price source of Alpaca and its instruments. The console shows it beside the key.
func (s *Server) getSources(w http.ResponseWriter, r *http.Request) {
	type row struct {
		marketdata.SourceState
		Instruments []sourceInstrument `json:"instruments"`
	}
	out := []row{}
	if a := s.cfg.Feeds.Alpaca(); a != nil {
		state, err := a.State(r.Context())
		if err != nil {
			s.fail500(w, err)
			return
		}
		list, err := s.sourceInstruments(r.Context(), state.ID)
		if err != nil {
			s.fail500(w, err)
			return
		}
		out = append(out, row{state, list})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": out})
}

// addFirstInstruments stores the first funds of a source that works. A second call changes nothing.
func (s *Server) addFirstInstruments(w http.ResponseWriter, r *http.Request) {
	a := s.cfg.Feeds.Alpaca()
	if a == nil || r.PathValue("id") != marketdata.SourceAlpaca {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown source"})
		return
	}
	state, err := a.State(r.Context())
	if err != nil {
		s.fail500(w, err)
		return
	}
	if state.State != "ok" {
		text := "Alpaca gives no usable answer right now. Try again later."
		switch *state.Reason {
		case "no_key":
			text = "No Alpaca key is connected. Connect a key of the test account first."
		case "key_refused":
			text = "Alpaca refused the key. Connect a new key of the test account."
		}
		writeJSON(w, http.StatusConflict, map[string]any{"error": text, "code": "source_not_working"})
		return
	}
	if err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error { return marketdata.AddAlpacaFunds(r.Context(), tx) }); err != nil {
		s.fail500(w, err)
		return
	}
	list, err := s.sourceInstruments(r.Context(), state.ID)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "instruments": list})
}
