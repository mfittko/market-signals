package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

const (
	codeSeconds   = 30 // one time step of the authenticator
	maxWrongCodes = 10
	wrongCodeSpan = 24 * time.Hour
)

// factor is the row of one login name. The zero value stands for a name without a row.
type factor struct {
	secret, sessionKey, recoveryHash string
	lastStep, wrong                  int64
	firstWrong                       sql.NullTime
}

func readFactor(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, user string) (factor, error) {
	var f factor
	err := q.QueryRowContext(ctx, `SELECT secret, session_key, recovery_hash, last_step, wrong_codes, first_wrong_at FROM login_factors WHERE user = $1`, user).
		Scan(&f.secret, &f.sessionKey, &f.recoveryHash, &f.lastStep, &f.wrong, &f.firstWrong)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return f, err
}

// replaceFactor writes a whole new row, which also ends all sessions, clears the count and removes the passkeys.
func replaceFactor(ctx context.Context, tx *sql.Tx, user string, f factor) error {
	_, err := tx.ExecContext(ctx, `REPLACE INTO login_factors (user, secret, session_key, recovery_hash, last_step) VALUES ($1, $2, $3, $4, $5)`,
		user, f.secret, f.sessionKey, f.recoveryHash, f.lastStep)
	return err
}

// factorSetup is what the login page shows for a new authenticator.
type factorSetup struct {
	Secret       string `json:"secret"`
	Link         string `json:"link"`
	RecoveryCode string `json:"recoveryCode"` // the next one
}

func newSetup(user string) factorSetup {
	key := make([]byte, 20) // the length of SHA-1, which RFC 4226 recommends
	rand.Read(key)
	secret := base32.StdEncoding.EncodeToString(key)
	return factorSetup{secret, "otpauth://totp/Market%20Signals:" + user + "?secret=" + secret + "&issuer=Market%20Signals", randomCode()}
}

// randomCode is a recovery code: 16 characters of A to Z and 2 to 7, which are 80 random bits.
func randomCode() string { return rand.Text()[:16] }

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// cleanCode removes what a person or an app adds to a code.
func cleanCode(v string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(v))
}

// totp is the code of RFC 6238 for a time step, with SHA-1 and six digits, which every authenticator supports.
func totp(secret string, step int64) string {
	key, _ := base32.StdEncoding.DecodeString(secret)
	mac := hmac.New(sha1.New, key)
	binary.Write(mac, binary.BigEndian, step)
	sum := mac.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(sum[sum[19]&15:])&0x7fffffff%1_000_000)
}

// codeStep returns the time step of code when it is the present one or a direct neighbour, and later than after, else 0.
func codeStep(secret, code string, after int64, now time.Time) int64 {
	present := now.Unix() / codeSeconds
	for step := max(after+1, present-1); step <= present+1; step++ {
		if hmac.Equal([]byte(totp(secret, step)), []byte(code)) {
			return step
		}
	}
	return 0
}

// codeResult is the outcome of the code check: a session key for a login, else an open setup, else the time until the
// next attempt, else a refusal.
type codeResult struct {
	sessionKey string
	setup      *factorSetup
	wait       time.Duration
}

// checkCode checks the code of a request with the right name and password, and stores the result in the same write
// transaction. db.Write runs one transaction at a time, which also guards s.setup.
func (s *Server) checkCode(ctx context.Context, code, newCode string) (codeResult, error) {
	user, now, hash := s.cfg.Login.user, s.sessionNow(), hashCode(code)
	var out codeResult
	err := db.Write(ctx, s.st.DB, func(tx *sql.Tx) error {
		f, err := readFactor(ctx, tx, user)
		if err != nil {
			return err
		}
		if hmac.Equal([]byte(hash), []byte(f.recoveryHash)) {
			if s.setupHash != hash {
				s.setup, s.setupHash = newSetup(user), hash
			}
			if newCode == "" {
				open := s.setup
				out.setup = &open
				return nil
			}
			step := codeStep(s.setup.Secret, newCode, 0, now)
			if step == 0 {
				return nil
			}
			out.sessionKey = rand.Text()
			return replaceFactor(ctx, tx, user, factor{secret: s.setup.Secret, sessionKey: out.sessionKey, recoveryHash: hashCode(s.setup.RecoveryCode), lastStep: step})
		}
		if f.secret == "" {
			return nil // no code can work yet, so none counts
		}
		wait := f.firstWrong.Time.Add(wrongCodeSpan).Sub(now)
		if f.wrong >= maxWrongCodes && wait > 0 {
			out.wait = wait
			return nil
		}
		if step := codeStep(f.secret, code, f.lastStep, now); step != 0 {
			out.sessionKey = f.sessionKey
			_, err = tx.ExecContext(ctx, `UPDATE login_factors SET last_step = $1, wrong_codes = 0, first_wrong_at = NULL WHERE user = $2`, step, user)
			return err
		}
		if f.wrong == 0 || wait <= 0 {
			f.wrong, f.firstWrong.Time = 0, now
		}
		_, err = tx.ExecContext(ctx, `UPDATE login_factors SET wrong_codes = $1, first_wrong_at = $2 WHERE user = $3`, f.wrong+1, db.TS(f.firstWrong.Time), user)
		return err
	})
	return out, err
}

// WarnWithoutAuthenticator logs the way to the first login while a login is configured and nobody can log in.
func (s *Server) WarnWithoutAuthenticator(ctx context.Context) {
	if s.cfg.Login == (Login{}) {
		return
	}
	if f, err := readFactor(ctx, s.st.DB, s.cfg.Login.user); err != nil {
		s.log.Error("the authenticator cannot be read, so nobody can log in", "err", err)
	} else if f.secret == "" {
		s.log.Warn("no authenticator is set up, so nobody can log in; create a recovery code and log in with it",
			"container", "/app/platform/deploy/entry.sh recovery-code "+s.cfg.Login.user, "program", "api -db <database file> -recovery-code "+s.cfg.Login.user)
	}
}

// RecoveryCode stores a new recovery code for the login name in the database at path and returns it. It removes the
// authenticator and ends all sessions. login is the value of MS_LOGIN. No error changes the database.
func RecoveryCode(ctx context.Context, path, name, login string) (string, error) {
	l, err := ParseLogin(login)
	if err != nil {
		return "", err
	}
	if !validName(name) || l != (Login{}) && l.user != name {
		return "", fmt.Errorf("the login name %q is invalid or not the configured one; use the name of MS_LOGIN", name)
	}
	const older = "start this version once, then create the recovery code again"
	// SQLite would create a missing file and write to an empty one
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		return "", fmt.Errorf("there is no database at %s; %s", path, older)
	}
	d, err := db.Open(ctx, path)
	if err != nil {
		return "", err
	}
	defer d.Close()
	code, err := newRecoveryCode(ctx, d, name)
	if err != nil && strings.Contains(err.Error(), "no such table") {
		err = fmt.Errorf("the database is from an older version; %s", older)
	}
	return code, err
}

func newRecoveryCode(ctx context.Context, d *sql.DB, user string) (string, error) {
	code := randomCode()
	if err := db.Write(ctx, d, func(tx *sql.Tx) error {
		return replaceFactor(ctx, tx, user, factor{recoveryHash: hashCode(code)})
	}); err != nil {
		return "", err
	}
	return code, nil
}
