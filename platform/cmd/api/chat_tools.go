package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/news"
)

var errChatSource = errors.New("chat source unavailable")

func readSource(r io.Reader, limit int64) ([]byte, error) {
	out, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errChatSource, err)
	}
	if int64(len(out)) > limit {
		return nil, fmt.Errorf("%w: more than %d bytes", errChatSource, limit)
	}
	return out, nil
}

// getSource returns the body and its ETag, or no body when the source still has the one of the given ETag.
func getSource(ctx context.Context, client *http.Client, url, etag string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return nil, etag, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%w: HTTP %d", errChatSource, resp.StatusCode)
	}
	data, err := readSource(resp.Body, limit)
	return data, resp.Header.Get("ETag"), err
}

// chatTools has no news before start gives it the poller.
func chatTools(client *http.Client) *chat.ToolGateway {
	return &chat.ToolGateway{Rates: func(ctx context.Context, url string) ([]byte, error) {
		data, _, err := getSource(ctx, client, url, "", 2<<20)
		return data, err
	}}
}

// keepSlowSources lets p read FXEmpire and Truth Social, and g answer from its memory.
func keepSlowSources(g *chat.ToolGateway, p *news.Poller, client *http.Client) {
	const fxEmpire, truthSocial = "fxempire", "truth-social"
	etag := "" // of the last good read; p never runs two reads of one source at the same time
	p.Slow = map[string]func(context.Context) ([]byte, error){
		fxEmpire: func(ctx context.Context) ([]byte, error) {
			// Keep chat read-only. The script otherwise writes the engine's archive and cache. 72 and 20 are the maximum of the tool.
			data, err := chatNews(ctx, 72, 20, "skills/fxempire-analysis/scripts/fxempire_articles.mjs", "--db", "", "--cache", "")
			if err != nil {
				return nil, err
			}
			return chat.ReadArticles(data)
		},
		truthSocial: func(ctx context.Context) ([]byte, error) {
			data, next, err := getSource(ctx, client, "https://ix.cnn.io/data/truth-social/truth_archive.json", etag, 32<<20)
			if err != nil || data == nil {
				return nil, err
			}
			posts, err := chat.ReadPosts(data, time.Now())
			if err == nil {
				etag = next
			}
			return posts, err
		},
	}
	g.Articles = func(ctx context.Context, hours, maxItems int) (string, error) {
		kept, err := p.Kept(ctx, fxEmpire)
		if err != nil {
			return "", err
		}
		return chat.ChooseArticles(kept, hours, maxItems, time.Now())
	}
	g.Archive = func(ctx context.Context) ([]byte, error) {
		kept, err := p.Kept(ctx, truthSocial)
		if err != nil {
			return nil, err
		}
		return json.Marshal(kept)
	}
}

// sentinelNews reads the news of p. The tool chooses the items, because only it has the words of the question.
func sentinelNews(p *news.Poller) func(context.Context, string, int) ([]byte, error) {
	return func(ctx context.Context, instrument string, hours int) ([]byte, error) {
		if len(p.Queries) == 0 {
			return nil, chat.Refuse("no news: the list of the news queries did not load at the start of the api")
		}
		if _, ok := p.Queries[instrument]; !ok {
			return nil, chat.Refuse("instrument: no news for it, expected one of: %s", strings.Join(slices.Sorted(maps.Keys(p.Queries)), ", "))
		}
		feed, err := p.Latest(ctx, instrument, hours)
		if err != nil {
			return nil, err
		}
		return json.Marshal(feed)
	}
}

// The caller sets the deadline. Keep the scripts' environment separate from API credentials.
func chatNews(ctx context.Context, hours, maxItems int, args ...string) ([]byte, error) {
	// dev.sh and the LaunchAgent run the API from platform/. Refuse other launch directories.
	dir, err := os.Getwd()
	mod, readErr := os.ReadFile("go.mod")
	if err != nil || filepath.Base(dir) != "platform" || readErr != nil || !strings.HasPrefix(string(mod), "module github.com/mfittko/market-signals/platform\n") {
		return nil, fmt.Errorf("%w: the working directory is not platform/", errChatSource)
	}
	root := filepath.Dir(dir)
	script := filepath.Join(root, args[0])
	if resolved, err := filepath.EvalSymlinks(script); err != nil || resolved != script {
		return nil, fmt.Errorf("%w: the script is missing or behind a link", errChatSource)
	}
	args = append(args, "--hours", strconv.Itoa(hours), "--max-items", strconv.Itoa(maxItems), "--json")
	cmd := exec.CommandContext(ctx, "node", args...)
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if proxy := cmp.Or(os.Getenv("HTTPS_PROXY"), os.Getenv("https_proxy")); proxy != "" { // as the requests of the api; the browser checks cut both off with it
		cmd.Env = append(cmd.Env, "HTTPS_PROXY="+proxy, "NODE_USE_ENV_PROXY=1")
	}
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
	if waitErr := cmd.Wait(); waitErr != nil && err == nil { // after a failed read, the script ended only because of the kill
		return nil, fmt.Errorf("%w: script: %w", errChatSource, waitErr)
	}
	return out, err
}
