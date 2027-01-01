package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
	"github.com/mfittko/market-signals/platform/internal/watch"
)

// chatPage is the page of the console that a question comes from. A question stores it, so its JSON form is also the
// context column of chat_messages.
type chatPage struct {
	Page        string `json:"page"`
	ID          string `json:"id,omitempty"`          // the number of a run or the name of the open strategy
	Instrument  string `json:"instrument,omitempty"`  // with Granularity, the chart of an instrument page
	Granularity string `json:"granularity,omitempty"` // both are empty when the chart could not be read
}

func (p chatPage) valid() bool {
	charted := p.Instrument != "" || p.Granularity != ""
	// a question can also come from a position, which open_page does not open
	if p.Page != "position" && !slices.ContainsFunc(chat.Pages, func(known chat.Page) bool { return known.Name == p.Page }) {
		return false
	}
	switch p.Page {
	case "instrument":
		return p.ID == "" && (!charted || checkScope(p.Instrument, p.Granularity) == nil)
	case "run":
		n, err := strconv.ParseInt(p.ID, 10, 64)
		return !charted && err == nil && n > 0 && strconv.FormatInt(n, 10) == p.ID
	case "strategies":
		return !charted && (p.ID == "" || settings.StrategyName.MatchString(p.ID))
	}
	return !charted && p.ID == ""
}

// pastMsg is an earlier message for the model. Page names the page or the chart of a question, "" when it is not stored.
type pastMsg struct {
	chatMsg
	Page string `json:"page,omitempty"`
}

// storedPage names the page in a context column. An imported message holds other data there, so only a valid page counts.
func storedPage(stored *string) string {
	var p chatPage
	if stored == nil || json.Unmarshal([]byte(*stored), &p) != nil || !p.valid() {
		return ""
	}
	if p.Instrument != "" {
		return p.Instrument + " " + p.Granularity
	}
	return strings.TrimSpace(p.Page + " " + p.ID)
}

const (
	pageLimit = 8000 // bytes of the JSON of one page
	nameLimit = 100
	cutMark   = " [cut]"
)

// cutText keeps the start of a text that takes more than limit bytes in JSON, where one character can take six, and marks it.
func cutText(text string, limit int) string {
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	size, end := 0, 0
	for i, r := range text {
		encoded, _ := json.Marshal(string(r))
		size += len(encoded) - len(`""`)
		if size > limit {
			return text[:end] + cutMark
		}
		if size <= limit-len(cutMark) {
			end = i + utf8.RuneLen(r)
		}
	}
	return text
}

// pageList is a list of a page with the newest entry first. stored counts all its entries, also those that were not read.
type pageList struct {
	entries []map[string]any
	stored  int
}

// fitPage encodes data and its lists in at most pageLimit bytes. The longest list loses its last entry until they fit, and
// omitted counts the missing entries of each list.
func fitPage(data map[string]any, lists map[string]pageList) (json.RawMessage, error) {
	for {
		omitted, longest := map[string]int{}, ""
		for _, name := range slices.Sorted(maps.Keys(lists)) {
			l := lists[name]
			data[name] = append([]map[string]any{}, l.entries...) // an empty list is [], not null
			if n := l.stored - len(l.entries); n > 0 {
				omitted[name] = n
			}
			if len(l.entries) > len(lists[longest].entries) {
				longest = name
			}
		}
		if len(omitted) > 0 {
			data["omitted"] = omitted
		}
		raw, err := json.Marshal(data)
		if err != nil || len(raw) <= pageLimit {
			return raw, err
		}
		l, ok := lists[longest]
		if !ok {
			return nil, errors.New("page data is over the limit")
		}
		l.entries = l.entries[:len(l.entries)-1]
		lists[longest] = l
	}
}

