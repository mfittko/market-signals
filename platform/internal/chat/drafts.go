package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// Use a fixed label so even a forged tool name cannot escape the boundary.
func toolOutput(text string) string {
	return runtime.Untrusted("Chat tool or news output", text)
}

// MemoryProposal is for operator review only. Never register Confirm as a tool.
type MemoryProposal struct {
	Content string
	Weight  int
}

func (p MemoryProposal) Confirm(ctx context.Context, d *sql.DB, thread, user string) (memory.Saved, error) {
	var saved memory.Saved
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		// Reimport may restore the thread key, but never the original Go question.
		err := tx.QueryRowContext(ctx, `SELECT source_key FROM chat_messages
			WHERE source_key=? AND thread_key=? AND role='user'`, user, thread).Scan(&user)
		if err != nil {
			return err
		}
		saved, err = memory.SaveTx(ctx, tx, p.Content, &p.Weight, nil)
		return err
	})
	return saved, err
}

// RuleDraft is for operator review only. Chat never creates a rule.
type RuleDraft struct {
	Rule    domain.Rule `json:"rule"`
	Watched bool        `json:"watched"`
}

const ruleDraftExpiry = 7 * 24 * time.Hour

// refusal is a field error that the model reads and can correct in the same turn.
type refusal struct{ error }

// Refuse makes a refusal for the functions of a ToolGateway.
func Refuse(format string, args ...any) error { return refusal{fmt.Errorf(format, args...)} }

// Symbols returns the known instruments, separated by ", ".
func Symbols(ctx context.Context, d *sql.DB) (symbols string, err error) {
	err = d.QueryRowContext(ctx, `SELECT COALESCE(group_concat(symbol, ', ' ORDER BY symbol), '') FROM instruments`).Scan(&symbols)
	return symbols, err
}

func ruleProperties() map[string]any {
	text, number := map[string]string{"type": "string"}, map[string]string{"type": "number"}
	enum := func(values ...string) map[string]any { return map[string]any{"type": "string", "enum": values} }
	return map[string]any{
		"instrument": text, "timeframe": text, "mode": enum("once", "repeat"),
		"cooldownBars": map[string]any{"type": "integer", "minimum": 0, "maximum": domain.MaxCooldownBars, "default": domain.DefaultCooldownBars},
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

// draftRule returns model-facing text separately from the operator draft and writes nothing.
func draftRule(ctx context.Context, d *sql.DB, view Thread, a map[string]any) (string, *RuleDraft, error) {
	if a["instrument"] == nil && view.Instrument != nil {
		a["instrument"] = *view.Instrument
	}
	if a["timeframe"] == nil && view.Granularity != nil {
		a["timeframe"] = *view.Granularity
	}
	a["version"], a["expiresAt"] = domain.RuleVersion, time.Now().UTC().Add(ruleDraftExpiry)
	args, err := json.Marshal(a)
	if err != nil {
		return "", nil, err
	}
	rule, err := domain.ParseRule(args)
	if err != nil {
		return "", nil, refusal{err}
	}
	// before Check, so a malformed symbol also gets the known ones
	symbols, err := Symbols(ctx, d)
	if err != nil {
		return "", nil, err
	}
	if !slices.Contains(strings.Split(symbols, ", "), rule.Instrument) {
		return "", nil, refusal{fmt.Errorf("instrument: unknown %s, expected one of: %s", rule.Instrument, symbols)}
	}
	if err := rule.Check(); err != nil {
		return "", nil, refusal{err}
	}
	for i, c := range rule.Conditions {
		if domain.ConditionKind(c.Kind).Disabled {
			return "", nil, refusal{fmt.Errorf("conditions[%d].kind: %s is disabled, so the rule would never fire", i, c.Kind)}
		}
	}
	cfg, err := settings.Load(ctx, d)
	if err != nil {
		return "", nil, err
	}
	draft := RuleDraft{rule, slices.Contains(scheduler.Watched(cfg.Values, rule.Timeframe), rule.Instrument)}
	data, err := json.Marshal(struct {
		RuleDraft
		Note string `json:"note"`
	}{draft, "draft only — NOT saved; only the operator's Create click saves it"})
	return toolOutput(string(data)), &draft, err
}

// saveDraft returns model-facing text separately from the operator proposal.
// All memories require confirmation, even when no earlier news call is known.
func saveDraft(ctx context.Context, d *sql.DB, view Thread, name string, args []byte) (string, *MemoryProposal, error) {
	var result any
	switch name {
	case "save_memory":
		var a struct {
			Content string
			Weight  any
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return "", nil, err
		}
		var weight *int
		if a.Weight != nil {
			// Node accepts numeric strings as well as JSON numbers.
			n := postCount(a.Weight)
			if n != float64(int(n)) {
				return "", nil, memory.ErrWeight
			}
			weight = new(int(n))
		}
		m, err := memory.Prepare(a.Content, weight, nil)
		if err != nil {
			return "", nil, err
		}
		return toolOutput("memory proposed — NOT saved; requires operator confirmation"), &MemoryProposal{m.Content, m.Weight}, nil
	case "save_gate_prompt":
		var a struct{ Gate, Prompt string }
		if err := json.Unmarshal(args, &a); err != nil {
			return "", nil, err
		}
		saved, err := prompt.Save(ctx, d, a.Gate, a.Prompt, "chat")
		if err != nil {
			return "", nil, err
		}
		result = struct {
			prompt.Saved
			Note string `json:"note"`
		}{saved, "draft saved — NOT active; no page of the console shows or activates it"}
	case "save_strategy":
		var a strategyDraft
		if err := json.Unmarshal(args, &a); err != nil {
			return "", nil, err
		}
		id, version, err := a.save(ctx, d, view)
		if err != nil {
			return "", nil, err
		}
		result = map[string]any{
			"id": id, "name": a.Name, "version": version,
			"note": "draft saved — NOT active; the operator activates it in the card Versions of the Strategies page and assigns the strategy to a bot in the tab Bots of Settings",
		}
	default:
		return "", nil, errors.New("unknown draft tool")
	}
	data, err := json.Marshal(result)
	return toolOutput(string(data)), nil, err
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
