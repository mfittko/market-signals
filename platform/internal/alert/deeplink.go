package alert

import (
	"net/url"
	"strings"
	"time"
)

// DefaultConsole is the deep link base when the consoleUrl setting is unset: the Go console.
const DefaultConsole = "http://127.0.0.1:3737"

// DeepLink opens the console chart at the alert bar, in the consoleUrl shape of the engine's chartDeepLink:
// <base>/instruments/<slug>?granularity=<g>&t=<time>, plus &kind=<kind> for kinds other than supertrend-flip.
// base is the consoleUrl setting; the settings schema keeps it an http(s) URL.
// url.QueryEscape equals encodeURIComponent for the instrument, timeframe, RFC 3339 time and kind shapes; it
// differs only on spaces, which none of them carry.
func DeepLink(base, instrument, timeframe string, barTime time.Time, kind string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = DefaultConsole
	}
	slug := strings.ReplaceAll(strings.ToLower(instrument), "/", "-")
	link := base + "/instruments/" + url.QueryEscape(slug) + "?granularity=" + url.QueryEscape(timeframe) +
		"&t=" + url.QueryEscape(barTime.UTC().Format(time.RFC3339))
	if kind != "" && kind != "supertrend-flip" {
		link += "&kind=" + url.QueryEscape(kind)
	}
	return link
}
