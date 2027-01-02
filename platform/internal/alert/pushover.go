package alert

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// PushoverName is the adapter name of Pushover, stored in alert_deliveries.adapter.
const PushoverName = "pushover"

// Pushover posts an alert to the Pushover messages API, as scripts/lib/pushover.mjs does.
type Pushover struct {
	URL    string
	Client *http.Client
	// Creds returns the token and user key. NewPushover reads them from the settings store on every call.
	Creds func(ctx context.Context) (token, user string, err error)
}

// NewPushover reads PUSHOVER_TOKEN and PUSHOVER_USER from the settings store on every send, so a settings
// change applies to the next send. It does not re-read PUSHOVER_ENABLED: a row enqueued while on is delivered.
func NewPushover(d *sql.DB) *Pushover {
	return &Pushover{URL: "https://api.pushover.net/1/messages.json", Client: http.DefaultClient,
		Creds: func(ctx context.Context) (string, string, error) {
			snap, err := settings.Load(ctx, d)
			if err != nil {
				return "", "", err
			}
			token, _ := snap.Values["PUSHOVER_TOKEN"].(string)
			user, _ := snap.Values["PUSHOVER_USER"].(string)
			return token, user, nil
		}}
}

func (p *Pushover) Name() string { return PushoverName }

// Send makes one form POST. Every error it returns has the token and user key replaced by [redacted].
func (p *Pushover) Send(ctx context.Context, ev Event) error {
	token, user, err := p.Creds(ctx)
	if err != nil {
		return fmt.Errorf("pushover: settings: %w", err)
	}
	if token == "" || user == "" {
		return errors.New("pushover: PUSHOVER_TOKEN or PUSHOVER_USER is not set")
	}
	form := url.Values{"token": {token}, "user": {user}}
	for k, v := range payload(ev.Message, ev.DeepLink, ev.Language) {
		form.Set(k, v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.URL, strings.NewReader(form.Encode()))
	if err != nil {
		return redact(fmt.Errorf("pushover: %w", err), token, user)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.Client.Do(req)
	if err != nil {
		return redact(fmt.Errorf("pushover: %w", err), token, user)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		// redact before the cut, so a cut cannot leave part of a secret behind
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("pushover: HTTP %d: %s", resp.StatusCode, truncate(strings.TrimSpace(scrub(string(body), token, user)), 200))
	}
	return nil
}

// payload builds the Pushover fields of buildPushoverPayload in scripts/lib/pushover.mjs, with its caps. A
// loopback or unparsable link is dropped, since a phone cannot open it. Only Go links the console pages without a chart.
func payload(msg, link string, lang ...string) map[string]string {
	l := ""
	if len(lang) > 0 {
		l = lang[0]
	}
	p := map[string]string{"title": "market-signals", "message": truncate(msg, 1024)}
	if link != "" && !loopback(link) {
		p["url"] = truncate(link, 512)
		p["url_title"] = say.Format(l, "open chart")
		if strings.HasSuffix(link, "/settings#bots") || strings.HasSuffix(link, "/portfolio") || strings.HasSuffix(link, "/portfolio/alpaca") {
			p["url_title"] = say.Format(l, "open console")
		}
	}
	return p
}

// truncate cuts s to n code points, as the Node cut does, so a surrogate pair is never split.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// loopback reports whether a phone cannot open link: it does not parse, has no host, or names this machine.
// shortcut: Go does not normalize the IPv4 forms 127.1 and 0x7f.1 as the WHATWG URL parser in Node does, so
// such a link is kept; upgrade if a console URL ever uses those forms.
func loopback(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return true
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip := net.ParseIP(h)
	return h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") || (ip != nil && ip.IsLoopback())
}

// redact replaces each non-blank secret in err with [redacted]. An error without a secret is returned as is.
// shortcut: it matches the raw secret only; Pushover keys are alphanumeric, so their form encoding is the same
// string. Upgrade if a key can carry characters that form encoding changes.
func redact(err error, secrets ...string) error {
	if s := scrub(err.Error(), secrets...); s != err.Error() {
		return errors.New(s)
	}
	return err
}

func scrub(s string, secrets ...string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "[redacted]")
		}
	}
	return s
}
