package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	sessionCookie = "ms_session"
	sessionLife   = 30 * 24 * time.Hour
	localUser     = "local" // the user name of every request while no login is configured
)

// Login is the one console login of this copy. The zero value means that no login is configured.
type Login struct{ user, password string }

var loginName = regexp.MustCompile(`^[a-z0-9._-]{1,40}$`)

func validName(user string) bool { return loginName.MatchString(user) && user != localUser }

// ParseLogin reads the value of MS_LOGIN, <name>:<password>. An empty value is the zero Login. The error never holds
// the value.
func ParseLogin(v string) (Login, error) {
	if v == "" {
		return Login{}, nil
	}
	user, password, _ := strings.Cut(v, ":")
	if !validName(user) || utf8.RuneCountInString(password) < 16 {
		return Login{}, errors.New("MS_LOGIN is invalid; correct it to <name>:<password>, with a name of 1 to 40 characters of a-z, 0-9, '.', '_' and '-' " +
			"that is not \"local\" and a password of at least 16 characters, or remove it to run without a login on loopback")
	}
	return Login{user, password}, nil
}

// matches compares digests of both fields every time, so the duration tells neither which one is wrong nor a length.
func (l Login) matches(user, password string) bool {
	same := func(a, b string) int {
		x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
		return subtle.ConstantTimeCompare(x[:], y[:])
	}
	return same(user, l.user)&same(password, l.password) == 1
}

// session is the cookie value of a session that ends at end, in Unix seconds. The password and the session key of the
// database sign it together with the name, so a change of any of them ends every session.
func (l Login) session(sessionKey, end string) string {
	mac := hmac.New(sha256.New, []byte(l.password+"\n"+sessionKey))
	mac.Write([]byte(l.user + "\n" + end))
	return end + "." + hex.EncodeToString(mac.Sum(nil))
}

// sessionUser returns the user name of a valid session cookie, else "". Without a login it is the local user. It reads
// every cookie of the name, because another program on the host can set one that the browser sends first.
func (s *Server) sessionUser(r *http.Request) (string, error) {
	if s.cfg.Login == (Login{}) {
		return localUser, nil
	}
	cookies := r.CookiesNamed(sessionCookie)
	if len(cookies) == 0 {
		return "", nil
	}
	f, err := readFactor(r.Context(), s.st.DB, s.cfg.Login.user)
	if err != nil || f.sessionKey == "" { // without a key, the password alone would sign a session
		return "", err
	}
	for _, c := range cookies {
		end, _, _ := strings.Cut(c.Value, ".")
		at, err := strconv.ParseInt(end, 10, 64)
		if err == nil && hmac.Equal([]byte(c.Value), []byte(s.cfg.Login.session(f.sessionKey, end))) && s.sessionNow().Unix() < at {
			return s.cfg.Login.user, nil
		}
	}
	return "", nil
}

type userKey struct{}

// requestUser is the user name of a request. It is "" only for a request that loginGuard let pass without a session.
func requestUser(r *http.Request) string {
	user, _ := r.Context().Value(userKey{}).(string)
	return user
}

// tokenRoute marks a route that checks its own bearer token, so loginGuard asks it for no session.
type tokenRoute struct{ http.Handler }

// loginGuard refuses a request without a session while a login is configured. It asks the mux for the route that will
// answer, so an encoded or unclean path cannot pass as an exception, and a new or unknown route needs a session.
func (s *Server) loginGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := s.sessionUser(r)
		if user == "" {
			h, pattern := s.mux.Handler(r)
			_, open := h.(tokenRoute)
			open = open || pattern == "POST /api/v1/session" || pattern == "GET /api/v1/health" // health shortens its own answer
			if !open && err != nil {
				s.fail500(w, err)
				return
			}
			if !open {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "login required", "code": "login_required"})
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
	})
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": requestUser(r), "login": s.cfg.Login != (Login{})})
}

func (s *Server) logIn(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Login == (Login{}) {
		http.NotFound(w, r)
		return
	}
	var b struct {
		User     string `json:"user"`
		Password string `json:"password"`
		Code     string `json:"code"`    // of the authenticator, or the recovery code
		NewCode  string `json:"newCode"` // the first code of a new authenticator, beside the recovery code
	}
	if !decode(w, r, &b, 4<<10) {
		return
	}
	var res codeResult
	if s.cfg.Login.matches(b.User, b.Password) { // a wrong name or password does not reach the database, so nobody else can use up the limit
		var err error
		if res, err = s.checkCode(r.Context(), cleanCode(b.Code), cleanCode(b.NewCode)); err != nil {
			s.fail500(w, err)
			return
		}
	}
	switch {
	case res.sessionKey != "":
		end := s.sessionNow().Add(sessionLife).Unix()
		setSession(w, r, s.cfg.Login.session(res.sessionKey, strconv.FormatInt(end, 10)), int(sessionLife.Seconds()))
		writeJSON(w, http.StatusOK, map[string]any{"user": s.cfg.Login.user, "login": true})
	case res.setup != nil:
		s.log.Warn("the setup of an authenticator was opened")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"setup": res.setup})
	case res.wait > 0:
		s.log.Warn("console login refused after too many wrong codes; somebody knows the name and the password")
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(res.wait.Seconds()))))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"code": "login_limited",
			"error": "Too many wrong codes in 24 hours. Log in with the recovery code, or wait. Without the recovery code, see the README for the command that creates one."})
	default:
		s.log.Warn("console login failed")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "login_failed",
			"error": "Wrong name, password or code. First login or lost phone: see the README."})
	}
}

func (s *Server) logOut(w http.ResponseWriter, r *http.Request) {
	setSession(w, r, "", -1)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// setSession sets the cookie for every path, because the console server reads it on page requests. The api itself
// never sees TLS, so the Origin of the page decides about Secure.
func setSession(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(r.Header.Get("Origin"), "https://")})
}
