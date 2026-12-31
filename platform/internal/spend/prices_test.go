package spend

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Rates holds the input and the output price of keys, in USD per million tokens.
type Rates map[string][2]float64

// text is a list in the format of LiteLLM with the given number of entries. Each entry after the rates is a filler.
func (r Rates) text(entries int) string {
	all := map[string]any{}
	add := func(key string, p [2]float64) {
		all[key] = map[string]any{"mode": "chat", "input_cost_per_token": p[0] / 1e6, "output_cost_per_token": p[1] / 1e6}
	}
	for key, p := range r {
		add(key, p)
	}
	for i := len(r); i < entries; i++ {
		add(fmt.Sprintf("filler/%d", i), [2]float64{1, 1})
	}
	raw, _ := json.Marshal(all)
	return string(raw)
}

func parsed(t *testing.T, text string) priceList {
	t.Helper()
	l, err := parseList([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// UseLists replaces the embedded copy and the public list until the end of the test. A nil public list means that no read was good.
func UseLists(t *testing.T, copied, public Rates) {
	t.Helper()
	oldCopy, oldPublic := copyList, publicList.Load()
	t.Cleanup(func() {
		copyList = oldCopy
		publicList.Store(oldPublic)
	})
	c := parsed(t, copied.text(0))
	copyList = func() priceList { return c }
	publicList.Store(nil)
	if public != nil {
		p := parsed(t, public.text(0))
		publicList.Store(&p)
	}
}

func useURL(t *testing.T, url string) {
	old := listURL
	listURL = url
	t.Cleanup(func() { listURL = old })
}

// HeldRead starts a read whose server holds its answer until the end of the test. It returns when the server has the request,
// and the channel closes when the read ends.
func HeldRead(t *testing.T) <-chan struct{} {
	t.Helper()
	arrived, ended := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	useURL(t, server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		<-ended
		server.Close()
	})
	go func() {
		defer close(ended)
		if _, err := readList(ctx, server.Client()); err == nil {
			t.Error("the held read gave a list")
		}
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the read did not reach the server")
	}
	return ended
}

// wantPrice compares the price and the source of a model without a stored table.
func wantPrice(t *testing.T, name, model string, in, out float64, source string) {
	t.Helper()
	p, as := ModelPrice(nil, model)
	if math.Abs(p.InputPerMTok-in) > 1e-9 || math.Abs(p.OutputPerMTok-out) > 1e-9 || as != source {
		t.Errorf("%s, %s: got %+v %q, want %v %v %q", name, model, p, as, in, out, source)
	}
}

func TestPriceOfTheMatchingKeys(t *testing.T) {
	UseLists(t, Rates{
		"several": {1, 5}, "p/several": {3, 4}, "q/maker/several": {2, 9},
		"sail/zai-org/glm-5.3": {1.5, 5}, "x/my-glm-5": {7, 7}, "x/glm-5-fast": {8, 8},
		"gpt-5.4-pro-2026-03-05": {30, 180}, "p/bare": {2, 3},
		"a/x": {1, 2}, "b/x": {50, 60}, "x/": {90, 90},
	}, nil)
	for _, c := range []struct {
		name, model string
		in, out     float64
		as          string
	}{
		{"highest input and output of different providers", "several", 3, 9, LiteLLM},
		{"other case", "GLM-5.3", 1.5, 5, LiteLLM},
		{"only a part of the last part", "glm-5", 1, 4.5, MaxPriced},
		{"unknown first part", "openai/gpt-5.4-pro-2026-03-05", 30, 180, LiteLLM},
		{"two unknown parts", "a/b/bare", 2, 3, LiteLLM},
		{"full name with a key", "a/x", 1, 2, LiteLLM},
		{"bare name", "x", 50, 60, LiteLLM},
		{"nothing after the last /", "unknown/", 1, 4.5, MaxPriced},
		{"empty name", "", 1, 4.5, MaxPriced},
	} {
		wantPrice(t, c.name, c.model, c.in, c.out, c.as)
	}
}

func TestDamagedEntriesNeverGiveAPrice(t *testing.T) {
	UseLists(t, nil, nil)
	l := parsed(t, `{
		"zero-in": {"mode": "chat", "input_cost_per_token": 0, "output_cost_per_token": 1e-6},
		"zero-out": {"mode": "chat", "input_cost_per_token": 1e-6, "output_cost_per_token": 0},
		"missing": {"mode": "chat", "input_cost_per_token": 1e-6},
		"negative": {"mode": "chat", "input_cost_per_token": -1e-6, "output_cost_per_token": 1e-6},
		"text": {"mode": "chat", "input_cost_per_token": "1e-6", "output_cost_per_token": 1e-6},
		"low": {"mode": "chat", "input_cost_per_token": 1e-9, "output_cost_per_token": 1e-6},
		"high": {"mode": "chat", "input_cost_per_token": 1e-6, "output_cost_per_token": 0.001001},
		"no-object": 5, "null": null, "array": [1],
		"image": {"mode": "image_generation", "input_cost_per_token": 1e-6, "output_cost_per_token": 1e-6},
		"no-mode": {"input_cost_per_token": 1e-6, "output_cost_per_token": 1e-6},
		"ends": {"mode": "responses", "input_cost_per_token": 5e-9, "output_cost_per_token": 0.001},
		"good": {"mode": "completion", "input_cost_per_token": 2e-6, "output_cost_per_token": 3e-6}
	}`)
	publicList.Store(&l)
	for _, model := range []string{"zero-in", "zero-out", "missing", "negative", "text", "low", "high", "no-object", "null", "array", "image", "no-mode"} {
		wantPrice(t, "damaged", model, 1, 4.5, MaxPriced)
	}
	wantPrice(t, "ends of the range", "ends", 0.005, 1000, LiteLLM)
	wantPrice(t, "other entry", "good", 2, 3, LiteLLM)
}

func TestCarefulPrice(t *testing.T) {
	UseLists(t, Rates{"dear": {600, 700}}, Rates{"dear": {800, 900}})
	for name, c := range map[string]struct {
		table map[string]Price
		want  Price
	}{
		"no table":               {nil, Price{1, 4.5}},
		"only a price of 0":      {map[string]Price{"free": {}}, Price{1, 4.5}},
		"only the output higher": {map[string]Price{"own": {0.5, 20}}, Price{1, 20}},
	} {
		if p, as := ModelPrice(c.table, "unknown"); p != c.want || as != MaxPriced {
			t.Errorf("%s: got %+v %q, want %+v", name, p, as, c.want)
		}
	}
	if p, as := ModelPrice(map[string]Price{"free": {}}, "free"); p != (Price{}) || as != "free" {
		t.Errorf("an own price of 0 stays allowed: %+v %q", p, as)
	}
}

func TestThePublicPriceStaysNearTheCopy(t *testing.T) {
	UseLists(t, Rates{"far": {0.8, 2}, "low": {0.8, 2}, "near": {0.8, 2}, "output": {0.8, 2}, "gone": {0.8, 2}},
		Rates{"far": {800, 1000}, "low": {0.005, 0.005}, "near": {1.6, 4}, "output": {0.8, 1000}, "new": {500, 600}})
	wantPrice(t, "too high", "far", 3.2, 8, LiteLLM)
	wantPrice(t, "too low", "low", 0.2, 0.5, LiteLLM)
	wantPrice(t, "2 times", "near", 1.6, 4, LiteLLM)
	wantPrice(t, "only the output too high", "output", 0.8, 8, LiteLLM)
	wantPrice(t, "only in the copy", "gone", 0.8, 2, LiteLLM)
	wantPrice(t, "only in the public list", "new", 500, 600, LiteLLM)
}

func TestTheEmbeddedCopyHasPrices(t *testing.T) {
	if n := len(copyList()); n < minListEntries {
		t.Fatalf("the copy has only %d prices", n)
	}
	if publicList.Load() != nil {
		t.Fatal("a public list without a read")
	}
	if p, as := ModelPrice(nil, "gpt-5.4-mini"); as != LiteLLM || p.InputPerMTok <= 0 || p.OutputPerMTok <= 0 {
		t.Fatalf("got %+v %q", p, as)
	}
}

// pipe gives an HTTP server its one connection without a network, so the clock of synctest works.
type pipe struct{ conn net.Conn }

func (p *pipe) Accept() (net.Conn, error) {
	if p.conn == nil {
		return nil, net.ErrClosed
	}
	c := p.conn
	p.conn = nil
	return c, nil
}
func (*pipe) Close() error   { return nil }
func (*pipe) Addr() net.Addr { return &net.TCPAddr{} }

// runLoop starts the loop with the time limit of the api. It returns the log, the end of the context and the end of the loop.
func runLoop(t *testing.T, h http.HandlerFunc) (log *bytes.Buffer, cancel func(), ended chan struct{}) {
	useURL(t, "http://prices.test/list.json")
	client := &http.Client{Timeout: 25 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			c, s := net.Pipe()
			go (&http.Server{Handler: h}).Serve(&pipe{s})
			return c, nil
		}}}
	ctx, cancel := context.WithCancel(t.Context())
	log, ended = &bytes.Buffer{}, make(chan struct{})
	go func() {
		defer close(ended)
		RunPrices(ctx, client, slog.New(slog.NewTextHandler(log, nil)))
	}()
	return log, cancel, ended
}

