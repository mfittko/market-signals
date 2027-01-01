package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/news"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

type chatTransport func(*http.Request) (*http.Response, error)

func (f chatTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeNode(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "node"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestChatScriptDirectory(t *testing.T) {
	fakeNode(t, "echo private")
	t.Chdir(t.TempDir())
	if _, err := chatNews(t.Context(), 12, 6, "skills/fxempire-analysis/scripts/fxempire_articles.mjs"); !errors.Is(err, errChatSource) || !strings.Contains(err.Error(), "working directory") {
		t.Fatalf("launched from unrelated directory: %v", err)
	}
	if _, err := readSource(strings.NewReader("full"), 3); !errors.Is(err, errChatSource) || !strings.Contains(err.Error(), "more than 3 bytes") {
		t.Fatalf("accepted oversized source: %v", err)
	}
}

func TestChatScriptGetsTheProxyOfTheAPI(t *testing.T) {
	t.Chdir("../..")
	fakeNode(t, `echo "$HTTPS_PROXY $NODE_USE_ENV_PROXY"`)
	for _, c := range []struct{ upper, lower, want string }{
		{"", "", " \n"},
		{"", "http://lower.test:1", "http://lower.test:1 1\n"},
		{"http://upper.test:1", "http://lower.test:1", "http://upper.test:1 1\n"},
	} {
		t.Setenv("HTTPS_PROXY", c.upper)
		t.Setenv("https_proxy", c.lower)
		if out, err := chatNews(t.Context(), 12, 6, "skills/fxempire-analysis/scripts/fxempire_articles.mjs"); err != nil || string(out) != c.want {
			t.Errorf("HTTPS_PROXY %q and https_proxy %q: %q %v, want %q", c.upper, c.lower, out, err, c.want)
		}
	}
}

func TestChatTools(t *testing.T) {
	t.Chdir("../..")
	t.Setenv("OPENAI_API_KEY", "private")
	t.Setenv("MS_WORKER_TOKEN", "private")
	t.Setenv("GNEWS_KEY", "private")
	fakeNode(t, `
[ -z "$OPENAI_API_KEY$MS_WORKER_TOKEN" ] || exit 1
case "$*" in
  *fxempire_articles.mjs\ --db\ \ --cache\ \ --hours\ 72\ --max-items\ 20\ --json)
    [ -z "$GNEWS_KEY" ] || exit 1
    echo '{"articles":[{"title":"FX story","iso":"'$(/bin/date -u +%FT%TZ)'"}]}' ;;
  *) exit 1 ;;
esac`)
	st := queue.NewDB(testutil.DB(t))
	client := &http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 2*time.Minute {
			t.Error("missing deadline")
		}
		var data string
		switch r.URL.Host {
		case "ix.cnn.io":
			data = fmt.Sprintf(`[{"id":42,"created_at":%q,"text":"Archive story"}]`, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
		case "www.fxempire.com":
			if time.Until(deadline) > 30*time.Second {
				t.Error("rates deadline")
			}
			data = `{"prices":{"gold":{"last":3456}}}`
		default:
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
	})}
	names := []string{"fxempire_articles", "sentinel_news", "truthsocial_posts", "live_rates", "market_prediction", "save_memory", "save_strategy", "save_gate_prompt"}
	args := []string{"{}", "{}", "{}", `{"market":"commodities","slugs":"gold"}`, "{}", `{"content":"wait"}`,
		`{"name":"trend","prompt":"Wait for a confirmed breakout"}`, `{"gate":"filter","prompt":"Wait"}`}
	const second = "ask for the next change in a new message" // one answer makes one draft or proposal
	want := []string{"FX story", "Breaking story", "Archive story", "3456", "Advisory prediction", "NOT done", second, second}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := 0
		for _, m := range req.Messages {
			if m.Role == "tool" {
				if n >= len(want) || !strings.Contains(m.Content, want[n]) || !strings.Contains(m.Content, runtime.UntrustedOpen) || strings.Contains(m.Content, "private") {
					t.Error(n, m.Content)
				}
				n++
			}
		}
		if n == 8 {
			fmt.Fprint(w, answer)
			return
		}
		var batch []map[string]any
		for i := n; i < n+4; i++ {
			batch = append(batch, map[string]any{"id": names[i], "type": "function", "function": map[string]string{"name": names[i], "arguments": args[i]}})
		}
		body, _ := json.Marshal(batch)
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":%s}}]}`, body)
	}))
	defer provider.Close()
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromImport, map[string]any{
		"provider": "openai-compatible", "OPENAI_BASE_URL": provider.URL, "OPENAI_API_KEY": "fixture", "model": "local",
		"TYPESAFE_API_KEY": "fixture", "predictionEnabled": "1", "GNEWS_MODE": "auto", "GNEWS_KEY": "fixture-news",
		"NEWSAPI_AI_MODE": "auto", "NEWSAPI_AI_KEY": "fixture-ai",
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`INSERT INTO predictions VALUES(1,NULL,'EUR/USD','M5','2026-01-01T00:00:00.000Z',1,70,3,
		?,'typesafe-jev',NULL,'short','{"short":1,"long":0,"no_trade":0}',0.5,3,1,1,'{}')`, time.Now().UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatal(err)
	}
	cfg := api.Config{}
	configureChat(&cfg, st.DB, "", slog.Default())
	cfg.ChatTools = chatTools(client)
	if _, err := news.Store(t.Context(), st.DB, "EUR/USD", []news.Item{{Source: "yahoo", Title: "Breaking story", URL: "https://news.test/a", Time: time.Now()}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	poller := &news.Poller{DB: st.DB, Queries: map[string]news.Query{"EUR/USD": {Query: "euro"}}} // it does not run, so the answer is from the store
	cfg.ChatTools.Sentinel = sentinelNews(poller)
	slow := &news.Poller{DB: st.DB, Log: slog.Default()}
	keepSlowSources(cfg.ChatTools, slow, client)
	runPoller(t, slow)
	if out := sendChat(t.Context(), api.New(cfg, st, slog.Default()).Handler()); !strings.Contains(out, `"type":"done"`) {
		t.Fatal(out)
	}
	var stored int // the article and the post of the answers are not among them
	if err := st.DB.QueryRow(`SELECT count(*) FROM news`).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("%d rows of news, want only the breaking story (%v)", stored, err)
	}
	var strategies, prompts, rules int
	if err := st.DB.QueryRow(`SELECT (SELECT count(*) FROM strategies WHERE NOT active),
		(SELECT count(*) FROM prompt_versions WHERE NOT active), (SELECT count(*) FROM standing_rules)`).Scan(&strategies, &prompts, &rules); err != nil || strategies != 0 || prompts != 0 || rules != 0 {
		t.Fatal(strategies, prompts, rules, err)
	}
}

