package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	if _, err := chatNews(t.Context(), 12, 6, "skills/fxempire-analysis/scripts/fxempire_articles.mjs"); err == nil {
		t.Fatal("launched from unrelated directory")
	}
	if _, err := readSource(strings.NewReader("full"), 3); err == nil {
		t.Fatal("accepted oversized source")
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
  *fxempire_articles.mjs\ --db\ \ --cache\ \ --hours\ 12\ --max-items\ 6\ --json)
    [ -z "$GNEWS_KEY" ] || exit 1
    echo '{"articles":[{"title":"FX story"}]}' ;;
  *) exit 1 ;;
esac`)
	st := queue.NewDB(testutil.DB(t))
	client := &http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 45*time.Second {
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
	if out := sendChat(t.Context(), api.New(cfg, st, slog.Default()).Handler()); !strings.Contains(out, `"type":"done"`) {
		t.Fatal(out)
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
	g := chatTools(&http.Client{Transport: chatTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("private"))}, nil
	})})
	for _, name := range []string{"fxempire_articles", "truthsocial_posts"} {
		out, failed, err := g.Call(t.Context(), name, []byte("{}"))
		if err != nil || !failed || !strings.Contains(out, runtime.UntrustedOpen) || strings.Contains(out, "private") {
			t.Fatal(out, failed, err)
		}
	}
	fakeNode(t, "/bin/sleep 20 & wait")
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	// g.Call returns at the end of ctx without waiting for the script. Only the source proves that its process group ended.
	if _, err := g.Articles(ctx, 12, 6); err != errChatSource || time.Since(start) > 2*time.Second {
		t.Fatal(err, time.Since(start))
	}
}
