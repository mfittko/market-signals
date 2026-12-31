package alpaca

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// network is the fake service. It stands behind the address guard, as the real network does.
type network func(*http.Request) (*http.Response, error)

func (f network) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string, hdr http.Header) *http.Response {
	return &http.Response{StatusCode: status, Header: hdr, Body: io.NopCloser(strings.NewReader(body))}
}

const (
	accountID = "11111111-2222-3333-4444-555555555555" // secret-scan:allow an invented id
	full      = `{"id":"` + accountID + `","account_number":"TEST12345","status":"ACTIVE","currency":"USD","equity":"100000.12"}`
)

var key = Key{ID: "invented-key-id", Secret: "invented-secret"}

// realHost is the host of real orders. It is built from parts, because no file may hold it.
var realHost = "api." + "alpaca.markets"

func TestTheGuardRefusesEveryOtherAddressBeforeTheNetwork(t *testing.T) {
	calls := 0
	g := guard{network(func(*http.Request) (*http.Response, error) { calls++; return reply(200, "", nil), nil })}
	for _, url := range []string{"https://" + realHost + "/v2/account", "https://paper-api.alpaca.markets:444/v2/account", "http://paper-api.alpaca.markets/v2/account",
		"https://paper-api.alpaca.markets.invalid/v2/account", "https://other.invalid/v2/account"} {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.RoundTrip(req); err == nil || calls != 0 {
			t.Fatalf("%s: err %v, %d calls", url, err, calls)
		}
	}
	req, _ := http.NewRequest("GET", "https://paper-api.alpaca.markets/v2/account", nil)
	if _, err := g.RoundTrip(req); err != nil || calls != 1 {
		t.Fatalf("the test address: err %v, %d calls", err, calls)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	for _, to := range []string{"https://other.invalid/", "https://" + realHost + "/v2/account", "https://paper-api.alpaca.markets/v2/other", "/v2/other", "%zz"} {
		for _, status := range []int{301, 302, 303, 307, 308} {
			calls := 0
			_, err := ReadAccount(t.Context(), key, network(func(*http.Request) (*http.Response, error) {
				calls++
				return reply(status, full, http.Header{"Location": {to}}), nil
			}))
			if err != ErrUnreachable || calls != 1 {
				t.Errorf("%d to %s: err %v, %d requests", status, to, err, calls)
			}
		}
	}
}

func TestTheOwnNetworkHasNoProxyAndChecksTLS(t *testing.T) {
	c := newClient(nil)
	own, ok := c.Transport.(guard).next.(*http.Transport)
	if !ok || own.Proxy != nil || own.TLSClientConfig != nil && own.TLSClientConfig.InsecureSkipVerify || own.DialTLSContext != nil {
		t.Fatalf("the own network is %+v", c.Transport)
	}
	if c.Timeout != 10*time.Second {
		t.Fatalf("a request ends after %s", c.Timeout)
	}
}

func TestReadAccountSendsTheKeyToTheTestAddress(t *testing.T) {
	got, err := ReadAccount(t.Context(), key, network(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.String() != "https://paper-api.alpaca.markets/v2/account" ||
			r.Header.Get("APCA-API-KEY-ID") != key.ID || r.Header.Get("APCA-API-SECRET-KEY") != key.Secret {
			t.Errorf("%s %s with %d headers", r.Method, r.URL, len(r.Header))
		}
		return reply(200, full, nil), nil
	}))
	if want := (Account{ID: accountID, Number: "TEST12345", Status: "ACTIVE", Currency: "USD", Value: "100000.12"}); err != nil || got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, body := range []string{`{"id":"` + accountID + `","status":"PAPER_ONLY"}`, `{"id":"` + accountID + `","status":"PAPER_ONLY","account_number":null,"currency":"","equity":null}`} {
		got, err := ReadAccount(t.Context(), key, network(func(*http.Request) (*http.Response, error) { return reply(200, body, nil), nil }))
		if want := (Account{ID: accountID, Status: "PAPER_ONLY"}); err != nil || got != want {
			t.Errorf("%s: got %+v, %v", body, got, err)
		}
	}
}

