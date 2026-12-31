package api

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

// tryLogin sends the right name and password with the values of the two code fields.
func tryLogin(s *Server, codes ...string) *httptest.ResponseRecorder {
	return send(s, "POST", "/api/v1/session", credentials("ops", testPassword, codes...))
}

// codeAt is the code of the authenticator at the clock of s, moved by some steps.
func codeAt(s *Server, secret string, steps int64) string {
	return totp(secret, s.sessionNow().Unix()/codeSeconds+steps)
}

func command(t *testing.T, s *Server) string {
	t.Helper()
	code, err := newRecoveryCode(t.Context(), s.st.DB, "ops")
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func openSetup(t *testing.T, s *Server, code string) factorSetup {
	t.Helper()
	w := tryLogin(s, code)
	var b struct{ Setup factorSetup }
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || w.Code != 200 || b.Setup.Secret == "" || len(b.Setup.RecoveryCode) != 16 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("the recovery code opens no setup: %d with %d cookies, %v", w.Code, len(w.Result().Cookies()), err)
	}
	return b.Setup
}

// setUp sets up an authenticator with the code of the step before, so two later codes stay valid at the same clock.
func setUp(t *testing.T, s *Server, code string) (factorSetup, string) {
	t.Helper()
	n := openSetup(t, s, code)
	return n, cookieOf(t, tryLogin(s, code, codeAt(s, n.Secret, -1)))
}

func cookieOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login answers %d with %d cookies", w.Code, len(w.Result().Cookies()))
	}
	return "ms_session=" + w.Result().Cookies()[0].Value
}

func withCookie(s *Server, cookie string) string {
	return answer(send(s, "GET", "/api/v1/settings", "", "Cookie", cookie))
}

func wantAnswer(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

const loginFailed, loggedOut, limited = "401 login_failed", "401 login_required", "429 login_limited"

func TestACookieThatIsSignedWithThePasswordAloneIsNoSession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	end := strconv.FormatInt(loginStart.Add(time.Hour).Unix(), 10)
	mac := hmac.New(sha256.New, []byte(testPassword))
	mac.Write([]byte("ops\n" + end))
	check := func(when string) {
		t.Helper()
		wantAnswer(t, when+", signed with the password", withCookie(s, "ms_session="+end+"."+hex.EncodeToString(mac.Sum(nil))), loggedOut)
		wantAnswer(t, when+", signed with an empty session key", withCookie(s, "ms_session="+s.cfg.Login.session("", end)), loggedOut)
	}
	check("new copy")
	wantAnswer(t, "name and password in a new copy", answer(tryLogin(s)), loginFailed)
	code := command(t, s)
	check("after the command")
	wantAnswer(t, "name and password after the command", answer(tryLogin(s)), loginFailed)
	setUp(t, s, code)
	check("after the setup")
}

func TestOnlyNamePasswordAndCodeTogetherGiveASession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	n, _ := setUp(t, s, command(t, s))
	good, first := codeAt(s, n.Secret, 0), ""
	for _, user := range []string{"ops", "OPS", "other", ""} {
		for _, password := range []string{testPassword, testPassword + "x", ""} {
			for _, code := range []string{"", "12345", codeAt(s, n.Secret, 2), "AAAABBBBCCCCDDDD", good} {
				if user == "ops" && password == testPassword && code == good {
					continue
				}
				w := send(s, "POST", "/api/v1/session", credentials(user, password, code))
				if first == "" {
					first = w.Body.String()
				}
				if answer(w) != loginFailed || w.Body.String() != first || len(w.Result().Cookies()) != 0 {
					t.Errorf("name %q, password of %d characters, code of %d: %d %s", user, len(password), len(code), w.Code, w.Body)
				}
			}
		}
	}
	if !strings.Contains(first, `"Wrong name, password or code. First login or lost phone: see the README."`) {
		t.Errorf("the refusal says %s", first)
	}
	wantAnswer(t, "the new session", withCookie(s, cookieOf(t, tryLogin(s, good[:3]+" "+good[3:]))), "200")
}

