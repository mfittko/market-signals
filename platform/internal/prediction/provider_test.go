package prediction

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const answer = `{"model":"jev-test","answers":{"action":{"type":"choice","choice":"long","probabilities":{"long":0.7,"short":0.1,"no_trade":0.2}},"setup_quality":{"type":"score","score":2.5},"trend_confirmed":{"type":"noul","noul":0.9}}}`

func response(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func sample() Request {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	bars := make([]indicator.Candle, 200)
	for i := range bars {
		c := 100 + float64(i)*0.05
		bars[i] = indicator.Candle{Time: start.Add(time.Duration(i) * 5 * time.Minute).Format(iso), Open: c - 0.025, High: c + 0.05, Low: c - 0.05, Close: c, Volume: 100, Forming: i == 199}
	}
	return Request{Key: " k ", Enabled: true, Instrument: "WTICO/USD", Granularity: "M5", Now: start.Add(16*time.Hour + 37*time.Minute + 30*time.Second), LoadCandles: func(context.Context) ([]indicator.Candle, error) { return bars, nil }}
}

func TestNodeContract(t *testing.T) {
	var fixture struct {
		Settings []struct {
			Key     string
			Enabled any
			Active  bool
		}
		Tool, Questions map[string]any
	}
	data, err := os.ReadFile("testdata/tool.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	q := sample()
	q.Key = "\uFEFF k "
	for _, s := range fixture.Settings {
		if Active(s.Key, s.Enabled) != s.Active {
			t.Errorf("opt-in mismatch %+v", s)
		}
	}
	calls := 0
	tr := transport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != "https://api.typesafe.ai/v1/systemone" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer k" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("wrong request")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(body, map[string]any{"model": "jev-latest", "questions": fixture.Questions, "state": fixture.Tool["inputs"]}) {
			t.Fatalf("request: %#v", body)
		}
		return response(200, answer)
	})
	first, err := Predict(t.Context(), tr, q)
	if err != nil || first.Reused || first.Model == nil || *first.Model != "jev-test" || first.Provider != "typesafe-jev" {
		t.Fatalf("%+v %v", first, err)
	}
	q.Latest, q.Reuse, q.LoadCandles = first, true, nil
	q.Now = q.Now.Add(5*time.Minute - time.Millisecond)
	hit, err := Predict(t.Context(), tr, q)
	if err != nil || calls != 1 || first.Reused {
		t.Fatalf("reuse: %d %v", calls, err)
	}
	got, err := json.Marshal(hit.ForTool())
	var decoded map[string]any
	if err != nil || json.Unmarshal(got, &decoded) != nil || !reflect.DeepEqual(decoded, fixture.Tool) {
		t.Fatalf("tool: %s %v", got, err)
	}
}

func TestHourlyRequestOmitsBothTrendBuckets(t *testing.T) {
	q := sample()
	q.Granularity = "H1"
	_, err := Predict(t.Context(), transport(func(r *http.Request) (*http.Response, error) {
		var body struct{ State map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.State["timeframe"] != "1-hour" {
			t.Fatal(body, err)
		}
		for _, k := range []string{"trend_15_minute", "trend_1_hour"} {
			if _, ok := body.State[k]; ok {
				t.Error("unexpected", k)
			}
		}
		return response(200, answer)
	}), q)
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"disabled", ErrDisabled}, {"bom", ErrDisabled}, {"unsupported", ErrUnsupported}, {"empty", ErrNoCandles}, {"short", ErrNoCandles}, {"invalid", ErrStale}, {"stale", ErrStale}, {"load", ErrNoCandles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sample()
			bars, _ := q.LoadCandles(t.Context())
			switch tc.name {
			case "disabled":
				q.Enabled = false
			case "bom":
				q.Key = "\uFEFF"
			case "unsupported":
				q.Granularity = "M7"
			case "empty":
				bars = nil
			case "short":
				bars = bars[190:]
			case "invalid":
				bars[199].Time = "bad"
			case "stale":
				bars[199].Time = q.Now.Add(-10 * time.Minute).Format(iso)
			}
			q.LoadCandles = func(context.Context) ([]indicator.Candle, error) {
				if tc.name == "load" {
					return nil, errors.New("private")
				}
				return bars, nil
			}
			run, err := Predict(t.Context(), transport(func(*http.Request) (*http.Response, error) { t.Fatal("paid call"); return nil, nil }), q)
			if run != nil || err != tc.err {
				t.Fatalf("%v %v", run, err)
			}
		})
	}
}

