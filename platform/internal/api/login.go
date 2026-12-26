package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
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

// ParseLogin reads the value of MS_LOGIN, <name>:<password>. An empty value is the zero Login. The error never holds
// the value.
func ParseLogin(v string) (Login, error) {
	if v == "" {
		return Login{}, nil
	}
	user, password, _ := strings.Cut(v, ":")
	if !loginName.MatchString(user) || user == localUser || utf8.RuneCountInString(password) < 16 {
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

// session is the cookie value of a session that ends at end, in Unix seconds. The password is the key and the name is
// signed, so a change of either ends every session.
func (l Login) session(end string) string {
	mac := hmac.New(sha256.New, []byte(l.password))
	mac.Write([]byte(l.user + "\n" + end))
	return end + "." + hex.EncodeToString(mac.Sum(nil))
}

// sessionUser returns the user name of a valid session cookie, else "". It reads every cookie of the name, because
// another program on the host can set one that the browser sends first.
func (s *Server) sessionUser(r *http.Request) string {
	for _, c := range r.CookiesNamed(sessionCookie) {
		end, _, _ := strings.Cut(c.Value, ".")
		at, err := strconv.ParseInt(end, 10, 64)
		if err == nil && hmac.Equal([]byte(c.Value), []byte(s.cfg.Login.session(end))) && s.sessionNow().Unix() < at {
			return s.cfg.Login.user
		}
	}
	return ""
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
		user := localUser
		if s.cfg.Login != (Login{}) {
			user = s.sessionUser(r)
			h, pattern := s.mux.Handler(r)
			_, open := h.(tokenRoute)
			open = open || pattern == "POST /api/v1/session" || pattern == "GET /api/v1/health" // health shortens its own answer
			if user == "" && !open {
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
	}
	if !decode(w, r, &b, 4<<10) {
		return
	}
	if !s.cfg.Login.matches(b.User, b.Password) {
		s.log.Warn("console login failed")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "wrong name or password", "code": "login_failed"})
		return
	}
	end := s.sessionNow().Add(sessionLife).Unix()
	setSession(w, r, s.cfg.Login.session(strconv.FormatInt(end, 10)), int(sessionLife.Seconds()))
	writeJSON(w, http.StatusOK, map[string]any{"user": s.cfg.Login.user, "login": true})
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
