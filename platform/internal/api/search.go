package api

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/mfittko/market-signals/platform/internal/search"
)

const searchLetters = 60 // LETTERS in web/lib/instrument-search.ts is the same number

// searchText returns the text of a search, or refuses the request.
func searchText(w http.ResponseWriter, r *http.Request) (text string, ok bool) {
	text = strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(text); n == 0 || n > searchLetters {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("The search text is empty or too long. Type 1 to %d characters.", searchLetters), "code": "invalid_query"})
		return "", false
	}
	return text, true
}

// searchInstruments answers the symbols that match the text, the best match first.
func (s *Server) searchInstruments(w http.ResponseWriter, r *http.Request) {
	text, ok := searchText(w, r)
	if !ok {
		return
	}
	rows, err := s.st.DB.QueryContext(r.Context(), `SELECT symbol, COALESCE(provider_symbol, ''), name, market, kind = 'etf' FROM instruments`)
	if err != nil {
		s.fail500(w, err)
		return
	}
	defer rows.Close()
	items := []search.Item{}
	for rows.Next() {
		var it search.Item
		if err := rows.Scan(&it.Symbol, &it.Ticker, &it.Name, &it.Market, &it.Fund); err != nil {
			s.fail500(w, err)
			return
		}
		it.Metadata = search.BuiltIn(it.Symbol, it.Ticker)
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		s.fail500(w, err)
		return
	}
	symbols := []string{}
	for _, it := range search.Find(items, text) {
		symbols = append(symbols, it.Symbol)
	}
	writeJSON(w, http.StatusOK, map[string]any{"symbols": symbols})
}
