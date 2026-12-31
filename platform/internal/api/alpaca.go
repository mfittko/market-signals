package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alpaca"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// keyForm is the form of a key ID and a secret: visible ASCII characters.
var keyForm = regexp.MustCompile(`^[!-~]{1,200}$`)

var errAlpacaConnected = errors.New("An Alpaca account is connected already. Disconnect first.")

// RunAlpaca reads and compares the connected Alpaca account, and sends its waiting order, until ctx ends.
func (s *Server) RunAlpaca(ctx context.Context) {
	(&alpaca.Loop{DB: s.st.DB, Log: s.log, Network: s.alpacaNetwork, Latest: &s.alpacaLatest}).Run(ctx)
}

// getAlpaca answers whether an account is connected and the end of its number. For a connected account it adds our order
// and an open stop from the store, and what the loop saw last. It sends no request to Alpaca.
func (s *Server) getAlpaca(w http.ResponseWriter, r *http.Request) {
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	account, connected := snap.Values[settings.AlpacaAccount].(map[string]any)
	end := "" // of a short number, the last four characters would be nearly all of it
	if number, _ := account["number"].(string); len(number) > 4 {
		end = number[len(number)-4:]
	}
	out := map[string]any{"connected": connected, "numberEnd": end}
	if connected {
		conn := alpaca.Connected(snap.Values)
		order, stop, err := alpaca.Stored(r.Context(), s.st.DB, conn.Account)
		if err != nil {
			s.fail500(w, err)
			return
		}
		seen := s.alpacaLatest.For(conn)
		out["value"], out["cash"], out["positions"] = seen.Value, seen.Cash, append([]alpaca.Position{}, seen.Positions...)
		out["lastRound"], out["failure"], out["order"], out["stop"] = seen.LastRound, seen.Failure, order, nil
		if stop != nil {
			out["stop"] = map[string]any{"startedAt": stop.StartedAt, "difference": stop.Difference, "recovery": alpaca.StopRecovery}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// putAlpacaKey reads the account of a key at the test system. Without accountId it answers the account and stores
// nothing. With the accountId that the operator confirmed, it stores the connection when the account is still the same.
// Each refusal has a fixed text: an error of the decoder can hold a part of the key.
func (s *Server) putAlpacaKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func(status int, code, text string) {
		writeJSON(w, status, map[string]any{"error": text, "code": code})
	}
	var body struct {
		KeyID     string  `json:"keyId"`
		Secret    string  `json:"secret"`
		AccountID *string `json:"accountId"` // nil when it is missing, and an empty one is refused
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body)
	key := alpaca.Key{ID: strings.TrimSpace(body.KeyID), Secret: strings.TrimSpace(body.Secret)}
	if err != nil || !keyForm.MatchString(key.ID) || !keyForm.MatchString(key.Secret) || body.AccountID != nil && !alpaca.AccountID.MatchString(*body.AccountID) {
		refuse(http.StatusBadRequest, "invalid_setting", "The key has a wrong form. Copy the key again.")
		return
	}
	snap, err := settings.Load(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	if snap.Values[settings.AlpacaAccount] != nil {
		refuse(http.StatusConflict, "alpaca_connected", errAlpacaConnected.Error())
		return
	}
	account, err := alpaca.ReadAccount(r.Context(), key, s.alpacaNetwork)
	switch {
	case errors.Is(err, alpaca.ErrKeyRefused):
		refuse(http.StatusUnprocessableEntity, "alpaca_key_refused", err.Error())
		return
	case err != nil:
		refuse(http.StatusBadGateway, "alpaca_unreachable", err.Error())
		return
	case body.AccountID == nil:
		writeJSON(w, http.StatusOK, map[string]any{"account": map[string]any{"id": account.ID, "number": account.Number,
			"status": account.Status, "currency": account.Currency, "value": account.Value}})
		return
	case account.ID != *body.AccountID:
		refuse(http.StatusConflict, "alpaca_account_changed", "The key now belongs to another account. Check the key again.")
		return
	}
	var changed []string
	err = db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error {
		// another request can have connected an account since the check above
		cur, err := settings.Load(r.Context(), tx)
		if err != nil {
			return err
		}
		if cur.Values[settings.AlpacaAccount] != nil {
			return errAlpacaConnected
		}
		snap, changed, err = settings.WriteTx(r.Context(), tx, settings.FromOperator, map[string]any{settings.AlpacaKeyID: key.ID, settings.AlpacaSecret: key.Secret,
			settings.AlpacaAccount: map[string]any{"id": account.ID, "number": account.Number}}, nil)
		return err
	})
	switch {
	case errors.Is(err, errAlpacaConnected):
		refuse(http.StatusConflict, "alpaca_connected", err.Error())
	case err != nil:
		s.fail500(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": snap.Revision, "changed": changed})
	}
}

// postAlpacaTestOrder stores the fixed test order of the connected account, and the loop sends it. It reads neither the
// body nor the query, so no request can change the order.
func (s *Server) postAlpacaTestOrder(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var code, text string
	err := db.Write(ctx, s.st.DB, func(tx *sql.Tx) error {
		snap, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		account := alpaca.Connected(snap.Values).Account
		if account == "" {
			code, text = "alpaca_not_connected", "No test account is connected. Connect a test account in Settings first."
			return nil
		}
		_, stop, err := alpaca.Stored(ctx, tx, account)
		if err != nil {
			return err
		}
		if stop != nil {
			code, text = "alpaca_stopped", "No order leaves during a stop. "+alpaca.StopRecovery
			return nil
		}
		return alpaca.StoreTestOrder(ctx, tx, account, time.Now())
	})
	switch {
	case err != nil:
		s.fail500(w, err)
	case code != "":
		writeJSON(w, http.StatusConflict, map[string]any{"error": text, "code": code})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// deleteAlpacaKey removes the connection as one revision. Without a connection it changes nothing and answers no changed key.
func (s *Server) deleteAlpacaKey(w http.ResponseWriter, r *http.Request) {
	snap, changed, ok := s.writeSettings(w, r, settings.FromOperator, map[string]any{settings.AlpacaKeyID: nil, settings.AlpacaSecret: nil, settings.AlpacaAccount: nil}, nil, false)
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revision": snap.Revision, "changed": changed})
	}
}
