package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alpaca"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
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
	// Closing is the price at which a removal closes each open paper position.
	Closing   []float64 `json:"closing,omitempty"`
	positions []int64   // the ID of each entry of Closing
}

// sourceInstruments lists the instruments of a source with their open paper positions. The closing price of a position is
// the last stored close of its pair, or its last mark while the pair has no bar. A position without a timeframe has an own
// subquery, because one condition for both would read every bar of the instrument.
func (s *Server) sourceInstruments(ctx context.Context, source string) ([]listedInstrument, error) {
	rows, err := s.st.DB.QueryContext(ctx, `SELECT i.symbol, i.name, COALESCE(i.provider_symbol, i.symbol), p.id, COALESCE(
			(SELECT close FROM candles c WHERE c.instrument=p.instrument AND c.granularity=p.granularity ORDER BY c.time DESC LIMIT 1),
			(SELECT close FROM candles c WHERE c.instrument=p.instrument AND p.granularity IS NULL ORDER BY c.time DESC, c.granularity LIMIT 1),
			p.last_mark)
		FROM instruments i LEFT JOIN ledger_positions p ON p.instrument=i.symbol AND p.closed_at IS NULL
		WHERE i.source=$1 ORDER BY i.symbol, p.id`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []listedInstrument{}
	for rows.Next() {
		var in listedInstrument
		var id *int64
		var price *float64
		if err := rows.Scan(&in.Symbol, &in.Name, &in.Ticker, &id, &price); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Symbol != in.Symbol {
			out = append(out, in)
		}
		if id != nil {
			last := &out[len(out)-1]
			last.positions, last.Closing = append(last.positions, *id), append(last.Closing, *price)
		}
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
	if used, ok := errors.AsType[settings.UseError](err); ok {
		writeJSON(w, http.StatusConflict, map[string]any{"error": used.Error(), "code": "instrument_in_use"})
		return
	}
	for _, c := range tickerRefusals {
		if errors.Is(err, c.err) {
			writeJSON(w, c.status, map[string]any{"error": err.Error(), "code": c.code})
			return
		}
	}
	s.fail500(w, err)
}

// searchSourceNames answers the stocks and funds of Alpaca whose names match the text. It waits for no load of the list.
func (s *Server) searchSourceNames(w http.ResponseWriter, r *http.Request) {
	text, ok := searchText(w, r)
	if !ok {
		return
	}
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	conn := alpaca.Connected(snap.Values)
	if conn.Account == "" {
		s.refuseTicker(w, errNotConnected)
		return
	}
	writeJSON(w, http.StatusOK, s.alpacaNames.Find(conn.Key, s.alpacaNetwork, text))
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

// removeTicker closes the open paper positions of the market of ticker and then deletes the market in one transaction,
// which repeats the checks. After a stop between the two, a second call finishes the work. A market that does not exist
// needs no work.
func (s *Server) removeTicker(ctx context.Context, ticker string) error {
	list, err := s.sourceInstruments(ctx, marketdata.SourceAlpaca)
	i := slices.IndexFunc(list, func(in listedInstrument) bool { return in.Ticker == ticker })
	if err != nil || i < 0 {
		return err
	}
	in := list[i]
	if _, err := settings.Removal(ctx, s.st.DB, in.Symbol, false); err != nil {
		return err
	}
	for n, id := range in.positions {
		err := ledger.Close(ctx, s.st.DB, fmt.Sprintf("remove:%d", id), id, in.Closing[n], "removed", time.Now())
		if err != nil && !errors.Is(err, ledger.ErrClosed) { // its stop or target can close it first
			return err
		}
	}
	return db.Write(ctx, s.st.DB, func(tx *sql.Tx) error {
		patch, err := settings.Removal(ctx, tx, in.Symbol, true)
		if err == nil {
			_, _, err = settings.WriteTx(ctx, tx, settings.FromAPI, patch, nil)
		}
		if err != nil {
			return err
		}
		return marketdata.RemoveAlpacaMarket(ctx, tx, ticker)
	})
}

// removeSourceInstrument deletes a market of Alpaca and everything that the memory still holds of its symbol.
func (s *Server) removeSourceInstrument(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != marketdata.SourceAlpaca {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown source"})
		return
	}
	ticker, err := cleanTicker(r.PathValue("ticker"))
	if err == nil {
		err = s.removeTicker(r.Context(), ticker)
	}
	if err != nil {
		s.refuseTicker(w, err)
		return
	}
	// after the commit, so that a read which starts from now on finds no row of the old market
	if a := s.cfg.Feeds.Alpaca(); a != nil {
		a.Forget(ticker)
	}
	symbol := marketdata.NewSymbol(marketdata.SourceAlpaca, ticker)
	s.windows.forget(symbol)
	s.prices.Forget(symbol)
	s.answerInstruments(w, r)
}
