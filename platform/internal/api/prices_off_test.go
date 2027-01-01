package api

import (
	"database/sql/driver"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestAPredictionARunAndACheckNameTheSwitch(t *testing.T) {
	const off = `OANDA is switched off. Switch it on in Settings, tab Providers`
	a := newCardServer(t)
	a.cfg.Feeds = oandaAt(a.st.DB, noProvider(t))
	seedExec(t, a.Server, `DELETE FROM candles`)
	testutil.StoreSettings(t, a.st.DB, map[string]any{"oandaOff": true, "predictionEnabled": "1", "TYPESAFE_API_KEY": "fixture"})
	answers := func(path, body string, code int) {
		t.Helper()
		w := send(a.Server, "POST", "/api/v1/"+path, body)
		if w.Code != code || !strings.Contains(w.Body.String(), `"code":"prices_off"`) || !strings.Contains(w.Body.String(), off) {
			t.Errorf("%s: %d %s, want %d", path, w.Code, w.Body, code)
		}
	}
	const pair = `{"instrument":"WTICO/USD","granularity":"M5"}`
	answers("predict", pair, 404)
	storeBars(t, a.st, 300, time.Now().UTC().Add(-12*time.Minute)) // two to three bars old: the store still gives it, and it is too old for a prediction and a run
	answers("predict", pair, 503)
	answers("runs", `{"agentId":"a1"}`, 503)
	_, click := a.card(checkCall("a1"))
	if code, body := confirm(a.Server, click); code != 409 || !strings.Contains(body, "Nothing started. "+off+".") {
		t.Errorf("the card: %d %s", code, body)
	}
}

// Each step follows the one before at the same time, so a kept refusal would show.
func TestTheRoutesNameTheChoiceAndAskAtOnceAfterTheReturn(t *testing.T) {
	const hidden, off = `This instrument is hidden and gets no prices. Show it in Settings, tab Providers`, `OANDA is switched off. Switch it on in Settings, tab Providers`
	synctest.Test(t, func(t *testing.T) {
		var setting []driver.Value
		d := testutil.RowDB(func(q string, _ []driver.NamedValue) []driver.Value {
			switch {
			case strings.Contains(q, "SELECT symbol FROM instruments"):
				return []driver.Value{"XAU/USD"}
			case strings.Contains(q, "FROM settings"):
				return setting
			}
			return nil
		})
		defer d.Close()
		source := &clockSource{id: marketdata.SourceOanda}
		h := New(Config{Feeds: marketdata.NewFeeds(d, source)}, queue.NewDB(d), slog.New(slog.DiscardHandler)).Handler()
		for _, c := range []struct {
			setting []driver.Value
			text    string // empty while the instrument gets prices
		}{
			{[]driver.Value{"oandaHidden", `["XAU/USD"]`, nil}, hidden},
			{[]driver.Value{"oandaOff", "true", nil}, off},
			{[]driver.Value{"oandaOff", "false", nil}, ""},
		} {
			setting = c.setting
			for path, code := range map[string]int{"live?granularity=M5": 503, "live?granularity=M15&tile=1": 503, "price": 502} {
				before := source.bars.Load() + source.quotes.Load()
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/instruments/xau-usd/"+path, nil))
				asked, body := source.bars.Load()+source.quotes.Load()-before, strings.TrimSpace(w.Body.String())
				if c.text == "" {
					if w.Code != 200 || asked != 1 {
						t.Errorf("%s after the return: %d, %d requests", path, w.Code, asked)
					}
				} else if w.Code != code || asked != 0 || body != `{"code":"prices_off","error":"`+c.text+`"}` {
					t.Errorf("%s: %d %s, %d requests; want %d with %q", path, w.Code, body, asked, code, c.text)
				}
			}
		}
	})
}
