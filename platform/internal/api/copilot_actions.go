package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/prediction"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/strategy"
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
	state   string   // what a change depends on and the card does not show. Only fixed reads it, so neither the browser nor the model gets it.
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
	return string(raw) + c.state
}

// copilotChange is a change that did not run yet. old and new are the values of its log row.
type copilotChange struct {
	card     copilotCard
	atOnce   bool // without a click, but with an Undo
	untried  bool // no trial before the card, because run needs the market data that the server reads after the click
	old, new string
	run      func() (object int64, err error) // object is 0 for a pair or a strategy, which has no number
}

// copilotActions builds the change of each action. A builder reads the state in the given transaction and writes nothing.
var copilotActions = map[string]func(*Server, context.Context, *sql.Tx, map[string]any) (copilotChange, error){
	"switch_alert_rule":    (*Server).switchAlertRule,
	draftRule:              (*Server).draftAlertRule,
	"delete_alert_rule":    (*Server).deleteAlertRule,
	"save_memory":          (*Server).saveMemory,
	"switch_bot":           (*Server).switchBot,
	"switch_pair_messages": (*Server).switchPairMessages,
	"activate_strategy":    (*Server).activateStrategy,
	startCheck:             (*Server).startCheck,
}

const (
	startCheck      = "start_check"      // the only action whose click reads market data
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
	if err != nil || seen == nil && c.untried {
		return c, 0, 0, err
	}
	if object, err = c.run(); refusedWrite(err) {
		err = chat.Refuse("%w", err)
	}
	if err != nil {
		return c, 0, 0, err
	}
	logged := c.card.Object
	if object != 0 {
		logged = strconv.FormatInt(object, 10)
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO copilot_actions (at, source, action, object, old_value, new_value)
		VALUES (?, 'copilot', ?, ?, ?, ?) RETURNING id`, db.TS(ruleNow()), action, logged, c.old, c.new).Scan(&row)
	return c, object, row, err
}

// refusedWrite tells a refusal of the stores, which the operator can correct, from a failure.
func refusedWrite(err error) bool {
	_, unwatched := errors.AsType[settings.PairError](err)
	_, noPrices := errors.AsType[settings.UseError](err)
	_, alpaca := errors.AsType[settings.AlpacaPairError](err)
	return unwatched || noPrices || alpaca || errors.Is(err, settings.ErrNoSignals) || errors.Is(err, settings.ErrInvalid) || errors.Is(err, rules.ErrInvalid) || errors.Is(err, rules.ErrLimit) || errors.Is(err, queue.ErrSnapshotTooLarge)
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
		return s.modelCard(ctx, c.card)
	}
	if err != nil {
		return nil, err
	}
	// The change is stored, so a failed event is no failed call. The next event ends an answer without a reader.
	_ = send(map[string]string{"type": "change", "id": strconv.FormatInt(id, 10), "label": c.card.Object, "state": c.new})
	return json.Marshal(map[string]string{"changed": c.card.Object, "old": c.old, "new": c.new, "note": "done; the operator sees the change with a button Undo"})
}

// modelCard is the copy of a card for the model. It leaves out the cooldown of a rule that fires once, because only a repeat
// rule uses it, and it adds the distance of each price level of a rule draft. The card stays without the distance, because each
// new bar changes it and the click compares the card. A failed read of the bars is no error, because the card exists already.
func (s *Server) modelCard(ctx context.Context, card copilotCard) (json.RawMessage, error) {
	raw, err := json.Marshal(card)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	out["note"] = "NOT done; the operator sees this card, and only the click on its button does it"
	for _, key := range []string{"old", "new"} {
		if rule, ok := out[key].(map[string]any); ok && rule["mode"] == "once" {
			delete(rule, "cooldownBars")
		}
	}
	if rule, ok := card.New.(domain.Rule); ok && slices.ContainsFunc(rule.Conditions, func(c domain.Condition) bool { return c.Level != 0 }) {
		cs, err := marketdata.Recent(ctx, s.st.DB, rule.Instrument, rule.Timeframe, 400)
		if err != nil {
			s.log.Warn("bars for the levels of a rule draft", "err", err)
		} else if levels := levelDistances(rule.Conditions, indicatorBars(cs)); len(levels) > 0 {
			out["levels"], out["lastBar"] = levels, cs[len(cs)-1].Time
		}
	}
	return json.Marshal(out)
}

type levelDistance struct {
	Level         float64 `json:"level"`
	ATRAboveClose float64 `json:"atrAboveClose"` // negative for a level below the close
}

// levelDistances is the distance of each price level from the close of the last bar in ATR, with one decimal. It is empty
// when the bars give no ATR above 0.
func levelDistances(conditions []domain.Condition, bars []indicator.Candle) (out []levelDistance) {
	const period = 14
	if len(bars) <= period {
		return nil
	}
	last := len(bars) - 1
	atr := indicator.ATR(bars, period)[last]
	if atr <= 0 {
		return nil
	}
	for _, c := range conditions {
		// JSON has no infinite number, which a very high level would give
		if d := math.Round((c.Level-bars[last].Close)/atr*10) / 10; c.Level != 0 && !math.IsInf(d, 0) {
			out = append(out, levelDistance{c.Level, d})
		}
	}
	return out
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
	case p.card.Action == startCheck:
		if err := s.readMarket(r.Context(), args, p.card.Object); err != nil {
			fail(http.StatusConflict, err.Error())
			return
		}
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
		answer := map[string]any{"ok": true}
		if id != 0 {
			answer["id"] = id
		}
		writeJSON(w, http.StatusOK, answer)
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
	rule, err := parseRule(raw)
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

func onArg(args map[string]any) (bool, error) {
	on, ok := args["on"].(bool)
	if !ok {
		return false, chat.Refuse("on: expected true or false")
	}
	return on, nil
}

// pairArg reads a pair that the model wrote as "XAG/USD M5" or as "XAG/USD|M5". Without a timeframe it is empty, because
// NormPair would add M5 and the card could name a pair that the operator did not mean.
func pairArg(args map[string]any) string {
	text, _ := args["pair"].(string)
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "|") {
		i := strings.LastIndex(text, " ")
		if i < 0 {
			return ""
		}
		text = text[:i] + "|" + text[i+1:]
	}
	return settings.NormPair(text)
}

func shownPair(pair string) string { return strings.Replace(pair, "|", " ", 1) }

// shownPrice writes a price with 2 to 5 decimals, so that no rounding error of a float shows.
func shownPrice(v float64) string {
	s := strconv.FormatFloat(v, 'f', 5, 64)
	return s[:len(s)-3] + strings.TrimRight(s[len(s)-3:], "0")
}

// pairSwitch is the change of a setting that switches something of pair on or off.
func pairSwitch(ctx context.Context, tx *sql.Tx, pair string, on bool, patch map[string]any, notes ...string) copilotChange {
	return copilotChange{
		card: copilotCard{Object: shownPair(pair), Old: onOff(!on), New: onOff(on), Notes: notes},
		old:  onOff(!on), new: onOff(on),
		run: func() (int64, error) {
			_, _, err := settings.WriteTx(ctx, tx, settings.FromAPI, patch, nil)
			return 0, err
		},
	}
}

// switchBot changes only the switch of one bot. The pauses, the halt, the switch for paid decisions and the other bots stay.
func (s *Server) switchBot(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	on, err := onArg(args)
	if err != nil {
		return c, err
	}
	cfg, err := settings.Load(ctx, tx)
	if err != nil {
		return c, err
	}
	block, _ := cfg.Values["bot"].(map[string]any)
	bots, _ := block["bots"].(map[string]any)
	if len(bots) == 0 { // also a flat bot block of an older store
		return c, chat.Refuse("the settings hold no bot that can be switched. Tell the operator: add the bot on the page Bots")
	}
	pair := pairArg(args)
	key, entry := strategy.BotEntry(bots, pair)
	if entry == nil {
		var known []string
		for _, k := range slices.Sorted(maps.Keys(bots)) {
			e, _ := bots[k].(map[string]any)
			known = append(known, shownPair(settings.NormPair(k))+" "+onOff(e["enabled"] == true))
		}
		return c, chat.Refuse("pair: no bot has it, expected one of: %s", strings.Join(known, ", "))
	}
	if (entry["enabled"] == true) == on {
		return c, chat.Refuse("the bot of %s is already %s, so nothing changed", shownPair(pair), onOff(on))
	}
	notes, state, err := botNotes(ctx, tx, cfg.Values, pair, on)
	if err != nil {
		return c, err
	}
	raw, err := json.Marshal([]any{entry, state})
	if err != nil {
		return c, err
	}
	block, bots, entry = maps.Clone(block), maps.Clone(bots), maps.Clone(entry)
	entry["enabled"], bots[key], block["bots"] = on, entry, bots
	c = pairSwitch(ctx, tx, pair, on, map[string]any{"bot": block}, notes...)
	c.card.state = string(raw)
	return c, nil
}

// botNotes says what the bot of pair does after the switch. state holds what the bot reads for that and no value that moves
// by itself, so that a change of it ends the card also when the notes stay the same.
func botNotes(ctx context.Context, tx *sql.Tx, values map[string]any, pair string, on bool) (notes []string, state []any, err error) {
	instrument, granularity, _ := strings.Cut(pair, "|")
	lookup := strategy.Store{Q: tx}
	bot, err := strategy.ResolveBotFor(ctx, values, instrument, granularity, lookup)
	if err != nil {
		return nil, nil, err
	}
	active, found, err := strategy.ResolvedStrategy(ctx, lookup, bot)
	if err != nil {
		return nil, nil, err
	}
	pauses, err := ledger.Pauses(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	halt, err := storedHalt(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	halted := halt != nil && *halt
	open, err := openBotPositions(ctx, tx, instrument, granularity)
	if err != nil {
		return nil, nil, err
	}
	state = []any{active.Name, active.Version, active.Instruments, pauses[pair], halted, paidDecisions(values), open}
	if !on {
		for _, p := range open {
			target, checked, ends := "no target", "stop is", "stop"
			if p.Target != nil {
				target, checked, ends = "target "+shownPrice(*p.Target), "stop and target are", "stop, its target"
			}
			notes = append(notes, fmt.Sprintf("The open %s position stays open. Entry %s, stop %s, %s. Its %s still checked at each completed bar. "+
				"The bot makes no decision about it any more, so only its %s or a safety limit closes it.", p.Side, shownPrice(p.Entry), shownPrice(p.Stop), target, checked, ends))
		}
		if len(open) == 0 {
			notes = []string{"The bot has no open position."}
		}
		return notes, state, nil
	}
	var reasons []string // in the order of botCombo.run, which stops at the first one
	if halted {
		reasons = append(reasons, "the paper account is halted")
	}
	if pauses[pair] != nil {
		reasons = append(reasons, "the bot is paused after its loss limit, and this change does not end the pause")
	}
	if !found {
		reasons = append(reasons, "the bot has no strategy with an active version")
	} else if !active.InScope(instrument, granularity) {
		reasons = append(reasons, "the strategy "+active.Name+" does not cover this pair")
	}
	if !paidDecisions(values) {
		reasons = append(reasons, "paid decisions are off, and only you can switch them on, on the page Bots")
	}
	if len(reasons) > 0 {
		return []string{"The bot will be on, but it opens nothing: " + strings.Join(reasons, "; ") + "."}, state, nil
	}
	calls := "Calls stop at"
	if settings.NoSignals(instrument) {
		calls = fmt.Sprintf("Calls of an Alpaca bot stop at %.0f%% of", alpacaShare*100)
	}
	return []string{fmt.Sprintf("The bot can open paper positions from the next completed bar. Strategy: %s v%d. Each event of the pair makes at most one paid model call. "+
		"%s the daily limit of $%s.", active.Name, active.Version, calls, dailyLimit(values))}, state, nil
}

func dailyLimit(values map[string]any) string {
	_, limit := spend.Config(values)
	return strconv.FormatFloat(limit, 'f', -1, 64)
}

// switchPairMessages changes only the entry of one watched pair in mutedPairs.
func (s *Server) switchPairMessages(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	on, err := onArg(args)
	if err != nil {
		return c, err
	}
	cfg, err := settings.Load(ctx, tx)
	if err != nil {
		return c, err
	}
	list, _ := cfg.Values["mutedPairs"].(string)
	muted, watched := settings.PairSet(list), settings.WatchedPairs(cfg.Values)
	pair := pairArg(args)
	if !watched[pair] {
		var known []string
		for _, p := range slices.Sorted(maps.Keys(watched)) {
			known = append(known, shownPair(p)+" "+onOff(!muted[p]))
		}
		return c, chat.Refuse("pair: not watched, expected one of: %s. For another pair, tell the operator: watch the pair on the page Alerts, or an Alpaca pair on the page of its instrument", strings.Join(known, ", "))
	}
	if muted[pair] != on {
		return c, chat.Refuse("the messages of %s are already %s, so nothing changed", shownPair(pair), onOff(on))
	}
	entries := slices.DeleteFunc(strings.Split(list, ","), func(p string) bool {
		return strings.TrimSpace(p) == "" || settings.NormPair(p) == pair
	})
	if !on {
		entries = append(entries, pair)
	}
	return pairSwitch(ctx, tx, pair, on, map[string]any{"mutedPairs": strings.Join(entries, ",")},
		"The pair stays watched. Its bot and its alert rules do not change."), nil
}

// firstNames keeps a long list readable on a phone.
func firstNames(names []string) string {
	const most = 5
	if len(names) > most {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
	}
	return strings.Join(names, ", ")
}

// activateStrategy makes an existing version of a strategy the active one, by the rules of the route.
func (s *Server) activateStrategy(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	list, err := strategyList(ctx, tx)
	if err != nil {
		return c, err
	}
	name, _ := args["strategy"].(string)
	i := slices.IndexFunc(list, func(x strategySummary) bool { return x.Name == name })
	if i < 0 {
		var known []string
		for _, x := range list {
			if !x.Archived {
				known = append(known, x.Name)
			}
		}
		return c, chat.Refuse("strategy: unknown, expected one of: %s", cutText(strings.Join(known, ", "), pageLimit/2))
	}
	if list[i].Archived {
		return c, chat.Refuse("strategy: %s is archived, so none of its versions can be activated. The operator can restore it on the Strategies page", name)
	}
	number, _ := args["version"].(float64) // a missing or wrong one is 0, which no strategy has
	var highest int
	var found bool
	var versions string
	var next strategy.Active
	if err := tx.QueryRowContext(ctx, `SELECT max(version), count(*) FILTER (WHERE version=$2 AND NOT archived) > 0,
			group_concat(version, ', ' ORDER BY version DESC) FILTER (WHERE NOT archived),
			coalesce(max(instruments) FILTER (WHERE version=$2), '')
		FROM strategies WHERE name=$1`, name, number).Scan(&highest, &found, &versions, &next.Instruments); err != nil {
		return c, err
	}
	version, active := int(number), list[i].ActiveVersion
	if !found {
		return c, chat.Refuse("version: %s has no such version, expected one of: %s", name, cutText(versions, pageLimit/2))
	}
	if active != nil && *active == version {
		return c, chat.Refuse("v%d of %s is already the active version, so nothing changed", version, name)
	}
	agents, err := queue.ReadAgents(ctx, tx)
	if err != nil {
		return c, err
	}
	cfg, err := settings.Load(ctx, tx)
	if err != nil {
		return c, err
	}
	var users, pairs, outside, leaving, notes []string
	var other string
	for _, a := range agents {
		if a.StrategyName == name {
			users = append(users, a.Name)
		}
	}
	// botPairs leaves out a bot that the active version does not cover, but the new version can start it.
	// A flat bot has no strategy of its own, so the activation can give it this one or move it to another one.
	after := strategy.Activated{Store: strategy.Store{Q: tx}, Name: name, Version: version}
	has := func(b strategy.BotFor) bool { return b.Enabled && b.StrategyName != nil && *b.StrategyName == name }
	for _, pair := range slices.Sorted(maps.Keys(settings.WatchedPairs(cfg.Values))) {
		instrument, granularity, _ := strings.Cut(pair, "|")
		bot, err := strategy.ResolveBotFor(ctx, cfg.Values, instrument, granularity, after)
		if err != nil {
			return c, err
		}
		now, err := strategy.ResolveBotFor(ctx, cfg.Values, instrument, granularity, after.Store)
		if err != nil {
			return c, err
		}
		if has(now) && !has(bot) { // only flat bots, so all of them get the same strategy, and after an activation there is one
			leaving, other = append(leaving, shownPair(pair)), *bot.StrategyName
		}
		if !has(bot) {
			continue
		}
		pairs = append(pairs, shownPair(pair))
		if !next.InScope(instrument, granularity) {
			outside = append(outside, shownPair(pair))
		}
	}
	if len(users) > 0 {
		notes = append(notes, "Agents that use it now: "+firstNames(users)+".")
	}
	if len(pairs) > 0 {
		notes = append(notes, "Bots that are on and have this strategy: "+firstNames(pairs)+".")
	}
	if len(outside) > 0 {
		notes = append(notes, fmt.Sprintf("v%d does not cover %s, so a bot there opens nothing.", version, firstNames(outside)))
	}
	if len(leaving) > 0 {
		notes = append(notes, fmt.Sprintf("Bots that change from %s to %s with the activation: %s.", name, other, firstNames(leaving)))
	}
	if len(notes) == 0 {
		notes = []string{"No agent and no bot that is on uses it now."}
	}
	state, err := json.Marshal([]any{highest, users, pairs, leaving})
	c = copilotChange{card: copilotCard{Object: name, New: fmt.Sprintf("v%d", version), Notes: notes, state: string(state)}, new: fmt.Sprintf("v%d", version),
		run: func() (int64, error) {
			_, err := activateTx(ctx, tx, name, version, &highest)
			return 0, err
		}}
	if active != nil {
		c.old = fmt.Sprintf("v%d", *active)
		c.card.Old = c.old
	}
	return c, err
}

// findAgent reads the agent with the id of a tool call. The refusal of an unknown id lists the known agents.
func findAgent(ctx context.Context, q reader, id any) (queue.Agent, error) {
	list, err := queue.ReadAgents(ctx, q)
	if err != nil {
		return queue.Agent{}, err
	}
	var known []map[string]any
	for _, a := range list {
		if a.ID == id {
			return a, nil
		}
		known = append(known, map[string]any{"agent": a.ID, "name": a.Name, "pair": a.Instrument + " " + a.Granularity})
	}
	data, err := fitPage(map[string]any{}, map[string]pageList{"agents": {known, len(known)}})
	if err != nil {
		return queue.Agent{}, err
	}
	return queue.Agent{}, chat.Refuse("agent: unknown id, expected one of: %s", data)
}

func agentObject(a queue.Agent) string {
	return fmt.Sprintf("%s, %s %s", a.Name, a.Instrument, a.Granularity)
}

// readMarket reads the market data of a check into args, after the click and before its transaction, because the read can use
// the network. object is the object of the card. A failed read is a refusal, because nothing is stored.
func (s *Server) readMarket(ctx context.Context, args map[string]any, object string) error {
	a, err := findAgent(ctx, s.st.DB, args["agent"])
	if chat.IsRefusal(err) || err == nil && agentObject(a) != object {
		return nil // the transaction finds the change and refuses the click
	}
	if err == nil {
		args["market"], err = s.operatorSnapshot(ctx, a)
	}
	switch {
	case err == nil:
		return nil
	case marketdata.IsPricesOff(err):
		return chat.Refuse("Nothing started. %w.", err)
	case errors.Is(err, marketdata.ErrStale):
		return chat.Refuse("The market data of %s %s is too old or incomplete, so nothing started. The Desk shows the state of the system. Try again when new bars have arrived.", a.Instrument, a.Granularity)
	}
	s.log.Error("market data for a check", "err", err)
	return chat.Refuse("The market data could not be read, so nothing started. Try again.")
}

// startCheck makes one run for one agent.
func (s *Server) startCheck(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	a, err := findAgent(ctx, tx, args["agent"])
	if err != nil {
		return c, err
	}
	cfg, err := settings.Load(ctx, tx)
	if err != nil {
		return c, err
	}
	state, err := json.Marshal(a)
	return copilotChange{
		card:    copilotCard{Object: agentObject(a), New: "one run", Notes: checkNotes(a, cfg.Values), state: string(state)},
		untried: true, new: a.ID,
		run: func() (int64, error) {
			market, _ := args["market"].(json.RawMessage) // from readMarket only, because no argument of a model has this type
			var of struct{ Instrument, Granularity string }
			if json.Unmarshal(market, &of) != nil || of.Instrument != a.Instrument || of.Granularity != a.Granularity {
				return 0, errChanged // the agent had another pair during the read
			}
			res, err := s.st.IngestTx(ctx, tx, operatorRun("operator", a, market))
			if err != nil {
				return 0, err
			}
			if len(res.Runs) != 1 || !res.Runs[0].Created {
				return 0, fmt.Errorf("a check of agent %s made the runs %v, want one new run", a.ID, res.Runs)
			}
			return res.Runs[0].RunID, nil
		},
	}, err
}

// checkNotes says what a check of an agent costs. Any runtime that is not known to be free counts as paid.
func checkNotes(a queue.Agent, values map[string]any) []string {
	switch a.Runtime {
	case "mock":
		return []string{"The check makes no paid model call. Nothing is executed."}
	case spend.ClaudeCode:
		return []string{"The check uses your Claude Code subscription. The daily limit does not apply. Nothing is executed."}
	}
	notes := []string{fmt.Sprintf("The check makes paid model calls. They stop at the daily limit of $%s. Nothing is executed.", dailyLimit(values))}
	key, _ := values["TYPESAFE_API_KEY"].(string)
	// the worker offers the tool by the first two, and the server answers it only with the last one
	if slices.Contains(a.AllowedTools, "get_prediction") && domain.PredictionGranularity(a.Granularity) && prediction.Active(key, values["predictionEnabled"]) {
		notes = append(notes, "It can also ask for a prediction. The daily limit does not count that call.")
	}
	return notes
}

func (s *Server) switchAlertRule(ctx context.Context, tx *sql.Tx, args map[string]any) (c copilotChange, err error) {
	on, err := onArg(args)
	if err != nil {
		return c, err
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