func TestWithoutALoginARowOfAnAuthenticatorChangesNothing(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	setUp(t, loginServer(t, st, testLogin, io.Discard), command(t, loginServer(t, st, testLogin, io.Discard)))
	var log strings.Builder
	s := loginServer(t, st, "", &log)
	s.WarnWithoutAuthenticator(t.Context())
	if w := send(s, "GET", "/api/v1/session", ""); strings.TrimSpace(w.Body.String()) != `{"login":false,"user":"local"}` || withCookie(s, "ms_session=x") != "200" ||
		tryLogin(s, "123456").Code != 404 || !strings.Contains(send(s, "GET", "/api/v1/health", "").Body.String(), `"stats"`) || log.Len() != 0 {
		t.Errorf("the copy without a login changed: %d %s, log %q", w.Code, w.Body, &log)
	}
}

func TestTheStartNamesTheCommandWhileNoAuthenticatorIsSetUp(t *testing.T) {
	var log strings.Builder
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, &log)
	warned := func() bool {
		log.Reset()
		s.WarnWithoutAuthenticator(t.Context())
		return strings.Contains(log.String(), "level=WARN") && strings.Contains(log.String(), "entry.sh recovery-code ops")
	}
	before, code := warned(), command(t, s)
	opened := warned()
	setUp(t, s, code)
	if !before || !opened || warned() {
		t.Errorf("a warning in a new copy: %v, after the command: %v, and the last log after the setup: %q", before, opened, &log)
	}
}

func TestTheCodesFollowRFC6238(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // the RFC's "12345678901234567890"
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130"} {
		if got := totp(secret, at/30); got != want {
			t.Errorf("at %d: %s, want %s", at, got, want)
		}
		for steps := int64(-3); steps <= 3; steps++ {
			for _, second := range []int64{0, 29} {
				now := time.Unix((at/30+steps)*30+second, 0)
				if now.Unix() < 0 {
					continue
				}
				if ok := codeStep(secret, want, 0, now) == at/30; ok != (steps >= -1 && steps <= 1) {
					t.Errorf("the code of %d, %d steps and %d s later: accepted %v", at, steps, second, ok)
				}
			}
		}
		if codeStep(secret, want, at/30, time.Unix(at, 0)) != 0 {
			t.Errorf("the code of %d works twice", at)
		}
	}
}

func TestACodeWorksOnce(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	s := loginServer(t, st, testLogin, io.Discard)
	n, _ := setUp(t, s, command(t, s))
	good := codeAt(s, n.Secret, 0)
	count := map[string]int{}
	for _, got := range together(8, func() string { return answer(tryLogin(s, good)) }) {
		count[got]++
	}
	if count["200"] != 1 || count[loginFailed] != 7 {
		t.Errorf("eight logins with one code: %v", count)
	}
	again := loginServer(t, st, testLogin, io.Discard)
	wantAnswer(t, "the same code after a restart", answer(tryLogin(again, good)), loginFailed)
	wantAnswer(t, "the next code after a restart", answer(tryLogin(again, codeAt(s, n.Secret, 1))), "200")
}

// together runs f n times at the same moment.
func together(n int, f func() string) []string {
	out, start := make([]string, n), make(chan struct{})
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() { <-start; out[i] = f() })
	}
	close(start)
	wg.Wait()
	return out
}

