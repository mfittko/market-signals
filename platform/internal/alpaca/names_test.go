package alpaca

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func listed(ticker, name, exchange string) string {
	return fmt.Sprintf(`{"class":"us_equity","exchange":%q,"symbol":%q,"name":%q,"status":"active"}`, exchange, ticker, name)
}

var cola = []string{
	listed("ARCA", "Arca Coca Bottling Common Stock", "NYSE"),
	listed("COLA", "Coca Growth ETF", "NYSEARCA"),
	listed("COKE", "Coca-Cola Consolidated, Inc. Common Stock", "NASDAQ"),
	listed("KO", "Coca-Cola Company (The) Common Stock", "NYSE"),
	listed("AAPL", "Apple Inc. Common Stock", "NASDAQ"),
}

func listOf(assets ...string) string { return "[" + strings.Join(assets, ",") + "]" }

// nameService is the fake service. It counts the requests, and answer can change between two loads.
type nameService struct {
	calls  atomic.Int32
	answer network
}

func (s *nameService) RoundTrip(r *http.Request) (*http.Response, error) {
	s.calls.Add(1)
	return s.answer(r)
}

func answers(status int, body string) network {
	return func(*http.Request) (*http.Response, error) { return reply(status, body, nil), nil }
}

func tickers(m NameMatches) string {
	out := []string{}
	for _, match := range m.Matches {
		out = append(out, match.Ticker)
	}
	return strings.Join(out, " ")
}

func TestTenSearchesAtOnceCauseOneLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := make(chan struct{})
		s := &nameService{answer: func(r *http.Request) (*http.Response, error) {
			if want := "https://paper-api.alpaca.markets/v2/assets?status=active&asset_class=us_equity&exchange=AMEX,ARCA,BATS,NYSE,NASDAQ,NYSEARCA,TXSE"; r.Method != "GET" || r.URL.String() != want {
				t.Errorf("%s %s", r.Method, r.URL)
			}
			<-held
			return reply(200, listOf(cola...), nil), nil
		}}
		var n Names
		start := time.Now()
		for range 10 {
			go func() {
				if got := n.Find(key, s, "coca"); got.State != "loading" || got.Matches == nil || len(got.Matches) != 0 || got.LoadedAt != nil {
					t.Errorf("during the load: %+v", got)
				}
			}()
		}
		synctest.Wait()
		if s.calls.Load() != 1 || time.Since(start) != 0 {
			t.Errorf("%d requests, answered after %s", s.calls.Load(), time.Since(start))
		}
		close(held)
		synctest.Wait()

		check := func(when string, wantCalls int32) {
			t.Helper()
			if got := n.Find(key, s, "coca"); got.State != "ready" || tickers(got) != "KO COKE ARCA COLA" || !got.LoadedAt.Equal(start) {
				t.Errorf("%s: %+v", when, got)
			}
			synctest.Wait()
			if got := s.calls.Load(); got != wantCalls {
				t.Errorf("%s: %d requests, want %d", when, got, wantCalls)
			}
		}
		check("after the load", 1)
		time.Sleep(24*time.Hour - time.Second)
		check("before 24 hours", 1)
		// the old list answers during the next load and after its failure
		s.answer = answers(500, "")
		time.Sleep(time.Second)
		check("after 24 hours", 2)
		time.Sleep(time.Minute - time.Second)
		check("before one minute", 2)
		s.answer = answers(200, listOf(cola[4]))
		time.Sleep(time.Second)
		check("after one minute", 3)
		if got := n.Find(key, s, "coca"); got.State != "ready" || tickers(got) != "" || !got.LoadedAt.After(start) {
			t.Errorf("after the new list: %+v", got)
		}
	})
}

// The clock of synctest has no monotonic reading, so this test uses the real one.
func TestTheNextLoadCountsTheSleepOfTheMac(t *testing.T) {
	for status, wait := range map[int]time.Duration{200: 24 * time.Hour, 500: time.Minute} {
		var n Names
		n.load(key, answers(status, listOf(cola...)))
		if n.next != n.next.Round(0) || time.Until(n.next) > wait || time.Until(n.next) < wait-10*time.Second {
			t.Errorf("after the status %d the next load is at %s", status, n.next)
		}
	}
}

func TestTheMatchesHaveTheOrderOfTheSearch(t *testing.T) {
	many := append([]string{}, cola...)
	for i := range 9 {
		many = append(many, listed("M"+string(rune('A'+i)), "Many Words Inc. Class A Common Stock", "TXSE"),
			listed("N"+string(rune('A'+i)), "Later Micro Inc. Common Stock", "NYSE"))
	}
	many = append(many, listed("MSFT", "Microsoft Corporation Common Stock", "NASDAQ"), listed("MICF", "Micro Growth ETF", "NYSEARCA"),
		listed("ZZ", "Coke Ovens Inc. Common Stock", "NYSE"))
	for text, want := range map[string]string{
		// a name that starts with the text comes before each later whole word, and a ticker before both
		"micro": "MSFT NA NB NC ND NE NF NG", "coke": "COKE ZZ KO", "mic": "MICF MSFT NA NB NC ND NE NF",
		"Apple Inc. Common Stock": "AAPL", "Microsoft Corporation Common Stock": "MSFT",
		"coca": "KO COKE ARCA COLA", "iphone": "AAPL", "aapl": "AAPL", "many": "MA MB MC MD ME MF MG MH", "common": "", "class a": "", "etf": "COLA MICF", "stock": "",
	} {
		synctest.Test(t, func(t *testing.T) {
			var n Names
			n.Find(key, answers(200, listOf(many...)), text)
			synctest.Wait()
			if got := n.Find(key, nil, text); got.State != "ready" || tickers(got) != want {
				t.Errorf("%q finds %+v, want %s", text, got, want)
			} else if text == "coca" && got.Matches[0] != (NameMatch{"KO", "Coca-Cola Company (The) Common Stock", "NYSE"}) {
				t.Errorf("the first match is %+v", got.Matches[0])
			}
		})
	}
}

