package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/research"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestSwingTradesRoute(t *testing.T) {
	entry, price := 298.0, 299.5
	at := time.Date(2025, 10, 20, 21, 0, 0, 0, time.UTC)
	finished := func(trades []research.OpenTrade, failed bool) *research.OpenTrades {
		o := &research.OpenTrades{}
		o.Store(trades, failed)
		return o
	}
	const none = `{"error":null,"ok":true,"trades":[]}`
	for name, c := range map[string]struct {
		swing *research.OpenTrades
		want  string
	}{
		"recorder off":     {nil, none},
		"no finished tick": {&research.OpenTrades{}, none},
		"no open trade":    {finished(nil, false), none},
		"open trades": {finished([]research.OpenTrade{{Instrument: "DE30/EUR", EntryTime: at, EntryPrice: &entry, Price: &price}, {Instrument: "SPX500/USD", EntryTime: at}}, false),
			`{"error":null,"ok":true,"trades":[{"instrument":"DE30/EUR","entryTime":"2025-10-20T21:00:00Z","entryPrice":298,"price":299.5},` +
				`{"instrument":"SPX500/USD","entryTime":"2025-10-20T21:00:00Z","entryPrice":null,"price":null}]}`},
		"failed journal": {finished(nil, true),
			`{"error":"Swing trades unavailable: the forward test journal cannot be read or written. The api log names the cause.","ok":true,"trades":[]}`},
	} {
		s := New(Config{Swing: c.swing}, queue.NewDB(testutil.DB(t)), slog.New(slog.NewTextHandler(io.Discard, nil)))
		get := func(method, path string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest(method, "http://localhost/api/v1/"+path, nil))
			return w
		}
		if w := get("GET", "swing-trades"); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != c.want {
			t.Errorf("%s: %d %s, want %s", name, w.Code, w.Body, c.want)
		}
		if w := get("POST", "swing-trades"); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: POST answered %d, want 405", name, w.Code)
		}
		if w := get("GET", "health"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
			t.Errorf("%s: health %d %s", name, w.Code, w.Body)
		}
	}
}
