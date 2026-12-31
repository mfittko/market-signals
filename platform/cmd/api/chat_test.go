package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const question = `{"message":"price?","page":"instrument","instrument":"EUR/USD","granularity":"M5","tz":"Europe/Berlin"}`
const answer = `{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":50,"completion_tokens":10}}`
const follow = `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"save_memory","arguments":"{\\"content\\":\\"wait\\"}"}}]}}]}`

// storeSettings replaces all stored settings with the JSON object body. A provider handler may call it.
func storeSettings(t *testing.T, d *sql.DB, body string) {
	t.Helper()
	patch := map[string]any{}
	snap, err := settings.Load(t.Context(), d)
	for k := range snap.Values {
		patch[k] = nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(body), &patch)
	}
	if err == nil {
		_, _, err = settings.Write(t.Context(), d, settings.FromImport, patch, nil)
	}
	if err != nil {
		t.Error(err)
	}
}

func serveChat(t *testing.T, st *queue.Store, bin string) http.Handler {
	t.Helper()
	cfg := api.Config{}
	configureChat(&cfg, st.DB, bin, slog.Default())
	return api.New(cfg, st, slog.Default()).Handler()
}

func sendChat(ctx context.Context, h http.Handler) string {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", "http://localhost/api/v1/chat", strings.NewReader(question)))
	return w.Body.String()
}

func TestChatLiveSettings(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	h := serveChat(t, st, "")
	var calls atomic.Int32
	var next atomic.Value
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Model string
			Tools []any
		}
		if json.Unmarshal(raw, &req) != nil || len(req.Tools) == 0 || r.URL.Path != "/v1/chat/completions" ||
			r.Header.Get("Authorization") != "Bearer fixture-"+req.Model || strings.Contains(string(raw), "fixture-") {
			t.Errorf("unexpected request %s", raw)
		}
		if n == 1 && req.Model != "first" || n > 1 && req.Model != "second" {
			t.Error(req.Model)
		}
		switch action, _ := next.Load().(string); action {
		case "fail":
			http.Error(w, "private", 500)
		case "redirect":
			http.Redirect(w, r, "/wrong", 307)
		case "":
			fmt.Fprint(w, answer)
		default:
			storeSettings(t, st.DB, action)
			fmt.Fprint(w, follow)
		}
	}))
	defer provider.Close()
	values := map[string]any{"provider": "openai", "OPENAI_BASE_URL": provider.URL, "OPENAI_API_KEY": "fixture-first", "model": "stale", "models": map[string]string{"openai-compatible": "first"}}
	write := func(body string) { storeSettings(t, st.DB, body) }
	encode := func() string { data, _ := json.Marshal(values); return string(data) }
	check := func(done bool, want int32) {
		t.Helper()
		out := sendChat(t.Context(), h)
		if strings.Contains(out, "private") || strings.Contains(out, "fixture-") || strings.Contains(out, `"type":"done"`) != done ||
			!done && !strings.Contains(out, "error") || calls.Load() != want {
			t.Fatal(out, calls.Load())
		}
	}
	check(false, 0)
	for _, provider := range []string{"none", "pi", "anthropic", "claude-code"} {
		values["provider"] = provider
		write(encode())
		check(false, 0)
	}
	delete(values, "provider")
	values["ANTHROPIC_API_KEY"] = "fixture-anthropic"
	write(encode())
	check(false, 0)
	delete(values, "ANTHROPIC_API_KEY")
	values["provider"] = "openai"
	write(encode())
	check(true, 1)
	values["provider"], values["model"], values["OPENAI_API_KEY"] = "openai-compatible", "second", "fixture-second"
	delete(values, "models")
	valid := encode()
	write(valid)
	check(true, 2)
	// Either cap must hold even if UTC midnight passes during the checks.
	today := time.Now().UTC()
	for _, at := range []time.Time{today, today.AddDate(0, 0, 1)} {
		if _, err := st.DB.Exec(`INSERT INTO model_spend (at, call_site, provider, model, priced_as, prompt_tokens, completion_tokens, cost_usd)
			VALUES (?, 'agent', 'p', 'm', 'm', 0, 0, 1)`, db.TS(at)); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []string{"fail", "redirect", strings.Replace(valid, provider.URL, provider.URL+"/other", 1),
		strings.Replace(valid, "openai-compatible", "none", 1), strings.Replace(valid, `"model":"second"`, `"model":"other"`, 1),
		strings.Replace(valid, "fixture-second", "fixture-other", 1), `{"llmDailyCapUsd":1,` + valid[1:]} {
		write(valid)
		next.Store(action)
		check(false, calls.Load()+1)
	}
	check(false, calls.Load())
	for _, invalid := range []string{strings.Replace(valid, provider.URL, "", 1), strings.Replace(valid, "fixture-second", "", 1), strings.Replace(valid, `"model":"second"`, `"model":""`, 1)} {
		write(invalid)
		check(false, calls.Load())
	}
	var count int
	if err := st.DB.QueryRow("SELECT count(*) FROM model_spend WHERE call_site='chat' AND model='second' AND cost_usd>0").Scan(&count); err != nil || count != 6 {
		t.Fatal(count, err)
	}
}