func TestAnAssetThatCannotBeAddedNeverShows(t *testing.T) {
	good := listed("GOOD", "Zeta Good Common Stock", "NYSE")
	with := func(old, new string) string { return strings.Replace(listed("BAD", "Zeta Bad", "NYSE"), old, new, 1) }
	for name, bad := range map[string]string{
		"inactive": with(`"active"`, `"inactive"`), "no status": with(`"active"`, `null`), "a coin": with("us_equity", "crypto"), "no class": with("us_equity", ""),
		"over the counter": with("NYSE", "OTC"), "no exchange": with("NYSE", ""), "an exchange with a sign": with("NYSE", "NY-SE"),
		"an empty name": with("Zeta Bad", ""), "a name of spaces": with("Zeta Bad", "  "), "a name with a control sign": with("Zeta Bad", `Zeta\u0007`), "a name that turns the text": with("Zeta Bad", `Zeta \u202e`),
		"a long ticker": with("BAD", "ZETABAD"), "a small ticker": with("BAD", "bad"), "a ticker with a slash": with("BAD", "ZETA/USD"), "no ticker": with("BAD", ""), "null": `null`,
		"a ticker that is in the list already": listed("GOOD", "Zeta Bad", "NASDAQ"),
	} {
		synctest.Test(t, func(t *testing.T) {
			var n Names
			n.Find(key, answers(200, listOf(good, bad)), "zeta")
			synctest.Wait()
			if got := n.Find(key, nil, "zeta"); got.State != "ready" || tickers(got) != "GOOD" || got.Matches[0].Exchange != "NYSE" {
				t.Errorf("%s: %+v", name, got)
			}
			if got := n.Find(key, nil, "bad"); tickers(got) != "" {
				t.Errorf("%s shows: %+v", name, got)
			}
		})
	}
}

func TestAnUnusableListIsAFailure(t *testing.T) {
	good := listOf(cola...)
	pad := func(size int) string { return good + strings.Repeat(" ", size-len(good)) }
	for name, c := range map[string]struct {
		answer network
		after  time.Duration
		state  string
	}{
		"16 MB":             {answers(200, pad(16<<20)), 0, "ready"},
		"above 16 MB":       {answers(200, pad(16<<20+1)), 0, "failed"},
		"broken JSON":       {answers(200, good[:len(good)-1]), 0, "failed"},
		"one object":        {answers(200, cola[0]), 0, "failed"},
		"null":              {answers(200, "null"), 0, "failed"},
		"no asset":          {answers(200, "[]"), 0, "failed"},
		"no usable asset":   {answers(200, `[{}]`), 0, "failed"},
		"the key in a name": {answers(200, listOf(cola[0], listed("KEY", key.Secret, "NYSE"))), 0, "failed"},
		"a refused key":     {answers(401, good), 0, "failed"},
		"too many requests": {answers(429, good), 0, "failed"},
		"an answer after 29 s": {func(r *http.Request) (*http.Response, error) {
			time.Sleep(29 * time.Second)
			return reply(200, good, nil), nil
		}, 29 * time.Second, "ready"},
		"no answer": {func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() }, 30 * time.Second, "failed"},
		"no body": {func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: slowBody{r}}, nil
		}, 30 * time.Second, "failed"},
	} {
		synctest.Test(t, func(t *testing.T) {
			var n Names
			n.Find(key, c.answer, "coca")
			if c.after > 0 {
				time.Sleep(c.after - time.Millisecond)
				if got := n.Find(key, c.answer, "coca"); got.State != "loading" {
					t.Errorf("%s: %s before %s", name, got.State, c.after)
				}
				time.Sleep(time.Millisecond)
			}
			synctest.Wait()
			got := n.Find(key, nil, "coca")
			if got.State != c.state || (c.state == "ready") != (len(got.Matches) == 4 && got.LoadedAt != nil) {
				t.Errorf("%s: %+v, want %s", name, got, c.state)
			}
			// the exact ticker asks with its own request
			exact := func(*http.Request) (*http.Response, error) { return reply(200, cola[3], nil), nil }
			if a, err := ReadAsset(t.Context(), key, network(exact), "KO"); err != nil || a.Ticker != "KO" {
				t.Errorf("%s: the exact ticker gives %+v, %v", name, a, err)
			}
		})
	}
}

// BenchmarkReadNames reads a list of the expected size, with the comparison of each field with the key.
func BenchmarkReadNames(b *testing.B) {
	rows := make([]string, 13_000)
	for i := range rows {
		ticker := string([]byte{byte('A' + i/676%26), byte('A' + i/26%26), byte('A' + i%26), byte('A' + i/17576%26)})
		rows[i] = strings.Replace(listed(ticker, fmt.Sprintf("Made-up Company %d Inc. Common Stock", i), "NYSE"), "{", `{"note":"`+strings.Repeat("x", 300)+`",`, 1)
	}
	body := listOf(rows...)
	b.SetBytes(int64(len(body)))
	service := network(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for b.Loop() {
		if list, err := readNames(key, service); err != nil || len(list.index) != len(rows) {
			b.Fatal(err)
		}
	}
}