func TestNewsWithoutAQueryNamesTheInstruments(t *testing.T) {
	for want, queries := range map[string]map[string]news.Query{
		"no news for it, expected one of: BCO/USD, WTICO/USD": {"WTICO/USD": {Query: "oil"}, "BCO/USD": {Query: "oil"}},
		"the list of the news queries did not load":           nil,
	} {
		g := &chat.ToolGateway{Sentinel: sentinelNews(&news.Poller{Queries: queries})}
		out, failed, err := g.Call(t.Context(), "sentinel_news", []byte(`{"instrument":"ALP/GLD"}`))
		if err != nil || !failed || !strings.Contains(out, want) {
			t.Errorf("%s, %v; want %q", out, err, want)
		}
	}
}

func TestChatSourceFailure(t *testing.T) {
	t.Chdir("../..")
	fakeNode(t, `echo private
exit 1`)
	g, p := slowTools(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("private"))}, nil
	})
	var log strings.Builder
	p.Log = slog.New(slog.NewTextHandler(&log, nil))
	stop := runPoller(t, p)
	for name, source := range map[string]string{"fxempire_articles": "fxempire", "truthsocial_posts": "truth-social"} {
		if out := callTool(t, g, name); !strings.Contains(out, `{"missing":["`+source+`"],"items":[]}`) || strings.Contains(out, "private") {
			t.Error(out)
		}
	}
	stop()
	for _, cause := range []string{"source=fxempire err=\"chat source unavailable: script: exit status 1\"", "source=truth-social err=\"chat source unavailable: HTTP 503\""} {
		if !strings.Contains(log.String(), cause) || strings.Contains(log.String(), "private") {
			t.Errorf("the log lacks %s or holds a text of the source: %s", cause, log.String())
		}
	}
	out, failed, err := g.Call(t.Context(), "live_rates", []byte(`{"market":"commodities","slugs":"gold"}`))
	if err != nil || !failed || !strings.Contains(out, "tool unavailable") || strings.Contains(out, "503") || strings.Contains(out, "private") {
		t.Errorf("live_rates: %s %v", out, err)
	}
}

// slowTools are tools with a poller that reads only the slow sources.
func slowTools(transport chatTransport) (*chat.ToolGateway, *news.Poller) {
	client := &http.Client{Transport: transport}
	g, p := chatTools(client), &news.Poller{Log: slog.New(slog.DiscardHandler)}
	keepSlowSources(g, p, client)
	return g, p
}

// runPoller returns when p runs. The returned function ends it and waits for it, as the end of the test does.
func runPoller(t *testing.T, p *news.Poller) func() {
	ctx, cancel := context.WithCancel(t.Context())
	started, returned := make(chan struct{}), make(chan struct{})
	p.Slow["started"] = func(context.Context) ([]byte, error) { close(started); return nil, nil } // the next read is after 30 minutes
	go func() { p.Run(ctx); close(returned) }()
	<-started
	stop := func() { cancel(); <-returned }
	t.Cleanup(stop)
	return stop
}