func TestChatAutomaticBudget(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	h := serveChat(t, st, "")
	for _, tc := range []struct {
		provider  string
		set, want int
	}{{"", 8192, 8192}, {`"provider":"",`, 12000, 12000}, {"", 100, 2048}} {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["max_completion_tokens"] != float64(tc.want) || req["max_tokens"] != nil {
				t.Error("unexpected completion budget")
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		}))
		defer provider.Close()
		storeSettings(t, st.DB, fmt.Sprintf(`{%s"ANTHROPIC_API_KEY":"","OPENAI_API_KEY":"fixture","OPENAI_BASE_URL":%q,"model":"local","maxCompletionTokens":%d}`, tc.provider, provider.URL, tc.set))
		if out := sendChat(t.Context(), h); !strings.Contains(out, `"type":"done"`) {
			t.Fatal(out)
		}
		var tokens int
		if err := st.DB.QueryRow("SELECT completion_tokens FROM model_spend WHERE estimated ORDER BY id DESC LIMIT 1").Scan(&tokens); err != nil || tokens != tc.want {
			t.Fatal(tokens, err)
		}
	}
}

func TestChatStoredSelection(t *testing.T) {
	d := testutil.DB(t)
	for _, provider := range []string{"none", "pi", "anthropic", "openai-compatible", "openai", ""} {
		if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, map[string]any{"provider": provider, "OPENAI_API_KEY": "fixture"}, nil); err != nil {
			t.Fatal(err)
		}
		got, err := chatProvider(t.Context(), d, "")
		if provider == "openai" || provider == "" {
			if err != nil || got.BaseURL != settings.OpenAIBaseURL || got.Model != "gpt-5.4-mini" {
				t.Fatal(provider, err)
			}
		} else if err == nil {
			t.Fatalf("%s fell through to OpenAI", provider)
		}
	}
}

func TestChatIgnoresTheModelOfTheAlertFilter(t *testing.T) {
	d := testutil.DB(t)
	for _, provider := range []string{"none", "openai", "openai-compatible", "claude-code"} {
		stored := map[string]any{"provider": provider, "OPENAI_API_KEY": "fixture", "models": map[string]any{provider: "chat-model"}, settings.FilterModel: nil}
		if provider == "none" {
			delete(stored, "models")
		}
		if provider == "openai-compatible" {
			stored["OPENAI_BASE_URL"] = "https://compat.example"
		} else {
			stored["OPENAI_BASE_URL"] = nil
		}
		var want chatSelection
		var wantErr error
		for i, own := range []any{nil, map[string]any{"provider": "openai", "model": "own"}, map[string]any{"provider": "claude-code", "model": "own"}} {
			stored[settings.FilterModel] = own
			if _, _, err := settings.Write(t.Context(), d, settings.FromAPI, stored, nil); err != nil {
				t.Fatal(err)
			}
			got, err := chatProvider(t.Context(), d, "/opt/claude")
			if i == 0 {
				want, wantErr = got, err
				if provider != "none" && (err != nil || got.Model != "chat-model") {
					t.Fatalf("%s: %q %v", provider, got.Model, err)
				}
			}
			if got != want || err != wantErr {
				t.Errorf("%s with the filter model %v: %q %v, want %q %v", provider, own, got.Model, err, want.Model, wantErr)
			}
		}
	}
}

