package marketdata

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// keyBox is the stored key of a test, which can change between two requests.
type keyBox struct {
	id, secret string
	err        error
}

func (k *keyBox) read(context.Context) (string, string, error) { return k.id, k.secret, k.err }

func alpacaSource(f *alpacaFake) (*AlpacaSource, *keyBox) {
	k := &keyBox{id: "fake-id", secret: "fake-secret"}
	return NewAlpacaSource(k.read, f, slog.New(slog.DiscardHandler)), k
}

var spyFund = Instrument{Symbol: "ALP/SPY", ProviderSymbol: "SPY", Kind: "etf"}

// wantState compares the state and its reason, which is empty for a source that works.
func wantState(t *testing.T, s *AlpacaSource, state, reason string) SourceState {
	t.Helper()
	got, err := s.State(t.Context())
	shown := ""
	if got.Reason != nil {
		shown = *got.Reason
	}
	if err != nil || got.State != state || shown != reason || got.ID != "alpaca" || got.Delay != 0 {
		t.Errorf("state %+v with the reason %q, %v, want %s %q", got, shown, err, state, reason)
	}
	return got
}

func TestAlpacaSourceAnswersAsASource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: alpacaOK}
		s, _ := alpacaSource(f)
		if d, known := s.Delay("etf"); d != 0 || !known || s.Info().QuoteEvery != 10*time.Second || s.Info().Prefix != "ALP" {
			t.Errorf("delay %v %v, info %+v", d, known, s.Info())
		}
		p, err := s.Quote(t.Context(), spyFund)
		if err != nil || p.Time != "2026-12-29T15:00:00.5Z" || p.Mid != 500.5 || *p.Bid != 500 || *p.Ask != 501 || *p.Spread != 1 {
			t.Errorf("price %+v, %v", p, err)
		}
		f.answer = func(int, *http.Request) (*http.Response, error) {
			return alpacaAnswer(200, strings.Replace(alpacaSnapshot, `"bp":500`, `"bp":0`, 1)), nil
		}
		if p, err = s.Quote(t.Context(), spyFund); err != nil || p.Time != "2026-12-29T14:59:00Z" || p.Mid != 499 || p.Bid != nil || p.Ask != nil || p.Spread != nil {
			t.Errorf("last trade %+v, %v", p, err)
		}

		f.answer = func(int, *http.Request) (*http.Response, error) {
			return alpacaAnswer(200, `{"bars":{"SPY":[{"t":"1999-12-31T14:00:00Z","o":1,"h":1,"l":1,"c":1,"v":1}]},"next_page_token":null}`), nil
		}
		bars, err := s.Bars(t.Context(), spyFund, "M5", 7, time.Now().Add(-time.Hour))
		if err != nil || len(bars) != 1 || bars[0].Complete {
			t.Errorf("bars %+v, %v", bars, err)
		}
		q := f.seen[2].URL.Query() // the clock of synctest starts at 2000-01-01
		if q.Get("feed") != "iex" || q.Get("start") != "1999-12-31T23:00:00Z" || q.Get("end") != "2000-01-01T00:00:00Z" {
			t.Errorf("request %v", q)
		}

		f.answer = func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(404, alpacaMark), nil }
		_, err = s.Quote(t.Context(), spyFund)
		if want := (SourceError{Reason: "bad_answer", RetryAt: time.Now().Add(time.Minute)}); err != want {
			t.Errorf("fault %#v, want %#v", err, want)
		}
	})
}

func TestAlpacaSourceFollowsTheStoredKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{}
		s, key := alpacaSource(f)
		key.id, key.secret = "", ""
		wantState(t, s, "off", "no_key")
		if _, err := s.Quote(t.Context(), spyFund); err != (SourceError{Reason: "no_key"}) {
			t.Errorf("price without a key: %v", err)
		}
		if _, err := s.Bars(t.Context(), spyFund, "M5", 1, time.Now()); err != (SourceError{Reason: "no_key"}) {
			t.Errorf("bars without a key: %v", err)
		}
		if f.count() != 0 {
			t.Fatalf("%d requests without a key", f.count())
		}
		for i, c := range []struct {
			id            string
			status        int
			state, reason string
		}{
			{"first", 401, "fault", "key_refused"},
			{"second", 200, "ok", ""},
			{"third", 403, "fault", "key_refused"},
		} {
			key.id, key.secret = c.id, "s"
			f.answer = func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(c.status, alpacaSnapshot), nil }
			wantState(t, s, c.state, c.reason)
			if f.count() != i+1 || f.seen[i].Header.Get("APCA-API-KEY-ID") != c.id {
				t.Fatalf("key %s: %d requests, the last with the key %s", c.id, f.count(), f.seen[len(f.seen)-1].Header.Get("APCA-API-KEY-ID"))
			}
		}
		key.id = ""
		wantState(t, s, "off", "no_key")
		key.err = errors.New("disk")
		if _, err := s.State(t.Context()); err != key.err {
			t.Errorf("a failed read of the key: %v", err)
		}
		if f.count() != 3 {
			t.Errorf("%d requests, want 3", f.count())
		}
	})
}

func TestAlpacaStateIsTheNewestResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(time.Second)
			return alpacaAnswer(200, alpacaSnapshot), nil
		}}
		s, _ := alpacaSource(f)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() { wantState(t, s, "ok", "") })
		}
		wg.Wait()
		if f.count() != 1 {
			t.Fatalf("%d first prices, want 1", f.count())
		}
		began := time.Now()
		time.Sleep(time.Hour)
		if got := wantState(t, s, "ok", ""); f.count() != 1 || !got.Since.Equal(began) {
			t.Errorf("an hour later: %d requests, since %v, want %v", f.count(), got.Since, began)
		}

		// after the fault of another fund, the state asks SPY, and the repetition during the pause of this fund changes nothing
		f.answer = func(_ int, r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("symbols") == "GLD" {
				return alpacaAnswer(422, alpacaMark), nil
			}
			return alpacaAnswer(200, alpacaSnapshot), nil
		}
		gold := Instrument{ProviderSymbol: "GLD"}
		_, _ = s.Quote(t.Context(), gold)
		wantState(t, s, "ok", "")
		time.Sleep(time.Second)
		_, _ = s.Quote(t.Context(), gold)
		wantState(t, s, "ok", "")
		if f.count() != 3 {
			t.Errorf("%d requests, want 3", f.count())
		}
		// a timeframe that the client does not have is no fault of the source
		if _, err := s.Bars(t.Context(), spyFund, "H1", 1, time.Now()); err != (SourceError{Reason: "bad_answer"}) {
			t.Errorf("H1: %v", err)
		}
		wantState(t, s, "ok", "")
	})
}

func TestTheFaultOfOneStockIsNoFaultOfTheSource(t *testing.T) {
	quote := func(t *testing.T, s *AlpacaSource, ticker, reason string) {
		t.Helper()
		_, err := s.Quote(t.Context(), Instrument{ProviderSymbol: ticker})
		if e, _ := errors.AsType[SourceError](err); e.Reason != reason || reason == "" && err != nil {
			t.Errorf("%s: %v, want the reason %q", ticker, err, reason)
		}
	}
	for _, c := range []struct {
		status       int
		body, reason string
	}{{200, `{}`, "unknown_symbol"}, {200, `{"AAPL":{}}`, "bad_answer"}, {400, "", "bad_answer"}, {403, "", "key_refused"}, {500, "", "server_error"}} {
		synctest.Test(t, func(t *testing.T) {
			bad := map[string]bool{"AAPL": true}
			f := &alpacaFake{answer: func(_ int, r *http.Request) (*http.Response, error) {
				ticker := r.URL.Query().Get("symbols")
				if bad[ticker] {
					return alpacaAnswer(c.status, c.body), nil
				}
				return alpacaAnswer(200, strings.Replace(alpacaSnapshot, "SPY", ticker, 1)), nil
			}}
			s, _ := alpacaSource(f)
			for range 3 { // the second round begins in the pause of the stock, and the third one after it
				quote(t, s, "AAPL", c.reason)
				wantState(t, s, "ok", "")
				for _, ticker := range alpacaTickers {
					quote(t, s, ticker, "")
				}
				quote(t, s, "AAPL", c.reason)
				wantState(t, s, "ok", "")
				time.Sleep(35 * time.Second)
			}
			// the fault of SPY counts, also when a good answer and the fault of the stock came after it
			time.Sleep(time.Minute)
			bad["SPY"] = true
			spyReason := c.reason
			if c.body == `{"AAPL":{}}` {
				spyReason = "unknown_symbol"
			}
			quote(t, s, "SPY", spyReason)
			wantState(t, s, "fault", spyReason)
			quote(t, s, "GLD", "")
			quote(t, s, "AAPL", c.reason)
			wantState(t, s, "fault", spyReason)
		})
	}
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(401, ""), nil }}
		s, _ := alpacaSource(f)
		for range 20 { // 200 seconds
			for _, ticker := range append([]string{"AAPL"}, alpacaTickers...) {
				quote(t, s, ticker, "key_refused")
				wantState(t, s, "fault", "key_refused")
			}
			time.Sleep(10 * time.Second)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{}
		s, _ := alpacaSource(f)
		quote(t, s, "AAPL", "timeout")
		for _, ticker := range alpacaTickers {
			quote(t, s, ticker, "timeout")
		}
		wantState(t, s, "fault", "timeout")
		if f.count() != 1 {
			t.Errorf("%d requests, want 1", f.count())
		}
	})
}