func TestTheLoopReadsAfterOneMinuteAndThenEachDay(t *testing.T) {
	if listURL != "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json" {
		t.Fatalf("address %s", listURL)
	}
	synctest.Test(t, func(t *testing.T) {
		UseLists(t, nil, nil)
		start := time.Now()
		var at []time.Duration
		var requests []*http.Request
		log, cancel, ended := runLoop(t, func(w http.ResponseWriter, r *http.Request) {
			at, requests = append(at, time.Since(start)), append(requests, r)
			w.WriteHeader(http.StatusInternalServerError) // the wait after a failed read is also 24 hours
		})
		time.Sleep(48*time.Hour + 2*time.Minute)
		cancel()
		<-ended
		if want := []time.Duration{time.Minute, 24*time.Hour + time.Minute, 48*time.Hour + time.Minute}; !reflect.DeepEqual(at, want) {
			t.Fatalf("reads at %v, want %v", at, want)
		}
		if n := strings.Count(log.String(), "level=WARN"); n != 3 {
			t.Errorf("%d warnings for 3 failed reads: %s", n, log)
		}
		r := requests[0]
		// Connection comes from the transport of the test
		want := http.Header{"User-Agent": {"Go-http-client/1.1"}, "Accept-Encoding": {"gzip"}, "Connection": {"close"}}
		if r.Method != http.MethodGet || r.Host != "prices.test" || r.RequestURI != "/list.json" || r.ContentLength != 0 || !reflect.DeepEqual(r.Header, want) {
			t.Errorf("request %s %s %s, %d bytes, %v", r.Method, r.Host, r.RequestURI, r.ContentLength, r.Header)
		}
	})
}

func TestTheLoopEndsDuringAReadThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		UseLists(t, nil, nil)
		arrived := make(chan struct{})
		log, cancel, ended := runLoop(t, func(_ http.ResponseWriter, r *http.Request) {
			close(arrived)
			<-r.Context().Done()
		})
		<-arrived
		cancel()
		select {
		case <-ended:
		case <-time.After(time.Second):
			t.Fatal("the loop still runs")
		}
		if log.Len() != 0 {
			t.Errorf("the end of the api is no failed read: %s", log)
		}
	})
}

func TestAReadGivesANewModelItsPrice(t *testing.T) {
	zr, err := gzip.NewReader(bytes.NewReader(copyFile))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	one := Rates{"maker/model-of-tomorrow": {2, 6}}.text(0)
	body := strings.TrimSuffix(one, "}") + "," + strings.TrimPrefix(string(raw), "{")
	synctest.Test(t, func(t *testing.T) {
		old := publicList.Load()
		t.Cleanup(func() { publicList.Store(old) })
		wantPrice(t, "before the read", "model-of-tomorrow", 1, 4.5, MaxPriced)
		_, cancel, ended := runLoop(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
		time.Sleep(time.Minute)
		synctest.Wait()
		wantPrice(t, "after the read", "model-of-tomorrow", 2, 6, LiteLLM)
		cancel()
		<-ended
	})
}

func TestOnlyAGoodReadReplacesTheList(t *testing.T) {
	good := Rates{"maker/first": {3, 4}}.text(minListEntries)
	// a wrong list has another price, so a test sees that it counts
	wrong := Rates{"maker/first": {9, 9}}
	bad := wrong.text(minListEntries)
	last := Rates{"maker/last": {5, 6}}.text(minListEntries)
	padded := func(s string, size int) string { return s + strings.Repeat(" ", size-len(s)) }
	send := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }
	}
	reads := []struct {
		name   string
		answer http.HandlerFunc
	}{
		{"good", send(good)},
		{"HTTP 500", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, bad)
		}},
		{"cut", send(bad[:len(bad)-1])},
		{"empty", send("{}")},
		{"too few entries", send(wrong.text(minListEntries - 1))},
		{"one byte too long", send(padded(bad, maxListBytes+1))},
		{"too slow", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, bad[:len(bad)-1])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}},
		{"good with the longest size", send(padded(last, maxListBytes))},
	}
	synctest.Test(t, func(t *testing.T) {
		UseLists(t, Rates{"maker/in-copy": {1, 2}}, nil)
		wantPrice(t, "before the first read", "in-copy", 1, 2, LiteLLM)
		wantPrice(t, "before the first read", "first", 1, 4.5, MaxPriced)
		next := 0
		log, cancel, ended := runLoop(t, func(w http.ResponseWriter, r *http.Request) {
			next++
			reads[next-1].answer(w, r)
		})
		time.Sleep(90 * time.Second) // the read that is too slow ends 25 seconds after its start
		for n, read := range reads {
			synctest.Wait()
			wantPrice(t, read.name, "in-copy", 1, 2, LiteLLM)
			if n < len(reads)-1 {
				wantPrice(t, read.name, "first", 3, 4, LiteLLM)
				time.Sleep(24 * time.Hour)
				continue
			}
			wantPrice(t, read.name, "first", 1, 4.5, MaxPriced)
			wantPrice(t, read.name, "last", 5, 6, LiteLLM)
		}
		cancel()
		<-ended
		if n := strings.Count(log.String(), "level=WARN"); n != len(reads)-2 {
			t.Errorf("%d warnings for %d failed reads: %s", n, len(reads)-2, log)
		}
	})
}
