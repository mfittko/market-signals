package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/queue"
)

func contractHeader(t *testing.T, method, url string, host string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("X-MS-Contract")
}

func TestPilotResponsesCarryTheContractVersion(t *testing.T) {
	hs, st := setup(t)
	res, err := st.Ingest(context.Background(), queue.IngestInput{IdemKey: "contract1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: json.RawMessage(`{"close":1}`)})
	if err != nil || len(res.Runs) != 1 {
		t.Fatal(err, res)
	}
	for _, path := range []string{"/api/v1/desk", "/api/v1/runs/" + strconv.FormatInt(res.Runs[0].RunID, 10)} {
		if code, v := contractHeader(t, "GET", hs.URL+path, ""); code != http.StatusOK || v != "1" {
			t.Errorf("%s: got %d with X-MS-Contract %q, want 200 with 1", path, code, v)
		}
	}
}

// The header is set outside every guard, so even a refusal tells the console which contract it speaks.
func TestRefusalsCarryTheContractVersion(t *testing.T) {
	hs := httptest.NewServer(New(Config{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(hs.Close)
	if code, v := contractHeader(t, "GET", hs.URL+"/api/v1/desk", "evil.example"); code != http.StatusForbidden || v != "1" {
		t.Fatalf("foreign host: got %d with X-MS-Contract %q, want 403 with 1", code, v)
	}
}
