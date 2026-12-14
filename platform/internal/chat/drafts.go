package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/runtime"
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
		}{saved, "draft saved — NOT active; the trader activates gate prompts in settings"}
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
			"note": "draft saved — NOT active; activate + assign it in the bot modal for its combo (or settings)",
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
	if a.Instrument != nil || a.Granularity != nil {
		if a.Instrument == nil || a.Granularity == nil {
			return 0, 0, errors.New("scope requires both instrument and granularity")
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
