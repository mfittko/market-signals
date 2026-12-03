package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestAlertDeliveriesReadsOneAlertByQueryID(t *testing.T) {
	api := settingsServer(t)
	const id = "WTICO/USD|M5|2026-09-30T10:00:00Z|supertrend-flip"
	if _, err := testutil.Pool(t).Exec(context.Background(), `INSERT INTO alert_deliveries (alert_id, adapter, event, status, attempts, last_error)
		VALUES ($1, 'pushover', '{}', 'failed', 3, 'pushover: HTTP 400: bad'), ($1, 'browser', '{}', 'sent', 1, NULL)`, id); err != nil {
		t.Fatal(err)
	}
	code, out := call(t, "GET", api+"/alert-deliveries?alert="+url.QueryEscape(id), "", "", nil)
	ds, _ := out["deliveries"].([]any)
	if code != http.StatusOK || out["alert"] != id || len(ds) != 2 {
		t.Fatal(code, out)
	}
	want := []map[string]any{
		{"adapter": "browser", "status": "sent", "attempts": float64(1), "lastError": ""},
		{"adapter": "pushover", "status": "failed", "attempts": float64(3), "lastError": "pushover: HTTP 400: bad"},
	}
	for i, w := range want {
		got, _ := ds[i].(map[string]any)
		for k, v := range w {
			if got[k] != v {
				t.Errorf("delivery %d %s: got %v, want %v", i, k, got[k], v)
			}
		}
	}
	if code, out := call(t, "GET", api+"/alert-deliveries?alert="+url.QueryEscape("XAU/USD|H1|2026-09-30T10:00:00Z|x"), "", "", nil); code != http.StatusNotFound || out["error"] != "not found" {
		t.Fatal("unknown id:", code, out)
	}
	if code, out := call(t, "GET", api+"/alert-deliveries", "", "", nil); code != http.StatusBadRequest || out["error"] != "alert is required" {
		t.Fatal("no id:", code, out)
	}
	req, _ := http.NewRequest("GET", api+"/alert-deliveries?alert="+url.QueryEscape(id), nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatal("foreign host:", resp.StatusCode)
	}
}
