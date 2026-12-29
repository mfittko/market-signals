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
// url.QueryEscape differs from encodeURIComponent on spaces and on ! ' ( ) *, which QueryEscape escapes. The
// current instruments, timeframes, RFC 3339 times and kinds contain none of those characters.
func DeepLink(base, instrument, timeframe string, barTime time.Time, kind string) string {
	slug := strings.ReplaceAll(strings.ToLower(instrument), "/", "-")
	link := PageLink(base, "/instruments/"+url.QueryEscape(slug)+"?granularity="+url.QueryEscape(timeframe)+
		"&t="+url.QueryEscape(barTime.UTC().Format(time.RFC3339)))
	if kind != "" && kind != "supertrend-flip" {
		link += "&kind=" + url.QueryEscape(kind)
	}
	return link
}

// PageLink joins base, the consoleUrl setting, and the path of a console page. A blank base is DefaultConsole.
func PageLink(base, path string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		base = DefaultConsole
	}
	return base + path
}
