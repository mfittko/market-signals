package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const (
	testPassword = "fake-password-for-tests"
	testLogin    = "ops:" + testPassword
)

var loginStart = time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)

// loginServer has every route registered, the three tokens w, i and op, and a clock that stands at loginStart.
func loginServer(t *testing.T, st *queue.Store, login string, log io.Writer) *Server {
	t.Helper()
	l, err := ParseLogin(login)
	if err != nil {
		t.Fatal("the login of this test is refused")
	}
	s := New(Config{WorkerToken: "w", IngestToken: "i", OperatorToken: "op", Login: l, AllowedOrigins: []string{"console.test"},
		ChatModel: func(context.Context) (runtime.Chatter, error) { return nil, errors.New("no model in this test") }, ChatTools: &chat.ToolGateway{}},
		st, slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s.sessionNow = func() time.Time { return loginStart }
	return s
}

// send makes one request from a peer that is not on this machine. hdr holds header names and values in turn.
func send(s *Server, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
	for i := 0; i < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func credentials(user, password string) string {
	b, _ := json.Marshal(map[string]string{"user": user, "password": password})
	return string(b)
}

// logInAs returns the Cookie header value of a new session.
func logInAs(t *testing.T, s *Server) string {
	t.Helper()
	w := send(s, "POST", "/api/v1/session", credentials("ops", testPassword))
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login answers %d with %d cookies", w.Code, len(w.Result().Cookies()))
	}
	return "ms_session=" + w.Result().Cookies()[0].Value
}

// answer is the status and the error code of a response.
func answer(w *httptest.ResponseRecorder) string {
	var b struct{ Code string }
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	return strings.TrimSpace(strconv.Itoa(w.Code) + " " + b.Code)
}

func TestWithoutALoginTheSessionRouteNamesTheLocalUser(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), "", io.Discard)
	if w := send(s, "GET", "/api/v1/session", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"login":false,"user":"local"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := send(s, "POST", "/api/v1/session", credentials("ops", testPassword)); w.Code != 404 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("a login without a configured login answers %d", w.Code)
	}
	if w := send(s, "GET", "/api/v1/settings", ""); w.Code != 200 {
		t.Fatalf("settings answer %d", w.Code)
	}
	if w := send(s, "GET", "/api/v1/health", ""); !strings.Contains(w.Body.String(), `"stats"`) {
		t.Fatalf("health is short: %s", w.Body)
	}
}

