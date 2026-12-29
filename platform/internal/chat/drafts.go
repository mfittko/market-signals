package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/runtime"
)

// Use a fixed label so even a forged tool name cannot escape the boundary.
func toolOutput(text string) string {
	return runtime.Untrusted("Chat tool or news output", text)
}

// refusal is a field error that the model reads and can correct in the same turn.
type refusal struct{ error }

// Refuse makes a refusal for the functions of a ToolGateway.
func Refuse(format string, args ...any) error { return refusal{fmt.Errorf(format, args...)} }

// IsRefusal tells a refusal from a failure.
func IsRefusal(err error) bool {
	_, ok := errors.AsType[refusal](err)
	return ok
}

// Symbols returns the known instruments, separated by ", ". q is the database or the transaction of the caller.
func Symbols(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (symbols string, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(group_concat(symbol, ', ' ORDER BY symbol), '') FROM instruments`).Scan(&symbols)
	return symbols, err
}

func ruleProperties() map[string]any {
	text, number := map[string]string{"type": "string"}, map[string]string{"type": "number"}
	enum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	return map[string]any{
		"rule":       map[string]any{"type": "integer", "minimum": 0, "maximum": math.MaxInt32, "description": "Only for a change: the number of the stored rule."},
		"expiresAt":  map[string]string{"type": "string", "description": "RFC 3339 time, at most 30 days ahead. Default: 7 days ahead, or the stored expiry for a change if it is still in the future."},
		"instrument": text, "timeframe": text, "mode": enum("once", "repeat"),
		"cooldownBars": map[string]any{"type": "integer", "minimum": 0, "maximum": domain.MaxCooldownBars,
			"description": fmt.Sprintf("Only the mode repeat uses it. Default: %d, or the stored cooldown for a change.", domain.DefaultCooldownBars)},
		"conditions": map[string]any{"type": "array", "minItems": 1, "maxItems": 4,
			"description": `All conditions must match on the same completed bar. Fields per kind:
close_beyond: dir above or below, level as a price.
price_cross: dir up or down, level as a price.
volume_ratio: threshold in multiples of the average volume of the 20 bars before, matches at or above it.
rsi: comparator, threshold from 0 to 100.
atr_distance: reference ema20, ema50, vwap or level (level needs a level price), comparator, signed threshold in ATR, negative is below the reference.
vwap_distance: comparator, signed threshold in ATR.
ema_position: dir above or below, reference ema20, ema50 or ema200.
extreme_distance: reference high or low of the last 20 bars, threshold in ATR, matches at or below it.
fresh_flip and impulse: filter buy, sell or any.
Leave out every field that the kind does not name.`,
			"items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"kind"}, "properties": map[string]any{
				"kind": enum("close_beyond", "price_cross", "volume_ratio", "rsi", "atr_distance", "vwap_distance", "ema_position", "extreme_distance", "fresh_flip", "impulse"),
				"dir":  enum("above", "below", "up", "down"), "level": number,
				"reference": enum("ema20", "ema50", "ema200", "vwap", "level", "high", "low"), "comparator": enum(">=", "<="),
				"threshold": number, "filter": enum("buy", "sell", "any"),
			}}},
	}
}

// saveDraft stores an inactive draft and returns what the model reads.
func saveDraft(ctx context.Context, d *sql.DB, view Thread, name string, args []byte) (string, error) {
	var result any
	switch name {
	case "save_gate_prompt":
		var a struct{ Gate, Prompt string }
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		saved, err := prompt.Save(ctx, d, a.Gate, a.Prompt, "chat")
		if err != nil {
			return "", err
		}
		result = struct {
			prompt.Saved
			Note string `json:"note"`
		}{saved, "draft saved — NOT active; no page of the console shows or activates it"}
	case "save_strategy":
		var a strategyDraft
		if err := json.Unmarshal(args, &a); err != nil {
			return "", err
		}
		id, version, err := a.save(ctx, d, view)
		if err != nil {
			return "", err
		}
		result = map[string]any{
			"id": id, "name": a.Name, "version": version,
			"note": "draft saved — NOT active; the operator activates it in the card Versions of the Strategies page, or on a card that you propose with activate_strategy in a new message, and assigns the strategy to a bot in the tab Bots of Settings",
		}
	default:
		return "", errors.New("unknown draft tool")
	}
	data, err := json.Marshal(result)
	return string(data), err
}

type strategyDraft struct {
	Name, Prompt                         string
	Instruments, Instrument, Granularity *string
	Dedicated                            bool
}

var (
	draftName        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)
	draftInstruments = regexp.MustCompile(`^[A-Za-z0-9/|, ]{3,200}$`)
	draftSymbol      = regexp.MustCompile(`^[A-Za-z0-9/]{3,20}$`)
	draftInterval    = regexp.MustCompile(`^[MH][0-9]{1,2}$`)
)

func (a strategyDraft) save(ctx context.Context, d *sql.DB, view Thread) (int64, int, error) {
	if !draftName.MatchString(a.Name) {
		return 0, 0, errors.New("name must be kebab-case, 2-48 chars")
	}
	text := strings.TrimFunc(a.Prompt, jsSpace)
	if len(utf16.Encode([]rune(text))) < 20 || len(utf16.Encode([]rune(a.Prompt))) > 4000 {
		return 0, 0, errors.New("prompt must be 20-4000 chars")
	}
	if a.Instruments != nil {
		a.Instruments = new(strings.TrimFunc(*a.Instruments, jsSpace))
		if !draftInstruments.MatchString(*a.Instruments) {
			return 0, 0, errors.New("instruments must be a combo CSV")
		}
	}
	if a.Dedicated {
		if a.Instrument == nil {
			a.Instrument = view.Instrument
		}
		if a.Granularity == nil {
			a.Granularity = view.Granularity
		}
	}
	if a.Dedicated || a.Instrument != nil || a.Granularity != nil {
		if a.Instrument == nil || a.Granularity == nil {
			return 0, 0, errNoChart
		}
		a.Instrument = new(strings.TrimFunc(*a.Instrument, jsSpace))
		a.Granularity = new(strings.TrimFunc(*a.Granularity, jsSpace))
		if !draftSymbol.MatchString(*a.Instrument) || !draftInterval.MatchString(*a.Granularity) {
			return 0, 0, errors.New("invalid strategy scope")
		}
	}
	// The console's saveVersion activates immediately. Only append here, and
	// never create a case alias or resurrect an archived strategy.
	var id int64
	var version int
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `INSERT INTO strategies
			(name,version,prompt,instruments,instrument,granularity,dedicated,created_by,created_at,active,archived)
			SELECT $1,COALESCE(MAX(version),0)+1,$2,$3,$4,$5,$6,'chat',$7,0,0
			FROM strategies WHERE lower(name)=$1
			HAVING COUNT(*)=0 OR COUNT(*) FILTER (WHERE name=$1 AND NOT archived)>0
			RETURNING rowid,version`, a.Name, text, a.Instruments, a.Instrument, a.Granularity,
			a.Dedicated && a.Instrument != nil, db.TS(time.Now())).Scan(&id, &version)
	})
	return id, version, err
}