func TestMissingLoaderAndRecovery(t *testing.T) {
	q := sample()
	calls := 0
	tr := transport(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(200, strings.Repeat(" ", 1<<20)+answer)
		}
		return response(200, answer)
	})
	load := q.LoadCandles
	q.LoadCandles = nil
	if r, err := Predict(t.Context(), tr, q); r != nil || err != ErrNoCandles {
		t.Fatal(r, err)
	}
	bars, _ := load(t.Context())
	bars = bars[185:]
	bars[14].Forming = false
	bars[14].Time = q.Now.Add(-10*time.Minute + time.Millisecond).Format(iso)
	bars[14].Low, bars[14].Close = 90, 90
	q.LoadCandles = func(context.Context) ([]indicator.Candle, error) { return bars, nil }
	if r, err := Predict(t.Context(), tr, q); r != nil || err != ErrAnswer {
		t.Fatal(r, err)
	}
	r, err := Predict(t.Context(), tr, q)
	if err != nil || calls != 2 || r.State["supertrend"] != "bearish, flipped on this bar" || r.State["current_candle"] != "closed" || r.State["trend_1_hour"] != "not enough history" || r.State["volume"] != "unknown" {
		t.Fatal(r, err)
	}
}

func TestReuseMisses(t *testing.T) {
	calls := 0
	tr := transport(func(*http.Request) (*http.Response, error) { calls++; return response(200, answer) })
	q := sample()
	latest, err := Predict(t.Context(), tr, q)
	if err != nil {
		t.Fatal(err)
	}
	q.Latest = latest
	for _, mode := range []string{"fresh", "instrument", "timeframe", "expired"} {
		req := q
		req.Reuse = mode != "fresh"
		switch mode {
		case "instrument":
			req.Instrument = "EUR/USD"
		case "timeframe":
			req.Granularity = "H1"
		case "expired":
			req.Now = req.Now.Add(5 * time.Minute)
		}
		calls = 0
		run, err := Predict(t.Context(), tr, req)
		if err != nil || calls != 1 || run.Reused {
			t.Fatalf("%s %v calls=%d", mode, err, calls)
		}
	}
}

func TestMillisecondBoundaries(t *testing.T) {
	q := sample()
	calls := 0
	tr := transport(func(*http.Request) (*http.Response, error) { calls++; return response(200, answer) })
	q.Reuse = true
	q.Latest = &Run{Instrument: q.Instrument, Granularity: q.Granularity, AskedAt: q.Now.Add(-5*time.Minute + time.Microsecond).Format(time.RFC3339Nano)}
	if run, err := Predict(t.Context(), tr, q); err != nil || run.Reused || calls != 1 {
		t.Errorf("reuse at expiry: %v %v calls=%d", run, err, calls)
	}
	q.Reuse = false
	bars, _ := q.LoadCandles(t.Context())
	bars[199].Time = q.Now.Add(-10*time.Minute + time.Microsecond).Format(time.RFC3339Nano)
	calls = 0
	if run, err := Predict(t.Context(), tr, q); err != ErrStale || run != nil || calls != 0 {
		t.Errorf("stale: %v %v calls=%d", run, err, calls)
	}
}

