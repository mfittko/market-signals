package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

var errChatSource = errors.New("chat source unavailable")

func readSource(r io.Reader, limit int64) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(out)) > limit {
		return nil, errChatSource
	}
	return out, nil
}

func chatTools(d *sql.DB, path string, client *http.Client) *chat.ToolGateway {
	get := func(ctx context.Context, url string, limit int64) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, errChatSource
		}
		return readSource(resp.Body, limit)
	}
	return &chat.ToolGateway{
		Archive: func(ctx context.Context) ([]byte, error) {
			return get(ctx, "https://ix.cnn.io/data/truth-social/truth_archive.json", 32<<20)
		},
		Rates: func(ctx context.Context, url string) ([]byte, error) {
			return get(ctx, url, 2<<20)
		},
		Articles: func(ctx context.Context, hours, maxItems int) (string, error) {
			// Keep chat read-only. The script otherwise writes the engine's archive and cache.
			data, err := chatNews(ctx, nil, hours, maxItems, "skills/fxempire-analysis/scripts/fxempire_articles.mjs", "--db", "", "--cache", "")
			return string(data), err
		},
		Sentinel: func(ctx context.Context, instrument string, hours, maxItems int) ([]byte, error) {
			v, err := chat.CurrentSettings(ctx, d, path)
			if err != nil {
				return nil, err
			}
			var env []string
			for _, prefix := range []string{"NEWSAPI_AI_", "GNEWS_"} {
				for _, suffix := range []string{"KEY", "MODE", "INSTRUMENTS", "REQUEST_BUDGET", "BACKGROUND"} {
					k := prefix + suffix
					value := v[k]
					if value == nil {
						value = sentinelEnvValue(suffix, os.Getenv(k))
					}
					if settings.Check(settings.FromImport, k, value) != nil {
						return nil, errChatSource
					}
					if !settings.Cleared(k, value) {
						env = append(env, fmt.Sprint(k, "=", value))
					}
				}
			}
			return chatNews(ctx, env, hours, maxItems, "skills/market-sentinel/scripts/sentinel_news.mjs", "--instrument", instrument)
		},
	}
}

func sentinelEnvValue(suffix, raw string) string {
	switch suffix {
	case "MODE":
		return strings.ToLower(raw)
	case "BACKGROUND":
		switch strings.ToLower(raw) {
		case "true", "yes", "on":
			return "1"
		case "false", "no", "off":
			return "0"
		}
	}
	return raw
}

// ToolGateway sets the deadline. Keep the scripts' environment separate from API credentials.
func chatNews(ctx context.Context, env []string, hours, maxItems int, args ...string) ([]byte, error) {
	// dev.sh and the LaunchAgent run the API from platform/. Refuse other launch directories.
	dir, err := os.Getwd()
	mod, readErr := os.ReadFile("go.mod")
	if err != nil || filepath.Base(dir) != "platform" || readErr != nil || !strings.HasPrefix(string(mod), "module github.com/mfittko/market-signals/platform\n") {
		return nil, errChatSource
	}
	root := filepath.Dir(dir)
	script := filepath.Join(root, args[0])
	if resolved, err := filepath.EvalSymlinks(script); err != nil || resolved != script {
		return nil, errChatSource
	}
	args = append(args, "--hours", strconv.Itoa(hours), "--max-items", strconv.Itoa(maxItems), "--json")
	cmd := exec.CommandContext(ctx, "node", args...)
	cmd.Dir = root
	cmd.Env = append(env, "PATH="+os.Getenv("PATH"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out, err := readSource(stdout, 2<<20)
	if err != nil {
		_ = cmd.Cancel()
	}
	if cmd.Wait() != nil || err != nil {
		return nil, errChatSource
	}
	return out, nil
}
