package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// portfolio serves the Go paper book.
func (s *Server) portfolio(w http.ResponseWriter, r *http.Request) {
	view, err := ledger.ConsolePortfolio(r.Context(), s.st.DB, time.Now())
	if err != nil {
		s.fail500(w, err)
		return
	}
	if view == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "paper account not seeded"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "portfolio": view})
}

// resetHalt clears a Go paper halt and re-baselines the peak at the current equity. A healthy account stays unchanged.
func (s *Server) resetHalt(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	err := ledger.ResetHalt(r.Context(), s.st.DB, "operator:reset-halt:"+now.UTC().Format(time.RFC3339Nano), now)
	if errors.Is(err, ledger.ErrNoAccount) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "paper account not seeded"})
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// resetBalance starts the Go paper account afresh. It refuses without a fresh backup, because a reset has
// no undo. The age limit is the one of the backup watchdog.
func (s *Server) resetBalance(w http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), time.Now()
	if age, ok := backupStatus(s.cfg.BackupDir, now)["ageSeconds"].(int); !ok || age > 26*60*60 {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "no backup newer than 26 hours in MS_BACKUP_DIR; run platform/scripts/backup.sh scheduled, then retry"})
		return
	}
	err := ledger.ResetBalance(ctx, s.st.DB, "operator:reset-balance:"+now.UTC().Format(time.RFC3339Nano), now)
	if errors.Is(err, ledger.ErrNoAccount) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "paper account not seeded"})
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// resumeBot ends one pause by its journal ID, so an old tab cannot resume a newer pause.
func (s *Server) resumeBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad pause id"})
		return
	}
	switch err := ledger.ResumePause(r.Context(), s.st.DB, id, time.Now()); {
	case errors.Is(err, ledger.ErrNoPause):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown pause"})
	case errors.Is(err, ledger.ErrPauseEnded):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not the current pause of this bot; read the health route again"})
	case err != nil:
		s.fail500(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// linkedDecisions joins each bot decision with its snapshot. SQLite does not choose the index by itself and then reads
// every snapshot payload. Postgres has no INDEXED BY.
const linkedDecisions = ` FROM ledger_journal j JOIN snapshots s INDEXED BY snapshots_paper_idx
	ON s.id=j.context->>'snapshotId' AND s.idem_key=j.idempotency_key
	WHERE j.action='decision' AND s.idem_key='paper:'||s.instrument||':'||s.granularity||':'||(s.payload->>'asOf')`

func (s *Server) chartBot(ctx context.Context, values map[string]any, symbol, gran string, out map[string]any) error {
	store := strategy.Store{Q: s.st.DB}
	bot, err := strategy.ResolveBotFor(ctx, values, symbol, gran, store)
	if err != nil {
		return err
	}
	state := map[string]any{"configured": bot.Configured, "enabled": bot.Enabled, "strategyName": nil,
		"strategyRef": nil, "openPosition": nil, "halted": nil}
	active, ok, err := strategy.ResolvedStrategy(ctx, store, bot)
	if err != nil {
		return err
	}
	if ok {
		state["strategyName"] = fmt.Sprintf("%s v%d", active.Name, active.Version)
		state["strategyRef"] = active.Name
	}
	book, err := ledger.PaperPortfolio(ctx, s.st.DB)
	if err != nil {
		return err
	}
	if book != nil {
		state["halted"] = book["halted"]
		for _, p := range book["positions"].([]map[string]any) {
			g := p["granularity"].(*string)
			if p["instrument"] == symbol && g != nil && *g == gran {
				state["openPosition"] = map[string]any{"side": p["side"], "unrealized": p["unrealized"]}
				break
			}
		}
	}
	rows, err := s.st.DB.QueryContext(ctx, `SELECT s.payload->>'asOf', j.context->>'$.proposal.action',
		j.context->>'outcome'`+linkedDecisions+`
		AND s.instrument=? AND s.granularity=? ORDER BY s.payload->>'asOf' DESC LIMIT 120`, symbol, gran)
	if err != nil {
		return err
	}
	defer rows.Close()
	decisions := map[string]any{}
	for rows.Next() {
		var bar, action string
		var outcome *string
		if err := rows.Scan(&bar, &action, &outcome); err != nil {
			return err
		}
		decisions[bar] = map[string]any{"action": action, "outcome": outcome}
	}
	out["botState"], out["botDecisions"] = state, decisions
	return rows.Err()
}

// storedHalt reads the halt of the paper account. It is nil without an account, which means not halted.
func storedHalt(ctx context.Context, q strategy.Querier) (halted *bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT (SELECT halted FROM ledger_account WHERE id=1)").Scan(&halted)
	return halted, err
}

func (s *Server) botHealth(ctx context.Context, out map[string]any) error {
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		return err
	}
	out["botModelCalls"], out["oandaOff"] = paidDecisions(snap.Values), settings.Off(snap.Values)
	halted, err := storedHalt(ctx, s.st.DB)
	if err != nil {
		return err
	}
	pauses, err := ledger.Pauses(ctx, s.st.DB)
	if err != nil {
		return err
	}
	// Failed deliberations also journal a hold. Only a successful reply proves LLM health.
	rows, err := s.st.DB.QueryContext(ctx, `SELECT s.instrument||'|'||s.granularity, max(j.at),
		max(j.at) FILTER (WHERE j.context->>'outcome'='successful')`+linkedDecisions+`
		GROUP BY s.instrument,s.granularity`)
	if err != nil {
		return err
	}
	defer rows.Close()
	last := map[string]time.Time{}
	var latest *time.Time
	for rows.Next() {
		var combo, raw string
		var okAt *string
		if err := rows.Scan(&combo, &raw, &okAt); err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return err
		}
		last[combo] = at
		if okAt != nil {
			success, err := time.Parse(time.RFC3339Nano, *okAt)
			if err != nil {
				return err
			}
			if latest == nil || success.After(*latest) {
				latest = &success
			}
		}
	}
	bot, _ := snap.Values["bot"].(map[string]any)
	combos, _ := bot["bots"].(map[string]any)
	// The journal keys canonical combos; settings may hold a padded key for the same bot.
	norm := map[string]bool{}
	for combo := range combos {
		norm[settings.NormPair(combo)] = true
	}
	// A paused pair without an entry, as with the old single-bot settings, is listed too.
	for combo := range pauses {
		norm[combo] = true
	}
	bots := []map[string]any{}
	now := time.Now()
	for _, combo := range slices.Sorted(maps.Keys(norm)) {
		row := map[string]any{"combo": combo, "lastDecisionAt": nil, "ageMin": nil, "pause": pauses[combo], "lastSkip": nil}
		if at, ok := last[combo]; ok {
			row["lastDecisionAt"], row["ageMin"] = at, math.Round(now.Sub(at).Minutes())
		}
		if s.cfg.BotSkips != nil {
			if kept, ok := s.cfg.BotSkips.Load(combo); ok {
				skip := kept.(botSkip)
				inst, gran, _ := strings.Cut(combo, "|")
				// a later run can decide the skipped bar, and a decided bar can be skipped after it
				decided, err := paperDecided(ctx, s.st.DB, inst, gran, skip.Bar)
				if err != nil {
					return err
				}
				if !decided {
					row["lastSkip"] = skip
				}
			}
		}
		bots = append(bots, row)
	}
	out["bots"], out["halted"], out["llm"] = bots, halted, map[string]any{"lastOkAt": latest}
	return rows.Err()
}