func TestChatCancelProvider(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	started, stopped := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(4 * time.Second):
		}
	}))
	defer provider.Close()
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromAPI, map[string]any{
		"provider": "openai-compatible", "OPENAI_API_KEY": "fixture", "OPENAI_BASE_URL": provider.URL, "model": "local",
	}, nil); err != nil {
		t.Fatal(err)
	}
	h := serveChat(t, st, "")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- sendChat(ctx, h) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no request")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("request still running")
	}
	if out := <-done; strings.Contains(out, `"type":"done"`) {
		t.Fatal(out)
	}
}

type turnWriter struct {
	*httptest.ResponseRecorder
	onTurn func()
}

func (w *turnWriter) Flush() {
	if w.onTurn != nil && strings.Contains(w.Body.String(), `"type":"turn"`) {
		w.onTurn()
		w.onTurn = nil
	}
	w.ResponseRecorder.Flush()
}

func TestChatClaudeDispatch(t *testing.T) {
	for _, next := range []string{"claude-code", "none", "openai", "unreadable", "changed-bin"} {
		t.Run(next, func(t *testing.T) {
			st := queue.NewDB(testutil.DB(t))
			bin := filepath.Join(t.TempDir(), "claude")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch \"$0.started\"\necho '{\"result\":\"ok\"}'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			var fallback atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { fallback.Store(true) }))
			defer server.Close()
			write := func(name, override string) {
				if name == "unreadable" {
					if _, err := st.DB.Exec("ALTER TABLE settings RENAME TO gone"); err != nil {
						t.Error(err)
					}
					return
				}
				storeSettings(t, st.DB, fmt.Sprintf(`{"provider":%q,"claudeBin":%q,"OPENAI_API_KEY":"fixture","OPENAI_BASE_URL":%q,"model":"sonnet"}`, name, override, server.URL))
			}
			h := serveChat(t, st, bin)
			if next == "changed-bin" {
				write("claude-code", "/fixture/missing")
				if out := sendChat(t.Context(), h); !strings.Contains(out, "Chat unavailable") {
					t.Fatal(out)
				}
			}
			write("claude-code", "")
			w := &turnWriter{httptest.NewRecorder(), func() {
				if next == "changed-bin" {
					write("claude-code", "/fixture/missing")
				} else {
					write(next, bin)
				}
			}}
			h.ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat", strings.NewReader(question)))
			_, err := os.Stat(bin + ".started")
			var answers int
			if e := st.DB.QueryRow("SELECT count(*) FROM chat_messages WHERE role='assistant'").Scan(&answers); e != nil {
				t.Fatal(e)
			}
			want := next == "claude-code"
			if w.onTurn != nil || fallback.Load() || (err == nil) != want || (answers > 0) != want || strings.Contains(w.Body.String(), `"type":"done"`) != want {
				t.Fatal(w.Body, err, answers)
			}
		})
	}
}

func TestChatClaude(t *testing.T) {
	t.Setenv("MS_OPERATOR_TOKEN", "private")
	t.Setenv("OPENAI_API_KEY", "private")
	st := queue.NewDB(testutil.DB(t))
	bin := filepath.Join(t.TempDir(), "claude")
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromAPI, map[string]any{"provider": "claude-code", "OPENAI_API_KEY": "unused", "models": map[string]any{"claude-code": "sonnet"}}, nil); err != nil {
		t.Fatal(err)
	}
	h := serveChat(t, st, bin)
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
[ "$3" = --tools ] && [ -z "$4" ] && [ "${13}" = --model ] && [ "${14}" = sonnet ] || exit 1
[ -z "$MS_OPERATOR_TOKEN$OPENAI_API_KEY" ] || exit 1
echo '{"result":"ok"}'
`), 0700); err != nil {
		t.Fatal(err)
	}
	if out := sendChat(t.Context(), h); !strings.Contains(out, `"type":"done"`) {
		t.Fatal(out)
	}
	var count int
	if err := st.DB.QueryRow("SELECT count(*) FROM model_spend WHERE provider='claude-code' AND model='sonnet' AND cost_usd=0").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho $$ > \"$0.pid\"\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan string, 1)
	go func() { done <- sendChat(ctx, h) }()
	var pid int
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until) && pid == 0; {
		time.Sleep(10 * time.Millisecond)
		b, _ := os.ReadFile(bin + ".pid")
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	cancel()
	select {
	case out := <-done:
		if pid == 0 || syscall.Kill(pid, 0) != syscall.ESRCH || strings.Contains(out, `"type":"done"`) {
			t.Fatal(pid, out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("child still running")
	}
}
