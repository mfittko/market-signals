package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// copilotCard is what the operator sees before the click. Its values come from the database and the checked arguments, and
// only the notes of a rule draft can move by themselves. Old and New are a text or a rule, and Old is nil for a new object.
type copilotCard struct {
	Action  string   `json:"action"`
	Object  string   `json:"object"`
	Old     any      `json:"old"`
	New     any      `json:"new"`
	Notes   []string `json:"notes"`
	Watched *bool    `json:"watched,omitempty"` // only for a rule draft
}

// fixed is the part of the card that must be the same at the click. The operator can edit the new expiry of a rule draft,
// whether its pair is watched does not change the rule, and its notes change when the old expiry passes.
func (c copilotCard) fixed() string {
	if rule, ok := c.New.(domain.Rule); ok {
		rule.ExpiresAt = time.Time{}
		c.New, c.Notes = rule, nil
	}
	c.Watched = nil
	raw, _ := json.Marshal(c)
	return string(raw)
}

// copilotChange is a change that did not run yet. old and new are the values of its log row.
type copilotChange struct {
	card     copilotCard
	atOnce   bool // without a click, but with an Undo
	old, new string
	run      func() (object int64, err error)
}

// copilotActions builds the change of each action. A builder reads the state in the given transaction and writes nothing.
var copilotActions = map[string]func(*Server, context.Context, *sql.Tx, map[string]any) (copilotChange, error){
	"switch_alert_rule": (*Server).switchAlertRule,
	draftRule:           (*Server).draftAlertRule,
	"delete_alert_rule": (*Server).deleteAlertRule,
	"save_memory":       (*Server).saveMemory,
}

const (
	draftRule       = "draft_alert_rule" // the only action whose click carries an expiry
	ruleDraftExpiry = 7 * 24 * time.Hour
)

// pendingProposal is a card that waits for the click. The lock lets one of two clicks at the same time wait for the other.
type pendingProposal struct {
	sync.Mutex
	args      map[string]any
	card      copilotCard
	user      string // the question that led to the card
	expiresAt time.Time
	used      bool
}

var (
	errTrial   = errors.New("trial")
	errChanged = errors.New("Not done. The state changed. Ask again.")
	errExpired = errors.New("The card expired. Ask again.")
)

