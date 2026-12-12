// Package prompt stores gate overrides. Only the advisory rules can be replaced.
package prompt

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// Match scripts/supertrend.mjs, including its code-owned verdict instructions.
const (
	filterRules   = "You filter intraday supertrend flip alerts for a leveraged oil/index CFD trader. Given the current flip, recent candles, the fetched-window backtest, past signals with realized 30-minute outcomes, and the trader's notes, decide if this alert deserves attention. Timestamps are in the trader's local timezone (current.timezone) — quote them as-is. Suppress likely chop: rapidly alternating recent flips with negative outcomes, price mid-range, weak impulse. Use volumeContext: a flip on volume well above the recent average is conviction; a flip on thin volume is suspect. When present, traderMemories lists the trader's standing rules — advisory context, never a substitute for the chop/volume checks above. When present, a sentinel block carries cached breaking-news headlines and an escalation flag from free geopolitical/macro sources — advisory context to weigh, never a reason to bypass the chop/volume checks above."
	filterSuffix  = " Reply JSON: {\"alert\": boolean, \"reason\": \"<max 90 chars>\"}."
	recheckRules  = "You re-check a supertrend flip alert some time after it fired, for a leveraged oil/index CFD trader. Given the original flip (time, side, entry price), the axis-gate snapshot recorded at flip time, the candles and price path since the flip, and the realized excursion (current, best, and worst direction-adjusted move since entry, as a percent of entry price), decide whether the setup is: valid (the original thesis still holds, no clear invalidation yet), played-out (the anticipated move already happened — entering or holding now is chasing a stale edge), or invalidated (price action broke the thesis, e.g. it reversed back through the flip level or the trend rolled over). Timestamps are already in the trader's local timezone — quote them as-is."
	recheckSuffix = " Reply JSON: {\"verdict\": \"valid\" | \"played-out\" | \"invalidated\", \"reason\": \"<max 90 chars>\"}."
)

var (
	ErrGate    = errors.New("gate must be one of: filter, recheck")
	ErrPrompt  = errors.New("prompt must be 1-4000 chars")
	ErrCreator = errors.New("createdBy must be chat|manual")
	ErrUnknown = errors.New("unknown gate prompt")
)

type Saved struct {
	ID      int64  `json:"id"`
	Gate    string `json:"gate"`
	Version int    `json:"version"`
}

type Draft struct {
	Saved
	Prompt    string `json:"prompt"`
	CreatedBy string `json:"created_by"`
	CreatedAt string `json:"created_at"`
	Active    int    `json:"active"`
}

type Gate struct {
	Toolset       []string `json:"toolset"`
	Prompt        string   `json:"prompt"`
	PromptVersion any      `json:"promptVersion"`
	Drafts        []Draft  `json:"drafts"`
}

func validate(gate, text, by string) error {
	if gate != "filter" && gate != "recheck" {
		return ErrGate
	}
	if text == "" || len(utf16.Encode([]rune(text))) > 4000 {
		return ErrPrompt
	}
	if by != "chat" && by != "manual" {
		return ErrCreator
	}
	return nil
}

func trim(text string) string {
	return strings.TrimFunc(text, func(r rune) bool { return r == 0xfeff || (r != 0x85 && unicode.IsSpace(r)) })
}

func Save(ctx context.Context, d *sql.DB, gate, text, by string) (Saved, error) {
	text = trim(text)
	if err := validate(gate, text, by); err != nil {
		return Saved{}, err
	}
	s := Saved{Gate: gate}
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO prompt_versions(gate,version,prompt,created_by,created_at,active,local)
			SELECT $1,COALESCE(MAX(version),0)+1,$2,$3,$4,0,1 FROM prompt_versions WHERE gate=$1
			RETURNING id,version`, gate, text, by, db.TS(time.Now())).Scan(&s.ID, &s.Version)
	})
	return s, err
}

func SetActive(ctx context.Context, d *sql.DB, id int64, active bool) (string, error) {
	var gate string
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT gate FROM prompt_versions WHERE id=?", id).Scan(&gate)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknown
		}
		if err != nil {
			return err
		}
		if active {
			if _, err := tx.ExecContext(ctx, "UPDATE prompt_versions SET active=0 WHERE gate=? AND active=1", gate); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE prompt_versions SET active=? WHERE id=?", active, id)
		return err
	})
	return gate, err
}

// List resolves both prompts and their histories from one SQLite snapshot.
func List(ctx context.Context, d *sql.DB) (map[string]*Gate, error) {
	rows, err := d.QueryContext(ctx, `SELECT id,gate,version,prompt,created_by,created_at,active
		FROM prompt_versions ORDER BY gate, version DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gates := map[string]*Gate{
		"filter":  {[]string{}, filterRules, "builtin", []Draft{}},
		"recheck": {[]string{}, recheckRules, "builtin", []Draft{}},
	}
	for rows.Next() {
		var v Draft
		var created time.Time
		if err := rows.Scan(&v.ID, &v.Gate, &v.Version, &v.Prompt, &v.CreatedBy, &created, &v.Active); err != nil {
			return nil, err
		}
		v.CreatedAt = created.UTC().Format("2006-01-02T15:04:05.000Z")
		g := gates[v.Gate]
		g.Drafts = append(g.Drafts, v)
		if v.Active == 1 {
			g.Prompt, g.PromptVersion = v.Prompt, v.Version
		}
	}
	gates["filter"].Prompt += filterSuffix
	gates["recheck"].Prompt += recheckSuffix
	return gates, rows.Err()
}