func TestReadAccountAcceptsNoOtherAnswer(t *testing.T) {
	with := func(old, new string) string { return strings.Replace(full, old, new, 1) }
	for name, c := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"401": {401, full, ErrKeyRefused}, "403": {403, full, ErrKeyRefused}, "429": {429, full, ErrTooManyRequests}, "500": {500, full, ErrUnreachable}, "201": {201, full, ErrUnreachable},
		"empty object":         {200, `{}`, ErrUnreachable},
		"empty id":             {200, with(accountID, ""), ErrUnreachable},
		"id in another form":   {200, with(accountID, "account-1"), ErrUnreachable},
		"id with more text":    {200, with(accountID, accountID+"0"), ErrUnreachable},
		"broken JSON":          {200, `{"id":`, ErrUnreachable},
		"trailing data":        {200, full + `{}`, ErrUnreachable},
		"no status":            {200, with("ACTIVE", ""), ErrUnreachable},
		"status with a space":  {200, with("ACTIVE", "ACTIVE NOW"), ErrUnreachable},
		"long status":          {200, with("ACTIVE", strings.Repeat("A", 41)), ErrUnreachable},
		"currency with a sign": {200, with("USD", "<b>"), ErrUnreachable},
		"value with exponent":  {200, with("100000.12", "1e9"), ErrUnreachable},
		"value as a number":    {200, with(`"100000.12"`, "100000.12"), ErrUnreachable},
		"number with a sign":   {200, with("TEST12345", "TEST-12345"), ErrUnreachable},
		"long number":          {200, with("TEST12345", strings.Repeat("1", 41)), ErrUnreachable},
		"above 64 KB":          {200, full + strings.Repeat(" ", 64<<10), ErrUnreachable},
	} {
		got, err := ReadAccount(t.Context(), key, network(func(*http.Request) (*http.Response, error) { return reply(c.status, c.body, nil), nil }))
		if err != c.want || got != (Account{}) {
			t.Errorf("%s: got %+v, %v, want %v", name, got, err, c.want)
		}
	}
	limit := full + strings.Repeat(" ", 64<<10-len(full))
	if _, err := ReadAccount(t.Context(), key, network(func(*http.Request) (*http.Response, error) { return reply(200, limit, nil), nil })); err != nil {
		t.Error("64 KB:", err)
	}
	_, err := ReadAccount(t.Context(), key, network(func(r *http.Request) (*http.Response, error) { return nil, errors.New("no route for " + key.Secret) }))
	if err != ErrUnreachable {
		t.Error("network error:", err)
	}
}

func TestReadAssetAcceptsOnlyAnActiveStockOrFund(t *testing.T) {
	const apple = `{"id":"` + accountID + `","class":"us_equity","exchange":"NASDAQ","symbol":"AAPL","name":"Apple Inc. Common Stock","status":"active"}`
	with := func(old, new string) string { return strings.Replace(apple, old, new, 1) }
	long := strings.Repeat("ä", 120)
	for name, c := range map[string]struct {
		status int
		body   string
		want   error
		stored string // the name of an accepted asset
	}{
		"accepted":                 {200, apple, nil, "Apple Inc. Common Stock"},
		"121 characters":           {200, with("Apple Inc. Common Stock", long+"b"), nil, long},
		"spaces around the name":   {200, with("Apple Inc. Common Stock", " Apple "), nil, "Apple"},
		"unknown":                  {404, `{"code":40410000,"message":"asset not found for AAPL"}`, ErrUnknownTicker, ""},
		"unknown without a body":   {404, ``, ErrUnknownTicker, ""},
		"inactive":                 {200, with(`"active"`, `"inactive"`), ErrNotSupported, ""},
		"a coin":                   {200, with("us_equity", "crypto"), ErrNotSupported, ""},
		"over the counter":         {200, with("NASDAQ", "OTC"), ErrNotSupported, ""},
		"exchange with a sign":     {200, with("NASDAQ", "NAS DAQ"), ErrUnreachable, ""},
		"no exchange":              {200, with("NASDAQ", ""), ErrUnreachable, ""},
		"21 letters":               {200, with("NASDAQ", strings.Repeat("A", 21)), ErrUnreachable, ""},
		"another symbol":           {200, with(`"AAPL"`, `"AAPB"`), ErrUnreachable, ""},
		"no class":                 {200, with("us_equity", ""), ErrUnreachable, ""},
		"no status":                {200, with(`"active"`, `null`), ErrUnreachable, ""},
		"empty name":               {200, with("Apple Inc. Common Stock", ""), ErrUnreachable, ""},
		"name of spaces":           {200, with("Apple Inc. Common Stock", "  "), ErrUnreachable, ""},
		"name with a control sign": {200, with("Apple Inc.", `Apple\u0007`), ErrUnreachable, ""},
		"name that ends a line":    {200, with("Common Stock", `Common Stock\n`), ErrUnreachable, ""},
		"name that turns the text": {200, with("Apple Inc.", `Apple\u202e`), ErrUnreachable, ""},
		"name with the key":        {200, with("Apple", key.Secret), ErrUnreachable, ""},
		"broken JSON":              {200, `{"symbol":`, ErrUnreachable, ""},
		"above 64 KB":              {200, apple + strings.Repeat(" ", 64<<10), ErrUnreachable, ""},
		"401":                      {401, apple, ErrKeyRefused, ""}, "403": {403, apple, ErrKeyRefused, ""}, "429": {429, apple, ErrTooManyRequests, ""}, "500": {500, apple, ErrUnreachable, ""},
	} {
		got, err := ReadAsset(t.Context(), key, network(func(*http.Request) (*http.Response, error) { return reply(c.status, c.body, nil), nil }), "AAPL")
		if err != c.want || got.Name != c.stored || (err == nil) != (got.Ticker == "AAPL" && got.Exchange == "NASDAQ") {
			t.Errorf("%s: got %+v, %v, want %q, %v", name, got, err, c.stored, c.want)
		}
	}
}