func callTool(t *testing.T, g *chat.ToolGateway, name string) string {
	t.Helper()
	out, failed, err := g.Call(t.Context(), name, []byte(`{"hours":72}`))
	if err != nil || failed || !strings.Contains(out, runtime.UntrustedOpen) {
		t.Errorf("%s: %s %v", name, out, err)
	}
	return out
}

func TestHangingSlowSourcesAreMissingAfterAFewSeconds(t *testing.T) {
	t.Chdir("../..")
	fakeNode(t, "/bin/sleep 20 & wait")
	g, p := slowTools(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	stop := runPoller(t, p)
	start := time.Now()
	var both sync.WaitGroup
	for name, source := range map[string]string{"fxempire_articles": "fxempire", "truthsocial_posts": "truth-social"} {
		both.Go(func() {
			if out := callTool(t, g, name); !strings.Contains(out, `{"missing":["`+source+`"],"items":[]}`) {
				t.Error(out)
			}
		})
	}
	both.Wait()
	if took := time.Since(start); took < 3*time.Second || took > 5*time.Second {
		t.Errorf("answers after %v, want 3.5 s", took)
	}
	start = time.Now()
	stop() // the script holds its output open until its whole process group ends
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the stop took %v", took)
	}
}

func TestSlowSourcesKeepTheLastGoodItems(t *testing.T) {
	t.Chdir("../..")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	fakeNode(t, `[ "$HTTPS_PROXY $NODE_USE_ENV_PROXY" = "http://127.0.0.1:9 1" ] || exit 1
echo '{"articles":[{"title":"FX story","iso":"'$(/bin/date -u +%FT%TZ)'","fullUrl":"https://example.test/a"}]}'`)
	day := func(n int) string { return time.Now().AddDate(0, 0, -n).UTC().Format(time.RFC3339) }
	archive := fmt.Sprintf(`[{"id":1,"created_at":%q,"text":"today"},{"id":2,"created_at":%q,"text":"13 days"},{"id":3,"created_at":%q,"text":"15 days"}]`, day(0), day(13), day(15))
	var status atomic.Int32
	var empty atomic.Bool
	asked := make(chan string, 9) // the If-None-Match of each request
	transport := func(r *http.Request) (*http.Response, error) {
		asked <- r.Header.Get("If-None-Match")
		body, etag := "private", `"v1"`
		if empty.Load() {
			body, etag = "[]", `"v2"`
		} else if status.Load() == 200 {
			body = archive
		}
		return &http.Response{StatusCode: int(status.Load()), Header: http.Header{"Etag": {etag}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	start := time.Now().Round(0)
	for range 2 { // the second turn is the api after a restart
		g, p := slowTools(transport)
		var clock atomic.Int64 // minutes since the start
		p.Now = func() time.Time { return start.Add(time.Duration(clock.Load()) * time.Minute) }
		posts := func() string {
			out, _, err := g.Call(t.Context(), "truthsocial_posts", []byte(`{"hours":336}`))
			if err != nil {
				t.Error(err)
			}
			return out
		}
		if out := posts(); !strings.Contains(out, `{"missing":["truth-social"],"items":[]}`) {
			t.Errorf("before the first read: %s", out)
		}
		status.Store(200)
		stop := runPoller(t, p)
		if out := callTool(t, g, "fxempire_articles"); !strings.Contains(out, "FX story") || !strings.Contains(out, `"missing":[]`) {
			t.Error(out)
		}
		for _, c := range []struct {
			status, minute, lastRead int
			etag, missing            string
			empty                    bool
		}{{200, 0, 0, "", "", false}, {304, 6, 6, `"v1"`, "", false}, {503, 12, 6, `"v1"`, `"truth-social"`, false}, {304, 18, 18, `"v1"`, "", false},
			{200, 24, 18, `"v1"`, `"truth-social"`, true}, {304, 30, 30, `"v1"`, "", false}} {
			status.Store(int32(c.status))
			empty.Store(c.empty)
			clock.Store(int64(c.minute))
			want := fmt.Sprintf(`{"missing":[%s],"lastRead":%q,"items":[`, c.missing, start.Add(time.Duration(c.lastRead)*time.Minute).UTC().Format(time.RFC3339))
			out := posts()
			if !strings.Contains(out, want) || !strings.Contains(out, `"today"`) || !strings.Contains(out, `"13 days"`) || strings.Contains(out, "15 days") {
				t.Errorf("status %d: %s, want %s", c.status, out, want)
			}
			if etag := <-asked; etag != c.etag || len(asked) != 0 {
				t.Errorf("status %d: If-None-Match %s and %d more requests, want %s", c.status, etag, len(asked), c.etag)
			}
		}
		stop()
	}
}

func TestA304WithoutAStoredETagIsAnError(t *testing.T) {
	client := &http.Client{Transport: chatTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 304, Body: http.NoBody}, nil
	})}
	if _, _, err := getSource(t.Context(), client, "http://news.test", "", 9); !errors.Is(err, errChatSource) {
		t.Error(err)
	}
}
