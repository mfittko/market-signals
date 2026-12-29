package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/rules"
)

// copilotChange is a change that ran. label names the object for the operator.
type copilotChange struct{ object, label, old, new string }

// copilotActions is every action of run_action. Each checks its arguments and makes the change in the given transaction.
var copilotActions = map[string]func(*Server, context.Context, *sql.Tx, map[string]any) (copilotChange, error){
	"switch_alert_rule": (*Server).switchAlertRule,
}

// runAction makes the change and its log row in one transaction and then shows the change to the operator.
func (s *Server) runAction(ctx context.Context, action string, args map[string]any, send func(any) error) (json.RawMessage, error) {
	var c copilotChange
	var id int64
	err := db.Write(ctx, s.st.DB, func(tx *sql.Tx) (err error) {
		if c, err = copilotActions[action](s, ctx, tx, args); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `INSERT INTO copilot_actions (at, source, action, object, old_value, new_value)
			VALUES (?, 'copilot', ?, ?, ?, ?) RETURNING id`, db.TS(ruleNow()), action, c.object, c.old, c.new).Scan(&id)
	})
	if err != nil {
		return nil, err
	}
	// The change is stored, so a failed event is no failed call. The next event ends an answer without a reader.
	_ = send(map[string]string{"type": "change", "id": strconv.FormatInt(id, 10), "label": c.label, "state": c.new})
	return json.Marshal(map[string]string{"changed": c.label, "old": c.old, "new": c.new, "note": "done; the operator sees the change with a button Undo"})
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (s *Server) switchAlertRule(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	on, ok := args["on"].(bool)
	if !ok {
		return c, chat.Refuse("on: expected true or false")
	}
	list, err := s.rules().Read(ctx, tx)
	if err != nil {
		return c, err
	}
	number, _ := args["rule"].(float64) // a missing or wrong one is 0, which no rule has
	i := slices.IndexFunc(list, func(r rules.Rule) bool { return float64(r.ID) == number })
	if i < 0 {
		var known, ended []map[string]any
		for _, r := range slices.Backward(list) {
			to := &known
			if r.State == "fired" || r.State == "expired" {
				to = &ended
			}
			*to = append(*to, map[string]any{"rule": r.ID, "instrument": r.Instrument, "timeframe": r.Timeframe, "conditions": r.Conditions, "state": r.State})
		}
		known = append(known, ended...) // fitPage cuts from the end, and an ended rule cannot be switched
		data, err := fitPage(map[string]any{}, map[string]pageList{"rules": {known, len(known)}})
		if err != nil {
			return c, err
		}
		return c, chat.Refuse("rule: unknown number, expected one of: %s", data)
	}
	r := list[i]
	switch {
	case r.State == "fired" || r.State == "expired":
		return c, chat.Refuse("rule %d has %s, so it cannot be switched. The operator can start it again with the button Use again on the Alerts page", r.ID, r.State)
	case r.Muted != on:
		return c, chat.Refuse("rule %d is already %s, so nothing changed", r.ID, onOff(on))
	}
	reason := rules.MutedByCopilot
	if on {
		reason = ""
	}
	if err := s.rules().SetMutedTx(ctx, tx, r.ID, !on, reason); errors.Is(err, rules.ErrLimit) {
		return c, chat.Refuse("%w", err)
	} else if err != nil {
		return c, err
	}
	return copilotChange{strconv.FormatInt(r.ID, 10), fmt.Sprintf("Alert rule %d, %s %s", r.ID, r.Instrument, r.Timeframe), onOff(!on), onOff(on)}, nil
}

// undoRefusal is why an Undo changed nothing, as the operator reads it.
type undoRefusal string

func (e undoRefusal) Error() string { return string(e) }

func (s *Server) chatUndo(w http.ResponseWriter, r *http.Request) {
	var b struct{ ID string }
	if !decodeStrict(w, r, &b) {
		return
	}
	err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error { return s.undoRuleSwitch(r.Context(), tx, b.ID) })
	refused, isRefusal := errors.AsType[undoRefusal](err)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "This change is unknown."})
	case isRefusal:
		writeJSON(w, http.StatusConflict, map[string]string{"error": refused.Error()})
	default:
		s.fail500(w, err)
	}
}

// undoRuleSwitch reverses the change of row id. It writes its own row first, and each refusal after it rolls that row back.
func (s *Server) undoRuleSwitch(ctx context.Context, tx *sql.Tx, id string) error {
	var rule int64
	var old string
	var later bool // the copilot switched the rule again after this change, or an Undo did
	if err := tx.QueryRowContext(ctx, `SELECT a.object, a.old_value,
			EXISTS (SELECT 1 FROM copilot_actions b WHERE b.id > a.id AND b.action = a.action AND b.object = a.object)
		FROM copilot_actions a WHERE a.id = ? AND a.action = 'switch_alert_rule' AND a.reverses IS NULL`, id).Scan(&rule, &old, &later); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO copilot_actions (at, source, action, object, old_value, new_value, reverses)
		SELECT ?, source, action, object, new_value, old_value, id FROM copilot_actions WHERE id = ?
		ON CONFLICT (reverses) DO NOTHING`, db.TS(ruleNow()), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return undoRefusal("This change is already undone.")
	}
	list, err := s.rules().Read(ctx, tx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(r rules.Rule) bool { return r.ID == rule })
	if i < 0 {
		return undoRefusal("The rule was deleted.")
	}
	on := old == "on"
	switch r := list[i]; {
	case r.State == "fired" || r.State == "expired":
		return undoRefusal(fmt.Sprintf("The rule has %s.", r.State))
	// a rule that the operator switched on and off again is off without the mark
	case later, r.Muted != on, on && !r.MutedByCopilot:
		return undoRefusal("The rule was switched again after this change.")
	}
	// the operator's click mutes, so it leaves no mark
	err = s.rules().SetMutedTx(ctx, tx, rule, !on, "")
	if errors.Is(err, rules.ErrLimit) {
		return undoRefusal("The rule stays off: " + err.Error() + ".")
	}
	return err
}