// pageData returns what the model reads about a page without a chart. Each function below copies named fields. A text that
// can hold a raw error, a headline, a signal reason or a setting stays out, or only its closed code goes in.
// The proposal text of an open run is the exception: it goes in as untrusted data and can mention a headline or a signal reason.
func (s *Server) pageData(ctx context.Context, p chatPage) (json.RawMessage, error) {
	switch p.Page {
	case "desk", "bots", "settings":
		return s.systemPage(ctx, p.Page == "desk")
	case "portfolio", "evaluation", "position":
		return s.paperPage(ctx)
	case "strategies":
		return s.strategiesPage(ctx, p.ID)
	case "runs", "coverage":
		return s.runsPage(ctx)
	case "run":
		return s.runPage(ctx, p.ID)
	case "alerts":
		return s.alertsPage(ctx)
	case "instrument":
		return fitPage(map[string]any{"note": "The chart of this page could not be read."}, nil)
	}
	return fitPage(map[string]any{"note": "This page has no data."}, nil)
}

// openPage checks the id of a page that the model opens and reads its data. The event then names the page, the checked id and a
// label, and the browser builds the address from its own list. A refusal names the valid ids, and nothing opens.
func (s *Server) openPage(ctx context.Context, page chat.Page, id string, zone *time.Location, send func(any) error) (data json.RawMessage, view chat.Thread, err error) {
	p, label := chatPage{Page: page.Name, ID: id}, page.Title
	switch {
	case page.Name == "instrument":
		symbol, granularity, _ := strings.Cut(id, " ")
		symbols, err := chat.Symbols(ctx, s.st.DB)
		if err != nil {
			return nil, view, err
		}
		if !slices.Contains(strings.Split(symbols, ", "), symbol) {
			return nil, view, chat.Refuse("id: unknown instrument, expected one of: %s", symbols)
		}
		if granularity == "" {
			if granularity, err = s.defaultGranularity(ctx, symbol); err != nil {
				return nil, view, err
			}
		}
		if checkScope(symbol, granularity) != nil {
			return nil, view, chat.Refuse("id: unknown timeframe, write M or H and the number of minutes or hours behind the instrument, as in %s M5", symbol)
		}
		if err := s.st.DB.QueryRowContext(ctx, "SELECT name FROM instruments WHERE symbol=?", symbol).Scan(&label); err != nil {
			return nil, view, err
		}
		id, label = symbol+" "+granularity, label+", "+granularity
		view = chat.Thread{Instrument: &symbol, Granularity: &granularity}
		market, err := s.chatMarket(ctx, symbol, granularity, zone)
		if err != nil {
			return nil, view, err
		}
		delete(market, "traderMemories") // the message of the question holds them
		market["instrument"], market["granularity"] = symbol, granularity
		if data, err = fitChart(market); err != nil {
			return nil, view, err
		}
	case page.Name == "run":
		var found bool
		var newest string
		if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE id=?),
			COALESCE((SELECT group_concat(id, ', ' ORDER BY id DESC) FROM (SELECT id FROM runs ORDER BY id DESC LIMIT 10)), '')`, id).Scan(&found, &newest); err != nil {
			return nil, view, err
		}
		if !p.valid() || !found {
			return nil, view, chat.Refuse("id: unknown run, expected its number. The newest runs are: %s", newest)
		}
		label += " " + id
	case page.Name == "strategies" && id != "":
		list, err := strategyList(ctx, s.st.DB)
		if err != nil {
			return nil, view, err
		}
		var names []string
		for _, x := range list {
			if settings.StrategyName.MatchString(x.Name) {
				names = append(names, x.Name)
			}
		}
		if !slices.Contains(names, id) {
			return nil, view, chat.Refuse("id: unknown strategy, expected one of: %s", cutText(strings.Join(names, ", "), pageLimit/2))
		}
		label += ", " + id
	case !p.valid():
		return nil, view, chat.Refuse("id: the page %s takes none", page.Name)
	}
	if data == nil {
		if data, err = s.pageData(ctx, p); err != nil {
			return nil, view, err
		}
	}
	return data, view, send(map[string]string{"type": "open", "page": page.Name, "id": id, "label": label})
}

// fitChart encodes the chart data of an opened instrument in at most pageLimit bytes. The oldest candles go first.
func fitChart(market map[string]any) (json.RawMessage, error) {
	candles, _ := market["candles"].([]indicator.Candle)
	for omitted := 1; ; omitted++ {
		raw, err := json.Marshal(market)
		if err != nil || len(raw) <= pageLimit {
			return raw, err
		}
		if len(candles) == 0 {
			return nil, errors.New("chart data is over the limit")
		}
		candles = candles[1:]
		market["candles"], market["omitted"] = candles, map[string]int{"candles": omitted}
	}
}

// known returns text when it is one of the codes, else "".
func known(text string, codes ...string) string {
	if slices.Contains(codes, text) {
		return text
	}
	return ""
}

// pick copies the named fields that from holds.
func pick(from map[string]any, names ...string) map[string]any {
	out := map[string]any{}
	for _, name := range names {
		if v, ok := from[name]; ok {
			out[name] = v
		}
	}
	return out
}

// stored counts the rows of a table. The name is always a constant.
func (s *Server) stored(ctx context.Context, table string) (n int, err error) {
	err = s.st.DB.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n)
	return n, err
}

func (s *Server) systemPage(ctx context.Context, desk bool) (json.RawMessage, error) {
	state, err := s.systemState(ctx)
	if err != nil {
		return nil, err
	}
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	pauses, err := ledger.Pauses(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	faults := []map[string]any{}
	for _, c := range state["degraded"].([]degradedCondition) {
		fault := map[string]any{"name": c.Name}
		// the detail of the feed and cycle faults names watched pairs, which are settings, or hooks
		if known(c.Name, "worker_missing", "model_cap_reached", "monitor_overdue", "filter_failing", "schema_newer", "calendar_ends") != "" {
			fault["detail"] = c.Detail
		}
		faults = append(faults, fault)
	}
	stats, online := state["stats"].(*queue.Stats), 0
	for _, w := range stats.Workers {
		if w.Online {
			online++
		}
	}
	states := map[string]string{}
	bot, _ := snap.Values["bot"].(map[string]any)
	bots, _ := bot["bots"].(map[string]any)
	for pair, v := range bots {
		entry, _ := v.(map[string]any)
		states[settings.NormPair(pair)] = map[bool]string{true: "on", false: "off"}[entry["enabled"] == true]
	}
	for pair := range settings.WatchedPairs(snap.Values) { // flat bot settings have no entry for each pair
		instrument, granularity, _ := strings.Cut(pair, "|")
		b, err := strategy.ResolveBotFor(ctx, snap.Values, instrument, granularity, strategy.Store{Q: s.st.DB})
		if err != nil {
			return nil, err
		}
		if b.Enabled {
			states[pair] = "on"
		}
	}
	for pair := range pauses {
		if states[pair] != "off" { // a pause outlives the switch, and a resume does not start a bot that is off
			states[pair] = "paused"
		}
	}
	botList := []map[string]any{}
	for _, pair := range slices.Sorted(maps.Keys(states)) {
		botList = append(botList, map[string]any{"pair": pair, "state": states[pair]})
	}
	lists := map[string]pageList{"faults": {faults, len(faults)}, "bots": {botList, len(botList)}}
	if desk {
		hidden, err := settings.Hidden(ctx, s.st.DB, snap.Values)
		if err != nil {
			return nil, err
		}
		instruments := []map[string]any{}
		rows, err := s.st.DB.QueryContext(ctx, "SELECT symbol, name FROM instruments ORDER BY symbol")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var symbol, name string
			if err := rows.Scan(&symbol, &name); err != nil {
				return nil, err
			}
			if !slices.Contains(hidden, symbol) {
				instruments = append(instruments, map[string]any{"symbol": cutText(symbol, nameLimit), "name": cutText(name, nameLimit)})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		lists["instruments"] = pageList{instruments, len(instruments)}
	}
	return fitPage(map[string]any{"workersOnline": online, "runsQueued": stats.QueueDeep, "killSwitchOn": state["halted"],
		"modelSpend": pick(state["spend"].(map[string]any), "todayUsd", "capUsd")}, lists)
}

func (s *Server) paperPage(ctx context.Context) (json.RawMessage, error) {
	view, err := ledger.ConsolePortfolio(ctx, s.st.DB, time.Now())
	if err != nil {
		return nil, err
	}
	agents, err := s.st.ListPositions(ctx, "open", 500)
	if err != nil {
		return nil, err
	}
	advisory := []map[string]any{}
	for _, p := range agents {
		advisory = append(advisory, map[string]any{"id": p.ID, "instrument": p.Instrument, "granularity": p.Granularity, "side": p.Side, "notional": p.Notional,
			"entryPrice": p.EntryPrice, "entryTime": p.EntryTime, "stop": p.Stop, "target": p.Target, "lastClose": p.LastClose, "needsAttention": p.NeedsAttention})
	}
	lists := map[string]pageList{"agentPositionsOutsideTheAccount": {advisory, len(advisory)}}
	if view == nil {
		return fitPage(map[string]any{"note": "The paper account has no data yet."}, lists)
	}
	open, trades := []map[string]any{}, []map[string]any{}
	for _, p := range slices.Backward(view["positions"].([]map[string]any)) {
		open = append(open, pick(p, "instrument", "granularity", "side", "notional", "entry_price", "entry_time", "leverage", "stop", "target", "last_mark", "unrealized"))
	}
	for _, t := range view["trades"].([]map[string]any) {
		trade := pick(t, "instrument", "granularity", "side", "notional", "entry_price", "entry_time", "close_price", "close_time", "realized", "beforeReset")
		reason, _ := t["close_reason"].(string)
		trade["close_reason"] = known(reason, "stop", "target", "margin", "halt", "reset", "decision", "removed")
		trades = append(trades, trade)
	}
	n, err := s.stored(ctx, "ledger_trades")
	if err != nil {
		return nil, err
	}
	lists["openPositions"], lists["closedTrades"] = pageList{open, len(open)}, pageList{trades, n}
	return fitPage(map[string]any{"paperAccount": pick(view, "startingBalance", "cash", "marginLocked", "unrealized", "equity", "halted",
		"dayPnl", "realizedTotal", "tradeCount", "winCount", "resetAt")}, lists)
}

func (s *Server) strategiesPage(ctx context.Context, name string) (json.RawMessage, error) {
	list, err := strategyList(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	data := map[string]any{}
	if name != "" {
		open := map[string]any{"name": name}
		active, ok, err := strategy.Store{Q: s.st.DB}.ActiveByName(ctx, name)
		switch {
		case err != nil:
			return nil, err
		case ok:
			open["activeVersion"], open["text"] = active.Version, cutText(active.Prompt, pageLimit/2)
		case slices.ContainsFunc(list, func(x strategySummary) bool { return x.Name == name }):
			open["note"] = "no active version"
		default:
			open["note"] = "not found"
		}
		data["openStrategy"] = open
	}
	slices.SortStableFunc(list, func(a, b strategySummary) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	entries := []map[string]any{}
	for _, x := range list {
		entries = append(entries, map[string]any{"name": cutText(x.Name, nameLimit), "activeVersion": x.ActiveVersion, "agents": x.Agents,
			"bots": x.Bots, "archived": x.Archived, "updatedAt": x.UpdatedAt})
	}
	return fitPage(data, map[string]pageList{"strategies": {entries, len(entries)}})
}

// runEntry is one run and the reasoning of its proposal. An invalid proposal is stored as the model wrote it, so only
// known codes and numbers of it go in. A fail-safe hold holds a raw error and is no proposal.
func runEntry(r queue.Run, agent, instrument, granularity string) (map[string]any, string) {
	entry := map[string]any{"id": r.ID, "agent": cutText(agent, nameLimit), "instrument": cutText(instrument, nameLimit),
		"granularity": cutText(granularity, nameLimit), "status": r.Status, "createdAt": r.CreatedAt, "finishedAt": r.FinishedAt, "proposal": nil}
	var d domain.Decision
	if json.Unmarshal(r.Proposal, &d) != nil || d.Action == "hold" && strings.HasPrefix(d.Reasoning, "fail-safe hold:") {
		return entry, ""
	}
	entry["proposal"] = domain.Decision{Action: cmp.Or(known(d.Action, "open", "close", "hold", "tighten_stop", "set_tripwires"), "unknown"),
		Side: known(d.Side, "long", "short"), Notional: d.Notional, Stop: d.Stop, Target: d.Target, NewStop: d.NewStop, PositionID: d.PositionID}
	var v domain.Validation
	if json.Unmarshal(r.Validation, &v) == nil {
		entry["check"] = map[bool]string{true: "passed", false: "rejected"}[v.Valid]
	}
	return entry, d.Reasoning
}

func (s *Server) runsPage(ctx context.Context) (json.RawMessage, error) {
	runs, err := s.st.ListRuns(ctx, queue.RunFilter{})
	if err != nil {
		return nil, err
	}
	n, err := s.stored(ctx, "runs")
	if err != nil {
		return nil, err
	}
	entries := []map[string]any{}
	for _, r := range runs {
		entry, _ := runEntry(r.Run, r.AgentName, r.Instrument, r.Granularity)
		entries = append(entries, entry)
	}
	return fitPage(map[string]any{}, map[string]pageList{"runs": {entries, n}})
}

func (s *Server) runPage(ctx context.Context, id string) (json.RawMessage, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, err
	}
	d, err := s.st.GetRun(ctx, n)
	if errors.Is(err, queue.ErrNotFound) && ctx.Err() == nil {
		return fitPage(map[string]any{"run": map[string]any{"id": n, "note": "not found"}}, nil)
	}
	if err != nil {
		return nil, err
	}
	entry, reasoning := runEntry(d.Run, d.Agent.Name, d.Snapshot.Instrument, d.Snapshot.Granularity)
	entry["proposalText"] = cutText(reasoning, 1000)
	return fitPage(map[string]any{"run": entry}, nil)
}

func (s *Server) alertsPage(ctx context.Context) (json.RawMessage, error) {
	list, err := s.rules().List(ctx)
	if err != nil {
		return nil, err
	}
	watches, err := watch.List(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	n, err := s.stored(ctx, "watches")
	if err != nil {
		return nil, err
	}
	ruleList, watchList := []map[string]any{}, []map[string]any{}
	for _, r := range slices.Backward(list) {
		reason := known(r.Reason, "pair not watched", "waiting for data", rules.MutedByCopilot)
		if reason == "" && r.Reason != "" {
			reason = "cannot fire" // the stored text can hold an error, so only a code leaves
		}
		// the store checks each condition, so its texts are codes
		entry := map[string]any{"id": r.ID, "instrument": r.Instrument, "timeframe": r.Timeframe, "conditions": r.Conditions, "mode": r.Mode,
			"state": r.State, "reason": reason, "expiresAt": r.ExpiresAt, "lastFire": nil}
		if f := r.LastFire; f != nil {
			entry["lastFire"] = map[string]any{"barTime": f.BarTime, "close": f.Close, "delivery": f.Delivery}
		}
		ruleList = append(ruleList, entry)
	}
	for _, w := range slices.Backward(watches) {
		triggers := []map[string]any{}
		for _, t := range w.Triggers {
			triggers = append(triggers, map[string]any{"granularity": t.Granularity, "signal": t.Signal, "barTime": t.BarTime})
		}
		watchList = append(watchList, map[string]any{"id": w.ID, "instrument": w.Instrument, "state": w.State, "outcome": w.Outcome,
			"openedAt": w.OpenedAt, "deadline": w.Deadline, "triggers": triggers})
	}
	return fitPage(map[string]any{}, map[string]pageList{"rules": {ruleList, len(ruleList)}, "watches": {watchList, n}})
}