func TestEveryRouteWithoutASessionNeedsALogin(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`m\.Handle(?:Func)?\("(\w+) (/[^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if n := strings.Count(string(src), "m.Handle"); len(routes) != n || n == 0 {
		t.Fatalf("read %d of %d routes from server.go", len(routes), n)
	}
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	wildcard := regexp.MustCompile(`\{\w+\}`)
	for _, m := range routes {
		method, pattern := m[1], m[2]
		path := wildcard.ReplaceAllString(pattern, "1")
		if _, got := s.mux.Handler(httptest.NewRequest(method, path, nil)); got != method+" "+pattern {
			t.Errorf("%s %s reaches the route %q", method, path, got)
		}
		want := "401 login_required"
		switch {
		case method+" "+pattern == "POST /api/v1/session":
			want = "401 login_failed"
		case pattern == "/api/v1/health":
			want = "200"
		case strings.HasPrefix(pattern, "/api/v1/operator/"), strings.HasPrefix(pattern, "/api/v1/runtime/"),
			pattern == "/api/v1/events", pattern == "/api/v1/events/{key}/legacy":
			want = "401" // the token check answers
		}
		if got := answer(send(s, method, path, "{}")); got != want {
			t.Errorf("%s %s answers %q, want %q", method, pattern, got, want)
		}
	}
	for _, r := range [][2]string{{"GET", "/api/v1/unknown"}, {"GET", "/"}, {"PUT", "/api/v1/settings"}, {"GET", "/api/v1/events"}, {"POST", "/api/v1/health"}} {
		if got := answer(send(s, r[0], r[1], "{}")); got != "401 login_required" {
			t.Errorf("unknown %s %s answers %q", r[0], r[1], got)
		}
	}
}

func TestAnEncodedOrUncleanPathDoesNotPassTheLogin(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	for _, path := range []string{"/api/v1/%73ettings", "/api/v1/operator/../settings", "/api/v1/operator%2F..%2Fsettings",
		"/api/v1/health/../settings", "/api/v1/health%2F..%2Fsettings", "//api/v1/settings", "/api/v1/./settings", "/api/v1/operator/%2e%2e/settings"} {
		for _, token := range []string{"", "Bearer op"} {
			if w := send(s, "GET", path, "", "Authorization", token); answer(w) != "401 login_required" || strings.Contains(w.Body.String(), "settings") {
				t.Errorf("%s with token %q answers %d %s", path, token, w.Code, w.Body)
			}
		}
	}
}

func TestASessionReadsWritesAndStreams(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	cookie := logInAs(t, s)
	if w := send(s, "GET", "/api/v1/settings", "", "Cookie", cookie); w.Code != 200 {
		t.Errorf("a read answers %d %s", w.Code, w.Body)
	}
	if w := send(s, "PATCH", "/api/v1/settings", `{"model":"m1"}`, "Cookie", cookie, "Origin", "https://console.test"); w.Code != 200 {
		t.Errorf("a write answers %d %s", w.Code, w.Body)
	}
	s.StopStreams() // the stream then ends directly after its first lines
	if w := send(s, "GET", "/api/v1/stream", "", "Cookie", cookie); w.Code != 200 || !strings.Contains(w.Body.String(), ": connected") {
		t.Errorf("the stream answers %d %s", w.Code, w.Body)
	}
}

func TestAWrongNameAndAWrongPasswordGetTheSameAnswer(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	var first string
	for i, c := range [][2]string{{"other", testPassword}, {"ops", "another-fake-password"}, {"ops", ""}, {"", testPassword},
		{"OPS", testPassword}, {"ops", testPassword + "x"}, {"", ""}} {
		w := send(s, "POST", "/api/v1/session", credentials(c[0], c[1]))
		if first == "" {
			first = w.Body.String()
		}
		if answer(w) != "401 login_failed" || w.Body.String() != first || len(w.Result().Cookies()) != 0 {
			t.Errorf("case %d: status %d, %d cookies, same answer as the first case: %v", i, w.Code, len(w.Result().Cookies()), w.Body.String() == first)
		}
	}
}

func TestASessionEndsAfter30Days(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	cookie := logInAs(t, s)
	for after, want := range map[time.Duration]string{30*24*time.Hour - time.Second: "200", 30 * 24 * time.Hour: "401 login_required"} {
		s.sessionNow = func() time.Time { return loginStart.Add(after) }
		if got := answer(send(s, "GET", "/api/v1/session", "", "Cookie", cookie)); got != want {
			t.Errorf("after %s: %q, want %q", after, got, want)
		}
	}
}

func TestAChangedCookieIsNoSession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	cookie := logInAs(t, s)
	end, mac, _ := strings.Cut(strings.TrimPrefix(cookie, "ms_session="), ".")
	last := "0"
	if strings.HasSuffix(mac, "0") {
		last = "1"
	}
	for name, v := range map[string]string{"later end": "9" + end + "." + mac, "other signature": end + "." + mac[:len(mac)-1] + last,
		"cut signature": end + "." + mac[:8], "no signature": end, "no end": "." + mac, "more text": end + "." + mac + ".x", "empty": ""} {
		if got := answer(send(s, "GET", "/api/v1/settings", "", "Cookie", "ms_session="+v)); got != "401 login_required" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestAnInvalidCookieDoesNotHideAValidSession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	cookie := logInAs(t, s)
	for header, want := range map[string]string{"ms_session=x; " + cookie: "200", "ms_session=x; ms_session=y": "401 login_required"} {
		if got := answer(send(s, "GET", "/api/v1/session", "", "Cookie", header)); got != want {
			t.Errorf("two cookies answer %q, want %q", got, want)
		}
	}
}

func TestARestartKeepsASessionAndANewLoginEndsIt(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	cookie := logInAs(t, loginServer(t, st, testLogin, io.Discard))
	for login, want := range map[string]string{testLogin: "200", testLogin + "2": "401 login_required", "ops2:" + testPassword: "401 login_required"} {
		if got := answer(send(loginServer(t, st, login, io.Discard), "GET", "/api/v1/session", "", "Cookie", cookie)); got != want {
			t.Errorf("a restart with the name %s: %q, want %q", strings.Split(login, ":")[0], got, want)
		}
	}
}

func TestTheSessionCookieFlags(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	session := logInAs(t, s)
	for origin, secure := range map[string]bool{"https://console.test": true, "http://console.test": false} {
		in := send(s, "POST", "/api/v1/session", credentials("ops", testPassword), "Origin", origin)
		out := send(s, "DELETE", "/api/v1/session", "", "Origin", origin, "Cookie", session)
		for name, w := range map[string]*httptest.ResponseRecorder{"login": in, "logout": out} {
			if w.Code != 200 || len(w.Result().Cookies()) != 1 {
				t.Fatalf("%s from %s answers %d", name, origin, w.Code)
			}
			if c := w.Result().Cookies()[0]; !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != secure || c.Path != "/" {
				t.Errorf("%s from %s: HttpOnly %v, SameSite %v, Secure %v, Path %s", name, origin, c.HttpOnly, c.SameSite, c.Secure, c.Path)
			}
		}
		if age := in.Result().Cookies()[0].MaxAge; age != 30*24*60*60 {
			t.Errorf("the cookie lives %d s", age)
		}
		if c := out.Result().Cookies()[0]; c.MaxAge >= 0 || c.Value != "" {
			t.Error("the logout keeps the cookie")
		}
	}
}

func TestAHandlerReadsTheUserName(t *testing.T) {
	for login, want := range map[string]string{"": "local", testLogin: "ops"} {
		s := loginServer(t, queue.NewDB(testutil.DB(t)), login, io.Discard)
		s.mux.HandleFunc("GET /api/v1/who", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, requestUser(r)) })
		var cookie string
		if login != "" {
			cookie = logInAs(t, s)
		}
		if w := send(s, "GET", "/api/v1/who", "", "Cookie", cookie); w.Body.String() != want {
			t.Errorf("the handler reads %q, want %q", w.Body, want)
		}
		if w := send(s, "GET", "/api/v1/session", "", "Cookie", cookie); !strings.Contains(w.Body.String(), `"user":"`+want+`"`) {
			t.Errorf("the session route answers %s, want %q", w.Body, want)
		}
	}
}

func TestASessionAndATokenDoNotReplaceEachOther(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	cookie := logInAs(t, s)
	for _, r := range [][2]string{{"PUT", "/api/v1/operator/bot-model-calls"}, {"POST", "/api/v1/events"}, {"GET", "/api/v1/runtime/tools"}} {
		if got := answer(send(s, r[0], r[1], "{}", "Cookie", cookie)); got != "401" {
			t.Errorf("%s with only a session answers %q", r[1], got)
		}
	}
	if w := send(s, "PUT", "/api/v1/operator/bot-model-calls", `{"botModelCalls":false}`, "Authorization", "Bearer op"); w.Code != 200 {
		t.Errorf("the operator token alone answers %d on its own route", w.Code)
	}
	for _, token := range []string{"w", "i", "op"} {
		if got := answer(send(s, "GET", "/api/v1/settings", "", "Authorization", "Bearer "+token)); got != "401 login_required" {
			t.Errorf("settings with only the token %s answer %q", token, got)
		}
	}
}

func TestAForeignOriginCannotWriteWithASession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	if w := send(s, "PATCH", "/api/v1/settings", `{"model":"m1"}`, "Cookie", logInAs(t, s), "Origin", "https://evil.example"); w.Code != 403 {
		t.Fatalf("got %d", w.Code)
	}
}

func TestHealthIsShortWithoutASession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	cookie := logInAs(t, s)
	for _, tc := range []struct {
		name, peer, proxy, cookie string
		full                      bool
	}{
		{"another machine", "192.0.2.1:1", "", "", false},
		{"direct local call", "127.0.0.1:1", "", "", true},
		{"local call through a proxy", "127.0.0.1:1", "localhost:3000", "", false},
		{"session through a proxy", "127.0.0.1:1", "localhost:3000", cookie, true},
	} {
		r := httptest.NewRequest("GET", "http://localhost/api/v1/health", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-Host", tc.proxy)
		if tc.proxy == "" {
			r.Header.Del("X-Forwarded-Host")
		}
		r.Header.Set("Cookie", tc.cookie)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out["ok"] != true || out["build"] == nil {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		if keys := slices.Sorted(maps.Keys(out)); slices.Equal(keys, []string{"build", "ok"}) == tc.full {
			t.Errorf("%s: health holds %v", tc.name, keys)
		}
	}
}

func TestAnEmptyProxyHeaderIsNoDirectLocalCall(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "Forwarded"} {
		for _, values := range [][]string{{""}, {"", "192.0.2.1"}} {
			r := httptest.NewRequest("GET", "http://localhost/api/v1/health", nil)
			r.RemoteAddr = "127.0.0.1:1"
			r.Header[name] = values
			if directLocal(r) {
				t.Errorf("%s %q counts as a direct local call", name, values)
			}
			if name == "X-Forwarded-Host" {
				continue // hostGuard refuses an empty value before health answers
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
				t.Fatalf("%s %q: %d %s", name, values, w.Code, w.Body)
			}
			if keys := slices.Sorted(maps.Keys(out)); !slices.Equal(keys, []string{"build", "ok"}) {
				t.Errorf("%s %q: health holds %v", name, values, keys)
			}
		}
	}
}

func TestParseLoginRefusesAnInvalidValueWithoutPrintingIt(t *testing.T) {
	for i, v := range []string{"ops", ":", ":" + testPassword, "ops:", "ops:fifteen-chars-x", "Ops:" + testPassword, "o ps:" + testPassword,
		"local:" + testPassword, strings.Repeat("a", 41) + ":" + testPassword, "ops\n:" + testPassword, " ", testPassword} {
		_, err := ParseLogin(v)
		if err == nil || !strings.Contains(err.Error(), "MS_LOGIN is invalid; correct it") {
			t.Errorf("invalid case %d: accepted %v, or the message names no recovery", i, err == nil)
			continue
		}
		for _, secret := range []string{testPassword, "fifteen-chars-x"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error of invalid case %d holds the password", i)
			}
		}
	}
	for v, want := range map[string]Login{"": {}, "a.b_c-9:sixteen-chars-xx": {"a.b_c-9", "sixteen-chars-xx"}, "ops:with:colons:inside": {"ops", "with:colons:inside"},
		strings.Repeat("a", 40) + ":" + testPassword: {strings.Repeat("a", 40), testPassword}} {
		if got, err := ParseLogin(v); err != nil || got != want {
			t.Errorf("the valid value with the name %q: refused %v, or read wrongly", want.user, err != nil)
		}
	}
}

func TestNoLogLineAndNoAnswerHoldsThePasswordOrTheCookie(t *testing.T) {
	var log strings.Builder
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, &log)
	cookie := logInAs(t, s)
	const wrongName, wrongPassword = "entered-name", "entered-wrong-password"
	log.Reset()
	var seen strings.Builder
	seen.WriteString(send(s, "POST", "/api/v1/session", credentials(wrongName, wrongPassword)).Body.String())
	if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "level=WARN") {
		t.Fatalf("a failed login writes %d lines, want one warning", n)
	}
	for _, body := range []string{credentials("ops", testPassword), `{"user":"ops","password":"` + testPassword, `{"user":{"` + testPassword + `":1}}`,
		`{"password":["` + testPassword + `"]}`, testPassword} {
		seen.WriteString(send(s, "POST", "/api/v1/session", body).Body.String())
	}
	for _, r := range [][2]string{{"GET", "/api/v1/session"}, {"GET", "/api/v1/settings"}, {"GET", "/api/v1/health"}, {"GET", "/api/v1/unknown"},
		{"PUT", "/api/v1/operator/bot-model-calls"}, {"DELETE", "/api/v1/session"}} {
		seen.WriteString(send(s, r[0], r[1], "", "Cookie", cookie).Body.String())
		seen.WriteString(send(s, r[0], r[1], "", "Cookie", cookie+"0").Body.String())
	}
	for name, secret := range map[string]string{"password": testPassword, "cookie": strings.TrimPrefix(cookie, "ms_session="),
		"entered name": wrongName, "entered password": wrongPassword} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("a log line holds the %s", name)
		}
		if strings.Contains(seen.String(), secret) {
			t.Errorf("an answer holds the %s", name)
		}
	}
}