func TestATickerOfAnotherFormSendsNoRequest(t *testing.T) {
	var asked []string
	fake := network(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.Method+" "+r.URL.String())
		return reply(404, "", nil), nil
	})
	for _, ticker := range []string{"", "aapl", " AAPL", "AAPL\n", "SPY,QQQ", "../orders", "BTC/USD", "SPY&feed=sip", "SPY?a=b", "%2e%2e", "037833100", accountID, "GOOGLE", "BRK.", "BRK.ABCD"} {
		if _, err := ReadAsset(t.Context(), key, fake, ticker); err != ErrInvalidTicker {
			t.Errorf("%q: %v", ticker, err)
		}
	}
	if asked != nil {
		t.Errorf("sent %v", asked)
	}
	if _, err := ReadAsset(t.Context(), key, fake, "BRK.B"); err != ErrUnknownTicker || !slices.Equal(asked, []string{"GET https://paper-api.alpaca.markets/v2/assets/BRK.B"}) {
		t.Errorf("%v after %v", err, asked)
	}
}

// The key can have the form of a number or a status, so only the comparison with the key finds it there.
func TestAnAnswerThatRepeatsTheKeyIsRefused(t *testing.T) {
	letters := Key{ID: "InventedKeyId", Secret: "InventedSecret"}
	for _, value := range []string{letters.ID, letters.Secret, "x" + letters.Secret} {
		for _, field := range []string{"TEST12345", "ACTIVE", "USD"} {
			body := strings.Replace(full, field, value, 1)
			if got, err := ReadAccount(t.Context(), letters, network(func(*http.Request) (*http.Response, error) { return reply(200, body, nil), nil })); err != ErrUnreachable || got != (Account{}) {
				t.Errorf("%s in place of %s: %v", value, field, err)
			}
		}
	}
}

type slowBody struct{ r *http.Request }

func (b slowBody) Read([]byte) (int, error) { <-b.r.Context().Done(); return 0, b.r.Context().Err() }
func (slowBody) Close() error               { return nil }

func TestARequestEndsAfter10Seconds(t *testing.T) {
	for name, answer := range map[string]network{
		"no answer": func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() },
		"no body": func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: slowBody{r}}, nil
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			if _, err := ReadAccount(t.Context(), key, answer); err != ErrUnreachable || time.Since(start) != 10*time.Second {
				t.Errorf("%s: %v after %s", name, err, time.Since(start))
			}
		})
	}
}

var orderHost = regexp.MustCompile(`(?i)[a-z0-9.-]*api\.alpaca\.markets`)

// forbiddenHosts returns each host of an order address in text that is not the host of the test system.
func forbiddenHosts(text string) []string {
	return slices.DeleteFunc(orderHost.FindAllString(text, -1), func(h string) bool { return h == "paper-api.alpaca.markets" })
}

func TestNoFileHoldsTheAddressOfRealOrders(t *testing.T) {
	for _, planted := range []string{"https://" + realHost + "/v2/orders", `host: "` + realHost + `"`, "HTTPS://" + strings.ToUpper(realHost), "https://paper-api.alpaca.markets https://" + realHost} {
		if len(forbiddenHosts(planted)) != 1 {
			t.Fatalf("the search misses a planted address: %q", forbiddenHosts(planted))
		}
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "ls-files", "-z")
	// a git hook exports variables that point git to another repository
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("the list of the tracked files:", err)
	}
	unseen := []string{"platform/cmd/", "platform/internal/", "platform/web/", "platform/scripts/", "platform/deploy/", "config/"}
	for _, name := range strings.Split(strings.Trim(string(out), "\x00"), "\x00") {
		path := filepath.Join(root, name)
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue // a link, or a file that this checkout has deleted
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(forbiddenHosts(string(data))) > 0 {
			t.Errorf("%s holds an order address that is not the one of the test system", name)
		}
		unseen = slices.DeleteFunc(unseen, func(part string) bool { return strings.HasPrefix(name, part) })
	}
	if len(unseen) > 0 {
		t.Fatalf("the search did not reach %v", unseen)
	}
}
