package alert

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"
	"time"
)

// adapterContract is the behavior every adapter must show. target builds the adapter under test for a mode:
// "accept" (the receiver takes the alert), "reject" (it refuses it) or "hang" (it never answers). It returns
// the adapter and the number of requests the receiver got.
func adapterContract(t *testing.T, target func(t *testing.T, mode string) (Adapter, *atomic.Int32)) {
	t.Helper()
	ev := Event{Kind: "supertrend-flip", Instrument: "WTICO/USD", Timeframe: "M5", BarTime: time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC),
		Message: "WTI SELL @ 88.0", DeepLink: "https://console.example/instruments/wtico-usd?granularity=M5"}

	a, got := target(t, "accept")
	if !regexp.MustCompile(`^[a-z][a-z0-9-]*$`).MatchString(a.Name()) {
		t.Errorf("name %q is not a lowercase slug", a.Name())
	}
	if err := a.Send(context.Background(), ev); err != nil || got.Load() != 1 {
		t.Errorf("accept: err %v, %d requests, want nil and 1", err, got.Load())
	}

	a, _ = target(t, "reject")
	if err := a.Send(context.Background(), ev); err == nil {
		t.Error("reject: want an error")
	}

	a, _ = target(t, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := a.Send(ctx, ev); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("hang: err %v after %s, want an error within 2s", err, time.Since(start))
	}
}

func TestPushoverAdapterContract(t *testing.T) {
	adapterContract(t, func(t *testing.T, mode string) (Adapter, *atomic.Int32) {
		var n atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			// the server sees the client go away only after the body is read
			_ = r.ParseForm()
			switch mode {
			case "hang":
				<-r.Context().Done()
			case "reject":
				http.Error(w, `{"status":0}`, http.StatusBadRequest)
			default:
				if r.FormValue("token") != "tok" || r.FormValue("user") != "usr" || r.FormValue("message") != "WTI SELL @ 88.0" ||
					r.FormValue("title") != "market-signals" || r.FormValue("url_title") != "open chart" {
					http.Error(w, "bad payload", http.StatusBadRequest)
				}
			}
		}))
		t.Cleanup(srv.Close)
		creds := func(context.Context) (string, string, error) { return "tok", "usr", nil }
		return &Pushover{URL: srv.URL, Client: srv.Client(), Creds: creds}, &n
	})
}