// act makes the change of an action and its log row in tx. seen is the card of the click, nil before a card exists.
func (s *Server) act(ctx context.Context, tx *sql.Tx, action string, args map[string]any, seen *copilotCard) (c copilotChange, object, row int64, err error) {
	c, err = copilotActions[action](s, ctx, tx, args)
	c.card.Action = action
	if seen != nil && (chat.IsRefusal(err) || err == nil && c.card.fixed() != seen.fixed()) {
		err = errChanged
	}
	if err != nil {
		return c, 0, 0, err
	}
	if object, err = c.run(); errors.Is(err, rules.ErrInvalid) || errors.Is(err, rules.ErrLimit) {
		err = chat.Refuse("%w", err)
	}
	if err != nil {
		return c, 0, 0, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO copilot_actions (at, source, action, object, old_value, new_value)
		VALUES (?, 'copilot', ?, ?, ?, ?) RETURNING id`, db.TS(ruleNow()), action, strconv.FormatInt(object, 10), c.old, c.new).Scan(&row)
	return c, object, row, err
}

// runAction makes a change at once and shows it to the operator. A change that needs a click runs only as a trial, which is
// always rolled back, and propose gets its card.
func (s *Server) runAction(ctx context.Context, action string, args map[string]any, send func(any) error, propose func(*pendingProposal)) (json.RawMessage, error) {
	var c copilotChange
	var id int64
	err := db.Write(ctx, s.st.DB, func(tx *sql.Tx) (err error) {
		if c, _, id, err = s.act(ctx, tx, action, args, nil); err == nil && !c.atOnce {
			return errTrial
		}
		return err
	})
	if err == errTrial {
		propose(&pendingProposal{args: args, card: c.card})
		return json.Marshal(struct {
			copilotCard
			Note string `json:"note"`
		}{c.card, "NOT done; the operator sees this card, and only the click on its button does it"})
	}
	if err != nil {
		return nil, err
	}
	// The change is stored, so a failed event is no failed call. The next event ends an answer without a reader.
	_ = send(map[string]string{"type": "change", "id": strconv.FormatInt(id, 10), "label": c.card.Object, "state": c.new})
	return json.Marshal(map[string]string{"changed": c.card.Object, "old": c.old, "new": c.new, "note": "done; the operator sees the change with a button Undo"})
}

// chatConfirm runs the change of a card after the click of the operator. A refusal that stores nothing keeps the card usable.
func (s *Server) chatConfirm(w http.ResponseWriter, r *http.Request) {
	var b struct {
		confirmation
		ExpiresAt *time.Time
	}
	if !decodeChat(w, r, &b) {
		return
	}
	fail := func(code int, text string) { writeJSON(w, code, map[string]string{"error": text}) }
	value, ok := s.proposals.Load(b.confirmation)
	if !ok {
		fail(http.StatusNotFound, errExpired.Error())
		return
	}
	p := value.(*pendingProposal)
	p.Lock()
	defer p.Unlock()
	args := maps.Clone(p.args)
	switch {
	case p.used:
		fail(http.StatusGone, "This card was already used.")
		return
	case !s.proposalNow().Before(p.expiresAt):
		fail(http.StatusNotFound, errExpired.Error())
		return
	case b.ExpiresAt != nil && p.card.Action != draftRule:
		fail(http.StatusBadRequest, "expiresAt: this action has none")
		return
	case b.ExpiresAt != nil:
		args["expiresAt"] = *b.ExpiresAt
	}
	p.used = true
	var id int64
	err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) (err error) {
		// Reimport may restore the thread key, but never the original Go question.
		err = tx.QueryRowContext(r.Context(), `SELECT source_key FROM chat_messages
			WHERE source_key=? AND thread_key=? AND role='user'`, p.user, b.ThreadID).Scan(new(string))
		if errors.Is(err, sql.ErrNoRows) {
			return errExpired
		}
		if err == nil {
			_, id, _, err = s.act(r.Context(), tx, p.card.Action, args, &p.card)
		}
		return err
	})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
	case err == errExpired:
		p.used = false // nothing ran, so a later click must not read that the result is unknown
		fail(http.StatusNotFound, err.Error())
	case err == errChanged:
		fail(http.StatusPreconditionFailed, err.Error())
	case chat.IsRefusal(err):
		p.used = false
		fail(http.StatusConflict, err.Error())
	default:
		s.fail500(w, err)
	}
}

// shownRule is a stored rule on a card, with the values that a mute and a fire change. The state of the rule is left out,
// because it also changes when the expiry passes.
type shownRule struct {
	domain.Rule
	Muted    bool       `json:"muted"`
	LastFire *time.Time `json:"lastFire"` // the bar of the last stored fire, nil without one
}

func shown(r rules.Rule) shownRule {
	s := shownRule{Rule: r.Rule, Muted: r.Muted}
	if r.LastFire != nil {
		s.LastFire = &r.LastFire.BarTime
	}
	return s
}

func ruleObject(r rules.Rule) string {
	return fmt.Sprintf("Alert rule %d, %s %s", r.ID, r.Instrument, r.Timeframe)
}

// ruleValue is a rule in the log. It stays readable without the rule.
func ruleValue(r domain.Rule) string {
	raw, _ := json.Marshal(r)
	return string(raw)
}

// draftAlertRule creates a rule, or changes the rule with the number in args. It keeps each value that it adds in args, so
// that the click builds the same rule.
func (s *Server) draftAlertRule(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	add := func(key string, value any) {
		if args[key] == nil {
			args[key] = value
		}
	}
	var old rules.Rule
	if args["rule"] != nil {
		if old, err = s.findRule(ctx, tx, args["rule"]); err != nil {
			return c, err
		}
		add("instrument", old.Instrument)
		add("timeframe", old.Timeframe)
		add("mode", old.Mode)
		add("cooldownBars", old.CooldownBars)
		if old.ExpiresAt.After(ruleNow()) {
			add("expiresAt", old.ExpiresAt)
		}
		c.card.Object, c.card.Old, c.old = ruleObject(old), shown(old), ruleValue(old.Rule)
	}
	add("expiresAt", ruleNow().UTC().Add(ruleDraftExpiry).Truncate(time.Second))
	body := maps.Clone(args)
	delete(body, "rule")
	body["version"] = domain.RuleVersion
	raw, err := json.Marshal(body)
	if err != nil {
		return c, err
	}
	rule, err := domain.ParseRule(raw)
	if err != nil {
		return c, chat.Refuse("%w", err)
	}
	if old.ID == 0 {
		symbols, err := chat.Symbols(ctx, tx)
		if err != nil {
			return c, err
		}
		if !slices.Contains(strings.Split(symbols, ", "), rule.Instrument) {
			return c, chat.Refuse("instrument: unknown %s, expected one of: %s", rule.Instrument, symbols)
		}
		c.card.Object = rule.Instrument + " " + rule.Timeframe
	}
	for i, condition := range rule.Conditions {
		if domain.ConditionKind(condition.Kind).Disabled {
			return c, chat.Refuse("conditions[%d].kind: %s is disabled, so the rule would never fire", i, condition.Kind)
		}
	}
	cfg, err := settings.Load(ctx, tx)
	if err != nil {
		return c, err
	}
	c.card.New, c.card.Notes, c.new = rule, []string{}, ruleValue(rule)
	if !old.Muted && (old.State == "fired" || old.State == "expired") { // a muted rule stays muted
		c.card.Notes = append(c.card.Notes, fmt.Sprintf("This rule has %s. The change starts it again.", old.State))
	}
	c.card.Watched = new(slices.Contains(scheduler.Watched(cfg.Values, rule.Timeframe), rule.Instrument))
	c.run = func() (int64, error) {
		if old.ID == 0 {
			return s.rules().CreateTx(ctx, tx, rule)
		}
		return old.ID, s.rules().ReplaceTx(ctx, tx, old.ID, rule)
	}
	return c, nil
}

func (s *Server) deleteAlertRule(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	r, err := s.findRule(ctx, tx, args["rule"])
	if err != nil {
		return c, err
	}
	return copilotChange{
		card: copilotCard{Object: ruleObject(r), Old: shown(r), New: "deleted",
			Notes: []string{"You cannot undo it. Its recorded fires are deleted too."}},
		old: ruleValue(r.Rule), new: "deleted",
		run: func() (int64, error) { return r.ID, s.rules().DeleteTx(ctx, tx, r.ID) },
	}, nil
}

func (s *Server) saveMemory(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	content, _ := args["content"].(string)
	var weight *int
	if n, ok := args["weight"].(float64); ok { // the tool allows only whole numbers
		weight = new(int(n))
	}
	m, err := memory.Prepare(content, weight, nil)
	if err != nil {
		return c, chat.Refuse("%w", err)
	}
	raw, err := json.Marshal(map[string]any{"content": m.Content, "weight": m.Weight})
	return copilotChange{
		card: copilotCard{Object: fmt.Sprintf("Memory, weight %d", m.Weight), New: m.Content, Notes: []string{}},
		new:  string(raw),
		run: func() (int64, error) {
			saved, err := memory.SaveTx(ctx, tx, m.Content, &m.Weight, nil)
			return saved.ID, err
		},
	}, err
}

// findRule reads the rule with the number of a tool call. The refusal of an unknown number lists the known rules.
func (s *Server) findRule(ctx context.Context, tx *sql.Tx, number any) (rules.Rule, error) {
	list, err := s.rules().Read(ctx, tx)
	if err != nil {
		return rules.Rule{}, err
	}
	id, _ := number.(float64) // a missing or wrong one is 0, which no rule has
	if i := slices.IndexFunc(list, func(r rules.Rule) bool { return float64(r.ID) == id }); i >= 0 {
		return list[i], nil
	}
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
		return rules.Rule{}, err
	}
	return rules.Rule{}, chat.Refuse("rule: unknown number, expected one of: %s", data)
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
	r, err := s.findRule(ctx, tx, args["rule"])
	if err != nil {
		return c, err
	}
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
	return copilotChange{card: copilotCard{Object: ruleObject(r)}, atOnce: true, old: onOff(!on), new: onOff(on),
		run: func() (int64, error) { return r.ID, s.rules().SetMutedTx(ctx, tx, r.ID, !on, reason) }}, nil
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
