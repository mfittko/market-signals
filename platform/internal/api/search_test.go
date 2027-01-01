package api

import (
	"database/sql"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

func TestTheSearchRouteAnswersTheSymbolsInOrder(t *testing.T) {
	st, s := offlineServer(t)
	if err := db.Write(t.Context(), st.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO instruments (symbol, name, market) VALUES ('WTICO/USD', 'WTI Crude', 'commodities'), ('BCO/USD', 'Brent Crude', 'commodities')`); err != nil {
			return err
		}
		if err := marketdata.AddAlpacaFunds(t.Context(), tx); err != nil {
			return err
		}
		return marketdata.AddAlpacaMarket(t.Context(), tx, "AAPL", "Apple Inc. Common Stock")
	}); err != nil {
		t.Fatal(err)
	}
	const refusal = `{"code":"invalid_query","error":"The search text is empty or too long. Type 1 to 60 characters."}`
	for _, c := range []struct {
		name, text string
		code       int
		want       string
	}{
		{"a word of the list", "Öl", 200, `{"symbols":["WTICO/USD","BCO/USD","ALP/USO"]}`},
		{"a product of an added stock", " iPhone ", 200, `{"symbols":["ALP/AAPL"]}`},
		{"the addition of a stored name", "alpaca", 200, `{"symbols":[]}`},
		{"no letter", "", 400, refusal},
		{"only spaces", "   ", 400, refusal},
		{"1 letter", "ö", 200, `{"symbols":["WTICO/USD","BCO/USD","ALP/USO"]}`},
		{"60 letters", strings.Repeat("ö", 60), 200, `{"symbols":[]}`},
		{"61 letters", strings.Repeat("ö", 61), 400, refusal},
	} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/search?q="+url.QueryEscape(c.text), nil))
		if got := strings.TrimSpace(w.Body.String()); w.Code != c.code || got != c.want {
			t.Errorf("%s: %d %s, want %d %s", c.name, w.Code, got, c.code, c.want)
		}
	}
}