func TestANewAuthenticatorReplacesTheOldOne(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	code := command(t, s)
	old, oldCookie := setUp(t, s, code)
	typed := " " + strings.ToLower(old.RecoveryCode[:4]) + "-" + strings.ToLower(old.RecoveryCode[4:9]) + " " + old.RecoveryCode[9:]
	next, cookie := setUp(t, s, typed)
	if next.Secret == old.Secret || next.RecoveryCode == old.RecoveryCode || !strings.HasPrefix(next.Link, "otpauth://totp/Market%20Signals:ops?") || !strings.Contains(next.Link, "secret="+next.Secret) {
		t.Error("the second setup repeats the key or the recovery code, or its link is wrong")
	}
	if _, err := s.st.DB.Exec(`INSERT INTO login_passkeys VALUES ('id', 'ops', 'console.test', 'key', '2026-01-05T12:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, "the first recovery code", answer(tryLogin(s, code)), loginFailed)
	wantAnswer(t, "the used recovery code", answer(tryLogin(s, old.RecoveryCode)), loginFailed)
	wantAnswer(t, "a code of the old authenticator", answer(tryLogin(s, codeAt(s, old.Secret, 0))), loginFailed)
	wantAnswer(t, "the old session", withCookie(s, oldCookie), loggedOut)
	wantAnswer(t, "the session of the setup", withCookie(s, cookie), "200")
	wantAnswer(t, "a code of the new authenticator", answer(tryLogin(s, codeAt(s, next.Secret, 0))), "200")
	var passkeys int
	setUp(t, s, next.RecoveryCode)
	if err := s.st.DB.QueryRow(`SELECT count(*) FROM login_passkeys`).Scan(&passkeys); err != nil || passkeys != 0 {
		t.Errorf("%d passkeys stay after the next setup (%v)", passkeys, err)
	}
}

func TestAnUnfinishedSetupKeepsEverythingOld(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	s := loginServer(t, st, testLogin, io.Discard)
	old, cookie := setUp(t, s, command(t, s))
	first := openSetup(t, s, old.RecoveryCode)
	wantAnswer(t, "a wrong first code", answer(tryLogin(s, old.RecoveryCode, "12345")), loginFailed)
	if openSetup(t, s, old.RecoveryCode) != first {
		t.Error("the same recovery code shows another key while the api runs")
	}
	again := loginServer(t, st, testLogin, io.Discard)
	wantAnswer(t, "the old session after a restart", withCookie(again, cookie), "200")
	wantAnswer(t, "the first code of the lost setup", answer(tryLogin(again, old.RecoveryCode, codeAt(s, first.Secret, 0))), loginFailed)
	if openSetup(t, again, old.RecoveryCode).Secret == first.Secret {
		t.Error("the key of the open setup survived a restart")
	}
	wantAnswer(t, "the old authenticator", answer(tryLogin(again, codeAt(s, old.Secret, 0))), "200")
	setUp(t, again, old.RecoveryCode)
}

func TestTheCommandEndsAnOpenSetupAndEverySession(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	old, cookie := setUp(t, s, command(t, s))
	open := openSetup(t, s, old.RecoveryCode)
	// the page of the setup is lost here, so the person has no recovery code and runs the command
	code := command(t, s)
	wantAnswer(t, "the end of the old setup", answer(tryLogin(s, old.RecoveryCode, codeAt(s, open.Secret, 0))), loginFailed)
	wantAnswer(t, "the old session", withCookie(s, cookie), loggedOut)
	wantAnswer(t, "the old authenticator", answer(tryLogin(s, codeAt(s, old.Secret, 0))), loginFailed)
	n, _ := setUp(t, s, code)
	if n.Secret == open.Secret || n.RecoveryCode == open.RecoveryCode {
		t.Error("the new code shows the old key or the old next recovery code")
	}
	wantAnswer(t, "the new authenticator", answer(tryLogin(s, codeAt(s, n.Secret, 0))), "200")
}

func TestASetupRepairsATimeStepInTheFuture(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	s.sessionNow = func() time.Time { return loginStart.Add(48 * time.Hour) }
	ahead, _ := setUp(t, s, command(t, s))
	s.sessionNow = func() time.Time { return loginStart }
	wantAnswer(t, "a right code after the correction", answer(tryLogin(s, codeAt(s, ahead.Secret, 0))), loginFailed)
	n, _ := setUp(t, s, ahead.RecoveryCode)
	wantAnswer(t, "a code after the next setup", answer(tryLogin(s, codeAt(s, n.Secret, 0))), "200")
}

func TestTenWrongCodesInADayStopFurtherCodes(t *testing.T) {
	st := queue.NewDB(testutil.DB(t))
	s := loginServer(t, st, testLogin, io.Discard)
	at := func(s *Server, after time.Duration) { s.sessionNow = func() time.Time { return loginStart.Add(after) } }
	n, cookie := setUp(t, s, command(t, s))
	const wrong = "AAAABBBBCCCCDDDD" // the form of a recovery code, so it never matches a code of six digits by chance
	for range 9 {
		wantAnswer(t, "a wrong value", answer(tryLogin(s, wrong)), loginFailed)
	}
	wantAnswer(t, "a good login after nine wrong values", answer(tryLogin(s, codeAt(s, n.Secret, 0))), "200")

	at(s, time.Hour)
	count := map[string]int{}
	for i, got := range together(30, func() string { return answer(tryLogin(s, wrong)) }) {
		if count[got]++; got != loginFailed && got != limited {
			t.Errorf("attempt %d: %q", i, got)
		}
	}
	if count[loginFailed] != 10 || count[limited] != 20 {
		t.Errorf("30 wrong codes at the same moment: %v", count)
	}
	again := loginServer(t, st, testLogin, io.Discard)
	at(again, 2*time.Hour)
	w := tryLogin(again, codeAt(again, n.Secret, 0))
	if answer(w) != limited || w.Header().Get("Retry-After") != strconv.Itoa(23*60*60) || !strings.Contains(w.Body.String(), "recovery code") || !strings.Contains(w.Body.String(), "README") {
		t.Errorf("a right code after a restart: %s, Retry-After %q, %s", answer(w), w.Header().Get("Retry-After"), w.Body)
	}
	wantAnswer(t, "a wrong password", answer(send(again, "POST", "/api/v1/session", credentials("ops", "another-fake-password", wrong))), loginFailed)
	wantAnswer(t, "an open session", withCookie(again, cookie), "200")
	openSetup(t, again, n.RecoveryCode)
	at(again, 25*time.Hour)
	wantAnswer(t, "a wrong code after 24 hours", answer(tryLogin(again, wrong)), loginFailed)
	wantAnswer(t, "a login after 24 hours", answer(tryLogin(again, codeAt(again, n.Secret, 0))), "200")

	for range 11 {
		tryLogin(again, wrong)
	}
	wantAnswer(t, "the next limit", answer(tryLogin(again, wrong)), limited)
	n, _ = setUp(t, again, command(t, again))
	wantAnswer(t, "a login after the command", answer(tryLogin(again, codeAt(again, n.Secret, 0))), "200")
}

func TestAWrongNameOrPasswordNeverCounts(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	n, _ := setUp(t, s, command(t, s))
	var before, after int
	conn, err := s.st.DB.Conn(t.Context()) // data_version changes on this connection with each write of another one
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	version := func(to *int) {
		if err := conn.QueryRowContext(t.Context(), `PRAGMA data_version`).Scan(to); err != nil {
			t.Fatal(err)
		}
	}
	version(&before)
	for i := range 200 {
		c := [][2]string{{"ops", "another-fake-password"}, {"other", testPassword}}[i%2]
		if got := answer(send(s, "POST", "/api/v1/session", credentials(c[0], c[1], "123456"))); got != loginFailed {
			t.Fatalf("attempt %d: %q", i, got)
		}
	}
	if version(&after); before != after {
		t.Error("a wrong name or password writes to the database")
	}
	wantAnswer(t, "a good login", answer(tryLogin(s, codeAt(s, n.Secret, 0))), "200")
}

func TestAFailedReadOfTheAuthenticatorIsNoLogout(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	n, cookie := setUp(t, s, command(t, s))
	if _, err := s.st.DB.Exec(`ALTER TABLE login_factors RENAME TO moved`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path, token, body, want string }{
		{"GET", "/api/v1/settings", "", "", "500"}, {"GET", "/api/v1/unknown", "", "", "500"}, {"GET", "/api/v1/health", "", "", "200"},
		{"PUT", "/api/v1/operator/bot-model-calls", "op", `{"botModelCalls":false}`, "200"}, {"POST", "/api/v1/events", "i", "no JSON", "400"},
	} {
		w := send(s, c.method, c.path, c.body, "Cookie", cookie, "Authorization", "Bearer "+c.token)
		if got := strconv.Itoa(w.Code); got != c.want || strings.Contains(w.Body.String(), "login_") || strings.Contains(w.Body.String(), `"stats"`) {
			t.Errorf("%s %s: %s %s, want %s", c.method, c.path, got, w.Body, c.want)
		}
	}
	if w := workerCall(s, "GET", "/api/v1/runtime/tools", cookie); w.Code != 200 {
		t.Errorf("the worker gets %d", w.Code)
	}
	if w := tryLogin(s, codeAt(s, n.Secret, 0)); w.Code != 500 || len(w.Result().Cookies()) != 0 {
		t.Errorf("a login answers %d", w.Code)
	}
}

// workerCall sends the token of the worker over loopback.
func workerCall(s *Server, method, path, cookie string) *httptest.ResponseRecorder {
	r := workerReq(method, path, "{}", "w", "127.0.0.1:5000")
	r.Header.Set("Cookie", cookie)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// The refusals answer before the store is read, so they need no database.
func TestEachRuntimeRouteAnswersOnlyADirectLocalCall(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`m\.Handle\("(\w+) (/api/v1/runtime/[^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) != 10 {
		t.Fatalf("read %d runtime routes from server.go, want 10", len(routes))
	}
	for _, login := range []string{"", testLogin} {
		s := loginServer(t, nil, login, io.Discard)
		for _, m := range routes {
			for _, path := range []string{m[2], strings.Replace(m[2], "runtime", "%72untime", 1)} {
				for _, c := range []struct {
					token, remote, proxy string
					want                 int
				}{{"w", "127.0.0.1:5000", "X-Forwarded-Host", 404}, {"w", "127.0.0.1:5000", "X-Forwarded-For", 404}, {"w", "127.0.0.1:5000", "Forwarded", 404},
					{"w", "192.0.2.1:5000", "", 404}, {"w", "not-an-address", "", 404}, {"", "127.0.0.1:5000", "", 401}, {"i", "192.0.2.1:5000", "X-Forwarded-Host", 401}} {
					r := workerReq(m[1], path, "{}", c.token, c.remote)
					if c.proxy != "" {
						r.Header.Set(c.proxy, "127.0.0.1:8080") // an allowed host, so only the check of the route refuses
					}
					w := httptest.NewRecorder()
					s.Handler().ServeHTTP(w, r)
					if w.Code != c.want {
						t.Errorf("%s %s with token %q from %s, %s: %d, want %d", m[1], path, c.token, c.remote, c.proxy, w.Code, c.want)
					}
				}
			}
		}
	}
}

func TestAnOpenStreamEndsWithItsSession(t *testing.T) {
	for _, c := range []struct {
		name, login string
		end         func(*Server)
	}{
		{"the command", testLogin, func(s *Server) { command(t, s) }},
		{"an expired session", testLogin, nil},
		{"no login", "", nil},
	} {
		s := loginServer(t, queue.NewDB(testutil.DB(t)), c.login, io.Discard)
		s.pingEvery = 5 * time.Millisecond
		clock := make(chan time.Time, 1)
		clock <- loginStart
		s.sessionNow = func() time.Time { now := <-clock; clock <- now; return now }
		hs := httptest.NewServer(s.Handler())
		t.Cleanup(hs.Close)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		r, _ := http.NewRequestWithContext(ctx, "GET", hs.URL+"/api/v1/stream", nil)
		if c.login != "" {
			r.Header.Set("Cookie", logInAs(t, s))
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		lines := bufio.NewScanner(resp.Body)
		pings := func(n int) (seen int) {
			for seen < n && lines.Scan() {
				if lines.Text() == ": ping" {
					seen++
				}
			}
			return seen
		}
		if pings(3) != 3 {
			t.Fatalf("%s: the stream ends while the session is valid: %v", c.name, lines.Err())
		}
		if c.end != nil {
			c.end(s)
		} else {
			<-clock
			clock <- loginStart.Add(31 * 24 * time.Hour)
		}
		// far more pings than can wait in the buffers of the connection
		if ended := pings(200) < 200; ended != (c.login != "") || (ended && lines.Err() != nil) {
			t.Errorf("%s: the stream ended %v, %v", c.name, ended, lines.Err())
		}
	}
}

func TestADatabaseOfTheVersionBeforeNeedsOneRecoveryCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eighteen.db")
	d, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	before := fstest.MapFS{}
	names, _ := fs.Glob(migrations.SQLite, "*.sql")
	for _, name := range names[:18] {
		data, _ := fs.ReadFile(migrations.SQLite, name)
		before[name] = &fstest.MapFile{Data: data}
	}
	if err := db.MigrateSQLite(t.Context(), d, before); err != nil {
		t.Fatal(err)
	}
	testutil.StoreSettings(t, d, map[string]any{"model": "kept-model"})
	if code, err := RecoveryCode(t.Context(), path, "ops", testLogin); err == nil || code != "" || !strings.Contains(err.Error(), "start this version once") {
		t.Errorf("the command on the old database: %v", err)
	}
	if err := db.MigrateSQLite(t.Context(), d, migrations.SQLite); err != nil {
		t.Fatal(err)
	}
	s := loginServer(t, queue.NewDB(d), testLogin, io.Discard)
	wantAnswer(t, "name and password", answer(tryLogin(s)), loginFailed)
	if w := send(s, "PUT", "/api/v1/operator/bot-model-calls", `{"botModelCalls":false}`, "Authorization", "Bearer op"); w.Code != 200 {
		t.Errorf("the operator route answers %d", w.Code)
	}
	if w := workerCall(s, "GET", "/api/v1/runtime/tools", ""); w.Code != 200 {
		t.Errorf("the worker route answers %d", w.Code)
	}
	code, err := RecoveryCode(t.Context(), path, "ops", testLogin)
	if err != nil {
		t.Fatal(err)
	}
	_, cookie := setUp(t, s, code)
	if w := send(s, "GET", "/api/v1/settings", "", "Cookie", cookie); !strings.Contains(w.Body.String(), "kept-model") {
		t.Errorf("the settings after the update: %d %s", w.Code, w.Body)
	}
}

func TestTheCommandAfterTheRestoreOfAnOlderBackup(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	old, cookie := setUp(t, s, command(t, s))
	backup := filepath.Join(t.TempDir(), "backup.db")
	if _, err := s.st.DB.Exec(`VACUUM INTO ?`, backup); err != nil {
		t.Fatal(err)
	}
	setUp(t, s, old.RecoveryCode)

	code, err := RecoveryCode(t.Context(), backup, "ops", "") // the pod of a restore has no MS_LOGIN
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(t.Context(), backup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	restored := loginServer(t, queue.NewDB(d), testLogin, io.Discard)
	wantAnswer(t, "the old session", withCookie(restored, cookie), loggedOut)
	wantAnswer(t, "the old recovery code", answer(tryLogin(restored, old.RecoveryCode)), loginFailed)
	wantAnswer(t, "the old authenticator", answer(tryLogin(restored, codeAt(s, old.Secret, 0))), loginFailed)
	setUp(t, restored, code)
}

func TestTheCommandRefusesAndChangesNothing(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	n, cookie := setUp(t, s, command(t, s))
	var seq int
	var schema, path string
	if err := s.st.DB.QueryRow(`PRAGMA database_list`).Scan(&seq, &schema, &path); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ what, path, name, login, want string }{
		{"no database", filepath.Join(t.TempDir(), "none.db"), "ops", testLogin, "start this version once"},
		{"an empty file", empty, "ops", testLogin, "start this version once"},
		{"another name", path, "other", testLogin, "use the name of MS_LOGIN"},
		{"an invalid MS_LOGIN", path, "ops", "ops:short", "correct it"},
		{"no name", path, "", "", "use the name of MS_LOGIN"},
		{"capitals", path, "Ops", "", "use the name of MS_LOGIN"},
		{"the name of a copy without a login", path, "local", "", "use the name of MS_LOGIN"},
	} {
		if code, err := RecoveryCode(t.Context(), c.path, c.name, c.login); err == nil || code != "" || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.what, err, c.want)
		}
		if files, _ := filepath.Glob(filepath.Join(filepath.Dir(c.path), "*")); c.path != path && len(files) != strings.Count(c.path, "empty") {
			t.Errorf("%s: the refusal left %v", c.what, files)
		}
	}
	if fi, err := os.Stat(empty); err != nil || fi.Size() != 0 {
		t.Errorf("the empty file changed: %v", err)
	}
	wantAnswer(t, "the session after the refusals", withCookie(s, cookie), "200")
	wantAnswer(t, "the authenticator after the refusals", answer(tryLogin(s, codeAt(s, n.Secret, 0))), "200")
}

