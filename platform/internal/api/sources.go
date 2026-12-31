package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/mfittko/market-signals/platform/internal/alpaca"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

type sourceInstrument struct {
	Symbol string `json:"symbol"`
	Name   string `json:"name"`
}

type listedInstrument struct {
	sourceInstrument
	Ticker string `json:"ticker"` // the name at the source, for example BRK.B of ALP/BRKB
}

func (s *Server) sourceInstruments(ctx context.Context, source string) ([]listedInstrument, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT symbol, name, COALESCE(provider_symbol, symbol) FROM instruments WHERE source=$1 ORDER BY symbol`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []listedInstrument{}
	for rows.Next() {
		var in listedInstrument
		if err := rows.Scan(&in.Symbol, &in.Name, &in.Ticker); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// getSources answers the state of the price source of Alpaca and its instruments.
func (s *Server) getSources(w http.ResponseWriter, r *http.Request) {
	type row struct {
		marketdata.SourceState
		Instruments []listedInstrument `json:"instruments"`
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
	s.answerInstruments(w, r)
}

func (s *Server) answerInstruments(w http.ResponseWriter, r *http.Request) {
	list, err := s.sourceInstruments(r.Context(), marketdata.SourceAlpaca)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "instruments": list})
}

var (
	errMarketExists = errors.New("This instrument exists already. Open it in the list.")
	errNotConnected = errors.New("No test account is connected. Connect a test account first.")
)

// tickerRefusals are the refusals of the routes for one ticker. Each text is fixed and names the recovery.
var tickerRefusals = []struct {
	err    error
	status int
	code   string
}{
	{alpaca.ErrInvalidTicker, http.StatusBadRequest, "invalid_ticker"},
	{alpaca.ErrUnknownTicker, http.StatusNotFound, "unknown_ticker"},
	{alpaca.ErrNotSupported, http.StatusUnprocessableEntity, "ticker_not_supported"},
	{errMarketExists, http.StatusConflict, "instrument_exists"},
	{marketdata.ErrSymbolTaken, http.StatusConflict, "symbol_taken"},
	{marketdata.ErrMarketLimit, http.StatusConflict, "instrument_limit"},
	{errNotConnected, http.StatusConflict, "alpaca_not_connected"},
	{alpaca.ErrKeyRefused, http.StatusUnprocessableEntity, "alpaca_key_refused"},
	{alpaca.ErrTooManyRequests, http.StatusBadGateway, "alpaca_unreachable"},
	{alpaca.ErrUnreachable, http.StatusBadGateway, "alpaca_unreachable"},
}

func (s *Server) refuseTicker(w http.ResponseWriter, err error) {
	for _, c := range tickerRefusals {
		if errors.Is(err, c.err) {
			writeJSON(w, c.status, map[string]any{"error": err.Error(), "code": c.code})
			return
		}
	}
	s.fail500(w, err)
}

// cleanTicker returns the ticker that a person typed as Alpaca writes it.
func cleanTicker(typed string) (string, error) {
	ticker := strings.ToUpper(strings.TrimSpace(typed))
	if !marketdata.AlpacaTicker.MatchString(ticker) {
		return "", alpaca.ErrInvalidTicker
	}
	return ticker, nil
}

// addSourceInstrument answers the name and the exchange of a ticker and stores nothing. With confirm, it stores the market.
func (s *Server) addSourceInstrument(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Feeds.Alpaca() == nil || r.PathValue("id") != marketdata.SourceAlpaca {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown source"})
		return
	}
	var body struct {
		Ticker  string `json:"ticker"`
		Confirm bool   `json:"confirm"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body) != nil {
		s.refuseTicker(w, alpaca.ErrInvalidTicker)
		return
	}
	asset, err := s.addTicker(r.Context(), body.Ticker, body.Confirm)
	switch {
	case err != nil:
		s.refuseTicker(w, err)
	case body.Confirm:
		s.answerInstruments(w, r)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"asset": map[string]any{"ticker": asset.Ticker, "name": asset.Name, "exchange": asset.Exchange}})
	}
}

// addTicker asks Alpaca for the asset of a ticker, and with confirm it stores its market. A market that exists needs no
// request: a repeated confirm changes nothing, also during a fault of Alpaca.
func (s *Server) addTicker(ctx context.Context, typed string, confirm bool) (alpaca.Asset, error) {
	ticker, err := cleanTicker(typed)
	if err != nil {
		return alpaca.Asset{}, err
	}
	exists, err := marketdata.AlpacaMarketExists(ctx, s.st.DB, ticker)
	if exists && !confirm {
		err = errMarketExists
	}
	if exists || err != nil {
		return alpaca.Asset{}, err
	}
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		return alpaca.Asset{}, err
	}
	conn := alpaca.Connected(snap.Values)
	if conn.Account == "" {
		return alpaca.Asset{}, errNotConnected
	}
	asset, err := alpaca.ReadAsset(ctx, conn.Key, s.alpacaNetwork, ticker)
	if err == nil && confirm {
		err = db.Write(ctx, s.st.DB, func(tx *sql.Tx) error { return marketdata.AddAlpacaMarket(ctx, tx, ticker, asset.Name) })
	}
	return asset, err
}

// removeSourceInstrument deletes a market of Alpaca and everything that the memory still holds of its symbol.
func (s *Server) removeSourceInstrument(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != marketdata.SourceAlpaca {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown source"})
		return
	}
	ticker, err := cleanTicker(r.PathValue("ticker"))
	if err == nil {
		err = db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error { return marketdata.RemoveAlpacaMarket(r.Context(), tx, ticker) })
	}
	if err != nil {
		s.refuseTicker(w, err)
		return
	}
	// after the commit, so that a read which starts from now on finds no row of the old market
	symbol := marketdata.NewSymbol(marketdata.SourceAlpaca, ticker)
	s.windows.forget(symbol)
	s.prices.Forget(symbol)
	s.answerInstruments(w, r)
}
