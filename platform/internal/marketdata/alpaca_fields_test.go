package marketdata

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The owner check runs against a stand-in for curl, which keeps its arguments and its input and answers invented bars.
func TestTheOwnerCheckSendsTheListedFieldsAndShowsNoKeyAndNoPrice(t *testing.T) {
	const id, secret, price = "invented-id", "invented-secret", "123.456"
	const script = "../../scripts/alpaca-fields.sh"
	// the test cache of Go sees a change only of a file that the test itself opens
	if _, err := os.ReadFile(script); err != nil {
		t.Fatal(err)
	}
	const curl = `#!/bin/sh
printf '%s\n' "$@" END >>"$LANE/arguments"
cat >>"$LANE/input"
case "$*" in
*feed=sip*) printf '{"code": 42210000, "message": "` + alpacaMark + `"}\n403' ;;
*) printf '{"bars":{"SPY":[{"t": "2026-12-29T15:00:00Z","c":` + price + `}]},"next_page_token": %s}\n200' "$TOKEN" ;;
esac
`
	for token, requests := range map[string]int{`"next+/=page"`: 19, "null": 18} {
		for _, trace := range []bool{false, true} {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{script}
			if trace {
				args = []string{"-x", script}
			}
			cmd := exec.CommandContext(t.Context(), "bash", args...)
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "LANE=" + dir, "TOKEN=" + token}
			cmd.Stdin = strings.NewReader(id + "\n" + secret + "\n")
			shown, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, shown)
			}
			read := func(name string) string {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			sent := read("arguments")
			for name, text := range map[string]string{"output": string(shown), "arguments": sent} {
				for _, mark := range []string{id, secret, price, alpacaMark} {
					if strings.Contains(text, mark) {
						t.Errorf("the %s of token %s, trace %v, hold %q", name, token, trace, mark)
					}
				}
			}
			if n := strings.Count(read("input"), `header = "APCA-API-KEY-ID: `+id+`"`+"\n"+`header = "APCA-API-SECRET-KEY: `+secret+`"`); n != requests {
				t.Errorf("token %s: %d requests with the key, want %d", token, n, requests)
			}
			for _, want := range []string{"bars iex USO 1Min      HTTP 200, 1 rows", "bars sip SPY 30Min     HTTP 403, 0 rows  \"code\": 42210000", "price delayed_sip      HTTP 200"} {
				if !strings.Contains(string(shown), want) {
					t.Errorf("token %s: %q is missing in %s", token, want, shown)
				}
			}
			if strings.Contains(string(shown), "page 2 not tested") != (token == "null") || strings.Contains(string(shown), "more pages") != (token != "null") {
				t.Errorf("token %s: %s", token, shown)
			}
			checkSentFields(t, sent, token)
		}
	}
}

// checkSentFields compares each request with the list of the fake service. The check also sends the feeds of the source
// with all exchanges and a page of one bar, which the client does not.
func checkSentFields(t *testing.T, sent, token string) {
	t.Helper()
	var values, tokens []string
	for _, request := range strings.Split(strings.TrimSuffix(sent, "END\n"), "END\n") {
		lines := strings.Split(strings.TrimSpace(request), "\n")
		at := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "https://") })
		if at < 0 || lines[0] != "-q" || !strings.Contains(request, "--noproxy\n*\n") {
			t.Fatalf("arguments %q", lines)
		}
		q := url.Values{}
		for i := at + 1; i < len(lines); i += 2 {
			name, value, _ := strings.Cut(lines[i+1], "=")
			if lines[i] != "--data-urlencode" {
				t.Fatalf("arguments %q", lines)
			}
			q.Add(name, value)
		}
		values = append(values, q.Get("symbols")+" "+q.Get("timeframe")+" "+q.Get("feed"))
		if q.Has("page_token") {
			tokens = append(tokens, q.Get("page_token"))
		}
		r, err := http.NewRequest(http.MethodGet, lines[at], nil)
		if err != nil {
			t.Fatal(err)
		}
		if feed := q.Get("feed"); feed == "sip" || feed == "delayed_sip" && strings.HasSuffix(lines[at], "snapshots") {
			q.Set("feed", "iex")
		}
		if q.Get("limit") == "1" {
			q.Set("limit", "10000")
		}
		r.URL.RawQuery = q.Encode()
		r.Header.Set("APCA-API-KEY-ID", "x")
		r.Header.Set("APCA-API-SECRET-KEY", "x")
		if !alpacaListed(r) {
			t.Errorf("not in the list: %s %s", lines[at], q.Encode())
		}
	}
	for _, feed := range []string{alpacaFeed, "sip"} {
		for _, ticker := range alpacaTickers {
			if want := fmt.Sprintf("%s 1Min %s", ticker, feed); !slices.Contains(values, want) {
				t.Errorf("no request for %s", want)
			}
		}
		for _, frame := range alpacaTimeframes {
			if want := fmt.Sprintf("SPY %s %s", frame, feed); !slices.Contains(values, want) {
				t.Errorf("no request for %s", want)
			}
		}
	}
	if want := strings.Trim(token, `"`); token != "null" && !slices.Equal(tokens, []string{want}) || token == "null" && tokens != nil {
		t.Errorf("page tokens %q", tokens)
	}
}
