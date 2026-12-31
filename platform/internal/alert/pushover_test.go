package alert

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestPushoverPayloadMatchesNode(t *testing.T) {
	d := readNode(t)
	seen := map[string]bool{}
	for _, c := range d.Payloads {
		seen[c.Name] = true
		if got := payload(c.Msg, c.Link); !maps.Equal(got, c.Want) {
			t.Errorf("%s: got %v, want %v", c.Name, got, c.Want)
		}
	}
	for _, n := range []string{"short", "over-cap", "surrogate-at-cut", "with-link", "without-link"} {
		if !seen[n] {
			t.Errorf("testdata lacks the %s case", n)
		}
	}
}

func TestPushoverLinkTitle(t *testing.T) {
	const base = "https://desk.example/console"
	chart := DeepLink(base, "WTICO/USD", "M5", time.Unix(0, 0), "volume-impulse")
	for link, want := range map[string]string{
		PageLink(base, "/settings#bots"):    "open console",
		PageLink(base, "/portfolio"):        "open console",
		PageLink(base, "/portfolio/alpaca"): "open console",
		chart:                               "open chart",
	} {
		if got := payload("m", link); got["url"] != link || got["url_title"] != want {
			t.Errorf("%s: got %v, want the title %q", link, got, want)
		}
	}
	if got := payload("m", PageLink("", "/portfolio")); got["url"] != "" || got["url_title"] != "" {
		t.Errorf("a loopback link is sent: %v", got)
	}
}

// echoServer answers 400 with the whole form it got, the token and user key included.
func echoServer(t *testing.T) (*httptest.Server, func() string) {
	var mu sync.Mutex
	var lastToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		lastToken = r.PostForm.Get("token")
		mu.Unlock()
		http.Error(w, "invalid token "+r.PostForm.Get("token")+" for user "+r.PostForm.Get("user"), http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv, func() string { mu.Lock(); defer mu.Unlock(); return lastToken }
}

func TestPushoverSendErrorsCarryNoSecrets(t *testing.T) {
	srv, _ := echoServer(t)
	ev := Event{Message: "WTI SELL @ 88.0"}
	for _, c := range []struct {
		name, token, user string
		credsErr          error
		want              string
	}{
		{"rejected", "tok-SECRET-1", "usr-SECRET-2", nil, "pushover: HTTP 400: invalid token [redacted] for user [redacted]"},
		{"no token", "", "usr-SECRET-2", nil, "pushover: PUSHOVER_TOKEN or PUSHOVER_USER is not set"},
		{"no user", "tok-SECRET-1", "", nil, "pushover: PUSHOVER_TOKEN or PUSHOVER_USER is not set"},
		{"settings read", "", "", errors.New("db down"), "pushover: settings: db down"},
	} {
		p := &Pushover{URL: srv.URL, Client: srv.Client(), Creds: func(context.Context) (string, string, error) { return c.token, c.user, c.credsErr }}
		err := p.Send(context.Background(), ev)
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	// A blank secret is skipped: replacing "" would put the marker between every rune.
	if got := redact(errors.New("ab"), "", "b").Error(); got != "a[redacted]" {
		t.Errorf("redact: got %q", got)
	}
	// An unreachable server is an error too, and the URL in it carries no secret.
	p := &Pushover{URL: "http://127.0.0.1:1", Client: srv.Client(), Creds: func(context.Context) (string, string, error) { return "tok-SECRET-1", "usr-SECRET-2", nil }}
	if err := p.Send(context.Background(), ev); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("unreachable: got %v", err)
	}
}

func TestPushoverSecretsStayOutOfErrorsLogsAndStoredError(t *testing.T) {
	sdb := testutil.DB(t)
	ctx := context.Background()
	const token, user = "tok-SECRET-1", "usr-SECRET-2"
	if _, _, err := settings.Write(ctx, sdb, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": "1", "PUSHOVER_TOKEN": token, "PUSHOVER_USER": user}, nil); err != nil {
		t.Fatal(err)
	}
	srv, lastToken := echoServer(t)
	p := NewPushover(sdb)
	p.URL = srv.URL

	clk := newClock()
	ev := testEvent(clk.now())
	enqueue(t, sdb, ev)
	var logs bytes.Buffer
	d := &Dispatcher{DB: sdb, Adapters: []Adapter{p}, Log: slog.New(slog.NewTextHandler(&logs, nil)), Now: clk.now}
	if err := d.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	sendErr := p.Send(ctx, ev)
	r := row(t, sdb, ev.ID(), PushoverName)
	for _, s := range []string{token, user} {
		if sendErr == nil || strings.Contains(sendErr.Error(), s) || strings.Contains(logs.String(), s) || strings.Contains(r.lastError, s) {
			t.Fatalf("secret %q leaked or no error: send %v, log %q, stored %q", s, sendErr, logs.String(), r.lastError)
		}
	}
	if !strings.Contains(r.lastError, "HTTP 400") || !strings.Contains(logs.String(), "HTTP 400") {
		t.Fatalf("stored %q, log %q: want the HTTP 400 error", r.lastError, logs.String())
	}

	// The adapter reads the store on every call.
	if _, _, err := settings.Write(ctx, sdb, settings.FromAPI, map[string]any{"PUSHOVER_TOKEN": "tok-NEW"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = p.Send(ctx, ev)
	if got := lastToken(); got != "tok-NEW" {
		t.Fatalf("server got token %q, want the new one", got)
	}
}