// The fault of another ticker can clear the good result of SPY before State reads it.
func TestAGoodAnswerOfSPYCountsAlsoWithoutAStoredResult(t *testing.T) {
	s, k := alpacaSource(&alpacaFake{})
	spy := &alpacaCall{done: make(chan struct{})}
	close(spy.done)
	s.running[alpacaCallID{alpacaKey{k.id, k.secret}, "price SPY"}] = spy
	if got := wantState(t, s, "ok", ""); got.Since == nil || got.Since.IsZero() {
		t.Errorf("since %v, want the time of the answer", got.Since)
	}
}

func TestAlpacaStateAsksAgainOneMinuteAfterAFault(t *testing.T) {
	for reason, answer := range map[string]func(int, *http.Request) (*http.Response, error){
		"key_refused":  func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(401, ""), nil },
		"server_error": func(int, *http.Request) (*http.Response, error) { return alpacaAnswer(500, ""), nil },
		"unreachable":  func(int, *http.Request) (*http.Response, error) { return nil, errors.New(alpacaMark) },
		"limit_reached": func(int, *http.Request) (*http.Response, error) {
			return alpacaAnswer(429, ""), nil // without a reset time, the next full minute counts
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			f := &alpacaFake{answer: answer}
			s, _ := alpacaSource(f)
			wantState(t, s, "fault", reason)
			time.Sleep(time.Minute - time.Nanosecond)
			wantState(t, s, "fault", reason)
			if f.count() != 1 {
				t.Errorf("%s: %d requests within a minute", reason, f.count())
			}
			f.answer = alpacaOK
			time.Sleep(time.Nanosecond)
			wantState(t, s, "ok", "")
		})
	}
}

// Each caller gives up after a second, as a route does. The service still gets its pause, and one request serves all.
func TestAHangingAlpacaPausesAlthoughEachCallerGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{}
		s, _ := alpacaSource(f)
		start := time.Now()
		for time.Since(start) < 69*time.Second {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			begin := time.Now()
			_, err := s.Quote(ctx, spyFund)
			took, stored := time.Since(begin), time.Since(start) > 11*time.Second
			if e, isFault := errors.AsType[SourceError](err); stored && (!isFault || e.Reason != "timeout" || took != 0) || !stored && took > time.Second {
				t.Errorf("after %v: %v in %v", begin.Sub(start), err, took)
			}
			cancel()
			time.Sleep(time.Second)
		}
		if f.count() != 1 {
			t.Errorf("%d requests to a service that hangs, want 1", f.count())
		}
		wantState(t, s, "fault", "timeout")
	})
}

func TestAForgottenCallFailsAndTheNextOneAsksAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: func(int, *http.Request) (*http.Response, error) {
			time.Sleep(2 * time.Second)
			return alpacaAnswer(200, alpacaSnapshot), nil
		}}
		s, _ := alpacaSource(f)
		var forgotten, next error
		var wg sync.WaitGroup
		wg.Go(func() { _, forgotten = s.Quote(t.Context(), spyFund) })
		synctest.Wait()
		s.Forget("AAPL") // another instrument changes nothing
		s.Forget("SPY")
		wg.Go(func() { _, next = s.Quote(t.Context(), spyFund) })
		wg.Wait()
		if e, _ := errors.AsType[SourceError](forgotten); e.Reason != "unknown_symbol" || next != nil || f.count() != 2 {
			t.Errorf("the forgotten call: %v, the next one: %v, %d requests", forgotten, next, f.count())
		}
		wantState(t, s, "ok", "")

		wg.Go(func() { _, next = s.Quote(t.Context(), spyFund) })
		synctest.Wait()
		s.Forget("AAPL")
		wg.Wait()
		if next != nil {
			t.Errorf("a call of SPY after the removal of AAPL: %v", next)
		}
	})
}

func TestTheResultOfAReplacedKeyIsNoState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &alpacaFake{answer: func(_ int, r *http.Request) (*http.Response, error) {
			if r.Header.Get("APCA-API-KEY-ID") == "old" {
				time.Sleep(3 * time.Second)
				return alpacaAnswer(401, ""), nil
			}
			return alpacaAnswer(200, alpacaSnapshot), nil
		}}
		s, key := alpacaSource(f)
		key.id = "old"
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = s.Quote(t.Context(), spyFund) })
		synctest.Wait()
		key.id = "new"
		wantState(t, s, "ok", "")
		wg.Wait()
		wantState(t, s, "ok", "")
		if f.count() != 2 {
			t.Errorf("%d requests, want 2", f.count())
		}
	})
}