func TestInvalidAnswers(t *testing.T) {
	for _, pair := range [][2]string{
		{"answers", "ANSWERS"}, {"action", "Action"}, {"type", "Type"}, {"probabilities", "Probabilities"},
		{"setup_quality", "Setup_Quality"}, {"trend_confirmed", "TREND_CONFIRMED"},
		{`"score":`, `"Score":`}, {`"noul":`, `"Noul":`}, {`"choice":`, `"Choice":`},
		{`"choice":"long"`, `"choice":[]`}, {`"answers":`, `"answers":null,"ignored":`},
		{`"jev-test"`, `123`}, {`"type":"choice"`, `"type":"choice","confidence":false`},
		{answer, "private"}, {"choice", "wrong"}, {`"choice":"long"`, `"choice":"buy"`},
		{`"long":0.7`, `"long":null`}, {"0.1", "-1"}, {"0.2", "1.1"}, {`,"no_trade":0.2`, ""},
		{"score", "wrong"}, {"2.5", "5"}, {"2.5", `"2"`}, {"noul", "wrong"}, {"0.9", "null"}, {"0.9", "1.5"},
	} {
		calls := 0
		run, err := Predict(t.Context(), transport(func(*http.Request) (*http.Response, error) {
			calls++
			return response(200, strings.Replace(answer, pair[0], pair[1], 1))
		}), sample())
		if run != nil || err != ErrAnswer || calls != 1 {
			t.Errorf("%v: %v %v calls=%d", pair, run, err, calls)
		}
	}
}

func TestRetryRechecksConsent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, calls := sample(), 0
		q.allowAttempt = func() bool { return calls == 0 }
		run, err := Predict(t.Context(), transport(func(*http.Request) (*http.Response, error) {
			calls++
			return response(429, "")
		}), q)
		if err != ErrDisabled || calls != 1 || run != nil {
			t.Fatal(run, err, calls)
		}
	})
}

func TestAttemptLimits(t *testing.T) {
	for _, mode := range []string{"429", "529", "timeout", "body timeout", "cancel", "network", "401", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				calls := 0
				tr := transport(func(r *http.Request) (*http.Response, error) {
					calls++
					switch mode {
					case "timeout":
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "body timeout":
						return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(context.DeadlineExceeded))}, nil
					case "cancel":
						time.AfterFunc(100*time.Millisecond, cancel)
						return response(429, "private")
					case "network":
						return nil, errors.New("private")
					case "401":
						return response(401, "private")
					case "redirect":
						res, _ := response(307, "private")
						res.Header = http.Header{"Location": {"https://example.invalid/"}}
						return res, nil
					}
					if calls == 1 && mode == "429" {
						return response(429, "private")
					}
					if mode == "529" {
						return response(529, "private")
					}
					return response(200, strings.NewReplacer("0.7", "0", "2.5", "0", "0.9", "0",
						`"type":"choice"`, `"type":"choice","confidence":0`).Replace(answer))
				})
				start := time.Now()
				run, err := Predict(ctx, tr, sample())
				wantCalls, wantDuration := 1, time.Duration(0)
				switch mode {
				case "timeout":
					wantCalls, wantDuration = 2, 10500*time.Millisecond
				case "429", "529", "body timeout":
					wantCalls, wantDuration = 2, 500*time.Millisecond
				case "cancel":
					wantDuration = 100 * time.Millisecond
				}
				if calls != wantCalls || time.Since(start) != wantDuration {
					t.Errorf("calls=%d elapsed=%v", calls, time.Since(start))
				}
				if mode == "429" {
					if err != nil || *run.Quality != 0 || *run.TrendConfirmed != 0 || *run.LatencyMS != 500 ||
						run.Confidence == nil || *run.Confidence != 0 {
						t.Fatalf("%v %v", run, err)
					}
				} else if run != nil || (mode == "cancel" && err != context.Canceled) || (mode != "cancel" && err != ErrProvider) {
					t.Fatalf("%v %v", run, err)
				}
			})
		})
	}
}
