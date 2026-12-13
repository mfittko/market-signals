package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/prediction"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestPredictionRoutes(t *testing.T) {
	e := newStoreEnv(t)
	_, _, forming := m5Store(t, e)
	var calls atomic.Int32
	e.srv.gw.Predictions.Transport = speechStub(func(r *http.Request) *http.Response {
		n := calls.Add(1)
		body := `{"answers":{"action":{"type":"choice","choice":"long","probabilities":{"long":1,"short":0,"no_trade":0}},"setup_quality":{"type":"score","score":3},"trend_confirmed":{"type":"noul","noul":1}}}`
		switch n {
		case 1:
			body = "private"
		case 3:
			body = strings.Replace(body, `"choice":"long"`, `"choice":"no_trade"`, 1)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
	})
	const post = "/api/v1/predict"
	path := filepath.Join(t.TempDir(), "settings.json")
	e.srv.gw.Predictions.SettingsPath = path
	configure := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configure(`{"predictionEnabled":true,"TYPESAFE_API_KEY":"fixture"}`)
	const history = "/api/v1/predictions?instrument=WTICO/USD&granularity=M5"
	const reuse = `{"instrument":"WTICO/USD","granularity":"M5","reuse":true}`
	request := func(method, path, body string, status int) []prediction.Run {
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(w, r)
		if w.Code != status || strings.Contains(w.Body.String(), "private") {
			t.Errorf("%s %s %s: %d %s", method, path, body, w.Code, w.Body)
		}
		if status != 200 {
			return nil
		}
		var result struct {
			Prediction  prediction.Run
			Predictions []prediction.Run
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Error(err)
		}
		if method == "POST" {
			return []prediction.Run{result.Prediction}
		}
		return result.Predictions
	}
	request("GET", post, "", 405)
	request("POST", post, reuse, 409)
	if _, _, err := settings.Write(t.Context(), e.st.DB, settings.FromImport, map[string]any{"predictionEnabled": "1", "TYPESAFE_API_KEY": "fixture"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"", "null", reuse + "{}", strings.Replace(reuse, "true", "null", 1),
		strings.Replace(reuse, "true", "1", 1), strings.Replace(reuse, "reuse", "reUse", 1),
		strings.Replace(reuse, "M5", "M7", 1), strings.Replace(reuse, "WTICO/USD", "?", 1)} {
		request("POST", post, body, 400)
	}
	request("GET", "/api/v1/predictions", "", 400)
	request("POST", post, strings.Replace(reuse, "M5", "H1", 1), 404)
	e.bars(t, "H1", time.Hour, 20, testNow().Add(-150*time.Minute))
	e.upFail.Store(true) // no live tail to refresh the stale H1 window
	request("POST", post, strings.Replace(reuse, "M5", "H1", 1), 503)
	e.upFail.Store(false)
	if calls.Load() != 0 {
		t.Fatal("paid before validation")
	}
	request("POST", post, reuse, 502)
	if runs := request("GET", history, "", 200); runs == nil || len(runs) != 0 {
		t.Fatal(runs)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			p := request("POST", post, reuse, 200)[0]
			if p.ID != 1 || !p.Forming || p.Price == nil || *p.Price != forming.Close {
				t.Error(p)
			}
		})
	}
	wg.Wait()
	if !request("POST", post, reuse, 200)[0].Reused || calls.Load() != 2 {
		t.Fatal("duplicate provider call", calls.Load())
	}
	if p := request("POST", post, `{"instrument":"WTICO/USD","granularity":"M5"}`, 200)[0]; p.ID != 2 || p.Reused || calls.Load() != 3 {
		t.Fatal(p)
	}
	for suffix, want := range map[string][]int64{"": {2, 1}, "&limit=1": {2}, "&directional=1": {1}} {
		runs := request("GET", history+suffix, "", 200)
		if len(runs) != len(want) {
			t.Fatal(runs)
		}
		for i, id := range want {
			if runs[i].ID != id {
				t.Fatal(runs)
			}
		}
	}
	if runs := request("GET", strings.Replace(history, "M5", "M1", 1), "", 200); len(runs) != 0 || calls.Load() != 3 {
		t.Fatal(runs)
	}
	for _, cfg := range []string{
		`{"predictionEnabled":false,"TYPESAFE_API_KEY":"fixture"}`,
		`{"predictionEnabled":true}`,
		`{"predictionEnabled":true,"TYPESAFE_API_KEY":"rotated"}`,
		`{"predictionEnabled":true,"TYPESAFE_API_KEY":"fixture"`,
	} {
		configure(cfg)
		request("POST", post, strings.Replace(reuse, "true", "false", 1), 409)
	}
	e.srv.gw.Predictions.SettingsPath = path + ".missing"
	request("POST", post, strings.Replace(reuse, "true", "false", 1), 409)
	if calls.Load() != 3 {
		t.Fatal("paid after settings changed")
	}
	if _, err := e.st.DB.Exec("DROP TABLE predictions"); err != nil {
		t.Fatal(err)
	}
	request("POST", post, reuse, 500)
	request("GET", history, "", 500)
	if calls.Load() != 3 {
		t.Fatal("paid on a failed reuse lookup")
	}
}