func TestNoLogLineAndOnlyTheOpenSetupHoldASecretOfTheAuthenticator(t *testing.T) {
	var log, seen strings.Builder
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, &log)
	code := command(t, s)
	w := tryLogin(s, code)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the answer with the key has Cache-Control %q", w.Header().Get("Cache-Control"))
	}
	n := openSetup(t, s, code)
	opened := log.String()
	if strings.Count(opened, `level=WARN msg="the setup of an authenticator was opened"`+"\n") != 2 {
		t.Error("the log does not hold one warning without attributes for each opened setup")
	}
	for name, value := range map[string]string{"name": "ops", "password": testPassword, "recovery code": code, "secret": n.Secret, "next recovery code": n.RecoveryCode} {
		if strings.Contains(opened, value) {
			t.Errorf("the log of the opened setup holds the %s", name)
		}
	}
	good, typed := codeAt(s, n.Secret, 0), "ZZZZYYYYXXXXWWWW"
	for _, codes := range [][]string{{code, "000000"}, {code, good}, {good}, {typed}, {code}, {codeAt(s, n.Secret, 1)}} {
		seen.WriteString(tryLogin(s, codes...).Body.String())
	}
	for range 11 {
		seen.WriteString(tryLogin(s, typed).Body.String())
	}
	s.WarnWithoutAuthenticator(t.Context())
	var row, key string
	if err := s.st.DB.QueryRow(`SELECT json_array(user, secret, session_key, recovery_hash, last_step, wrong_codes, first_wrong_at), session_key FROM login_factors`).Scan(&row, &key); err != nil || len(key) < 26 {
		t.Fatalf("a session key of %d characters (%v)", len(key), err)
	}
	for name, secret := range map[string]string{"secret": n.Secret, "session key": key, "recovery code": code, "next recovery code": n.RecoveryCode, "code": good, "entered value": typed} {
		if strings.Contains(log.String(), secret) || strings.Contains(seen.String(), secret) {
			t.Errorf("a log line or another answer holds the %s", name)
		}
		if strings.HasSuffix(name, "recovery code") && strings.Contains(strings.ToUpper(row), secret) {
			t.Errorf("the row holds the %s", name)
		}
	}
	if want := fmt.Sprintf("%x", sha256.Sum256([]byte(n.RecoveryCode))); !strings.Contains(row, want) {
		t.Error("the row does not hold the SHA-256 value of the next recovery code")
	}
}
