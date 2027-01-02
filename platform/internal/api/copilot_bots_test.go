package api

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// botChat is the rig of the paper bot with a chat on the same database, so a test can run the bot after the click.
type botChat struct {
	*botRig
	chat *actionServer
}

func newBotChat(t *testing.T) *botChat {
	t.Helper()
	b := &botChat{newBotRig(t, botOpen), newActionServer(t)}
	b.chat.Server = New(b.chat.cfg, b.st, slog.Default())
	return b
}

func switchPair(action, pair string, on bool) string {
	return toolCalls("run_action", fmt.Sprintf(`{"action":%q,"pair":%q,"on":%v}`, action, pair, on))
}

func (b *botChat) values() map[string]any {
	b.t.Helper()
	snap, err := settings.Load(b.t.Context(), b.st.DB)
	if err != nil {
		b.t.Fatal(err)
	}
	return snap.Values
}

func (b *botChat) logRows() string {
	b.t.Helper()
	_, log := b.chat.stored()
	return log
}

// clicked confirms a card and fails when the change did not run. A pair has no number, so the answer holds none.
func (b *botChat) clicked(click string) {
	b.t.Helper()
	if code, body := confirm(b.chat.Server, click); code != 200 || strings.TrimSpace(body) != `{"ok":true}` {
		b.t.Fatalf("got %d %s", code, body)
	}
}

// pause books a loss over the limit of the bot and marks a bar, which pauses the bot.
func (b *botChat) pause() {
	b.t.Helper()
	b.lose("loss", "M5")
	if _, err := ledger.MarkCombo(b.t.Context(), b.st.DB, "pause", "WTICO/USD", "M5", 100, 20, 3, eventBar(516), eventBar(517)); err != nil {
		b.t.Fatal(err)
	}
	if n := b.count("SELECT count(*) FROM ledger_journal WHERE action='pause'"); n != 1 {
		b.t.Fatalf("%d pauses, want 1", n)
	}
}

func (b *botChat) paid(on bool) {
	b.t.Helper()
	b.write(settings.FromOperator, map[string]any{settings.BotModelCalls: on})
}

func TestShownPrice(t *testing.T) {
	for v, want := range map[float64]string{63.2: "63.20", 62.800000000000004: "62.80", 105: "105.00", 1.0851234: "1.08512", 43.125: "43.125", 24100.5: "24100.50"} {
		if got := shownPrice(v); got != want {
			t.Errorf("%v is shown as %s, want %s", v, got, want)
		}
	}
}

func TestASwitchedOffBotKeepsTheStopOfItsOpenPosition(t *testing.T) {
	const checked = " at each completed bar. The bot makes no decision about it any more, so only its "
	for name, tc := range map[string]struct {
		setup func(*botChat)
		notes []any
		stops int
	}{
		"with a target": {func(b *botChat) {
			b.openPosition(513, 105.02)
			b.exec("UPDATE ledger_positions SET entry_price=105.2, target=120.5")
		}, []any{"The open long position stays open. Entry 105.20, stop 105.02, target 120.50. Its stop and target are still checked" + checked + "stop, its target or a safety limit closes it."}, 1},
		"without a target": {func(b *botChat) { b.openPosition(513, 105.02) },
			[]any{"The open long position stays open. Entry 105.13, stop 105.02, no target. Its stop is still checked" + checked + "stop or a safety limit closes it."}, 1},
		"two positions": {func(b *botChat) {
			b.openPosition(512, 105.01)
			b.openPosition(513, 105.02)
		}, []any{
			"The open long position stays open. Entry 105.12, stop 105.01, no target. Its stop is still checked" + checked + "stop or a safety limit closes it.",
			"The open long position stays open. Entry 105.13, stop 105.02, no target. Its stop is still checked" + checked + "stop or a safety limit closes it."}, 2},
		"a closed position": {func(b *botChat) {
			b.openPosition(513, 105.02)
			b.exec("UPDATE ledger_positions SET closed_at=entry_time")
		}, []any{"The bot has no open position."}, 0},
		"a position of another timeframe": {func(b *botChat) {
			b.openPosition(513, 105.02)
			b.exec("UPDATE ledger_positions SET granularity='M1'")
		}, []any{"The bot has no open position."}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBotChat(t)
			tc.setup(b)
			event, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", false), `{"role":"assistant","content":"Done. The short position has entry 1, stop 2 and target 3."}`)
			want := map[string]any{"type": "card", "id": event["id"], "action": "switch_bot", "object": "WTICO/USD M5", "old": "on", "new": "off", "notes": tc.notes}
			if !reflect.DeepEqual(event, want) {
				t.Errorf("card %v, want %v", event, want)
			}
			if len(b.chat.results) != 1 || !strings.Contains(b.chat.results[0], "NOT done") {
				t.Errorf("the model got %q", b.chat.results)
			}
			b.clicked(click)
			b.runDisabled(518, "disabled") // an event bar whose low reaches the stop
			if got := b.count("SELECT count(*) FROM ledger_trades WHERE close_reason='stop' AND close_price IN (105.01, 105.02)"); got != tc.stops {
				t.Errorf("%d positions closed at the stop, want %d: %s", got, tc.stops, b.book())
			}
			if log := b.logRows(); log != "1 copilot switch_bot WTICO/USD M5 on off" {
				t.Errorf("log %s", log)
			}
		})
	}
}

func TestASwitchedOnBotOpensAPositionWhenNothingBlocksIt(t *testing.T) {
	for limit, patch := range map[string]map[string]any{"5": nil, "2.5": {"llmDailyCapUsd": 2.5}} {
		t.Run(limit, func(t *testing.T) {
			b := newBotChat(t)
			b.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			if patch != nil {
				b.write(settings.FromAPI, patch)
			}
			event, click := b.chat.card(switchPair("switch_bot", "WTICO/USD|M5", true))
			want := []any{"The bot can open paper positions from the next completed bar. Strategy: trend v1. Each event of the pair makes at most one paid model call. Calls stop at the daily limit of $" + limit + "."}
			if event["old"] != "off" || event["new"] != "on" || !reflect.DeepEqual(event["notes"], any(want)) {
				t.Errorf("card %v, want the notes %v", event, want)
			}
			b.clicked(click)
			if err := b.run(); err != nil || b.calls.Load() != 1 || b.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 {
				t.Errorf("after the click: %v, %d calls, rows %v", err, b.calls.Load(), b.rows())
			}
			if log := b.logRows(); log != "1 copilot switch_bot WTICO/USD M5 off on" {
				t.Errorf("log %s", log)
			}
		})
	}
}

func TestTheCardOfAnAlpacaBotNamesItsPartOfTheDailyLimit(t *testing.T) {
	b := newBotChat(t)
	addInstrument(t, b.st.DB, spy)
	b.write(settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,ALP/SPY|M5", "bot": map[string]any{"bots": map[string]any{
		"ALP/SPY|M5": map[string]any{"enabled": false, "strategyName": "trend"}}}})
	event, _ := b.chat.card(switchPair("switch_bot", "ALP/SPY M5", true))
	want := []any{"The bot can open paper positions from the next completed bar. Strategy: trend v1. Each event of the pair makes at most one paid model call. Calls of an Alpaca bot stop at 80% of the daily limit of $5."}
	if !reflect.DeepEqual(event["notes"], any(want)) {
		t.Errorf("card %v, want the notes %v", event, want)
	}
}

// A new store has no account, which means not halted.
func TestABotIsSwitchedOnWithoutAPaperAccount(t *testing.T) {
	b := newBotChat(t)
	b.entry(map[string]any{"enabled": false, "strategyName": "trend"})
	b.exec("DELETE FROM ledger_account")
	event, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", true))
	if notes := fmt.Sprint(event["notes"]); !strings.HasPrefix(notes, "[The bot can open paper positions from the next completed bar.") {
		t.Errorf("notes %s", notes)
	}
	b.clicked(click)
	if log := b.logRows(); log != "1 copilot switch_bot WTICO/USD M5 off on" {
		t.Errorf("log %s", log)
	}
}

func TestTheCardNamesEachReasonWhyASwitchedOnBotOpensNothing(t *testing.T) {
	halt := func(b *botChat) { b.exec("UPDATE ledger_account SET halted=true") }
	scope := func(b *botChat) { b.strategy("WTICO/USD|M1, EUR/USD|M5") }
	const halted, paused, paidOff = "the paper account is halted", "the bot is paused after its loss limit, and this change does not end the pause", "paid decisions are off, and only you can switch them on, on the page Bots"
	const outside = "the strategy trend does not cover this pair"
	for name, tc := range map[string]struct {
		setup        func(*botChat)
		reason, skip string // skip is the reason in the log of the bot
	}{
		"halted":      {halt, halted, "halted"},
		"paused":      {(*botChat).pause, paused, "paused"},
		"no strategy": {func(b *botChat) { b.exec("UPDATE strategies SET active=false") }, "the bot has no strategy with an active version", "no strategy assigned to this bot"},
		"scope":       {scope, outside, "combo not in active strategy scope"},
		"paid calls":  {func(b *botChat) { b.paid(false) }, paidOff, "paid model calls are off"},
		"two reasons": {func(b *botChat) { halt(b); b.paid(false) }, halted + "; " + paidOff, "halted"},
		"the order":   {func(b *botChat) { b.paid(false); scope(b); b.pause(); halt(b) }, strings.Join([]string{halted, paused, outside, paidOff}, "; "), "halted"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBotChat(t)
			b.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			tc.setup(b)
			guards := func() string {
				return fmt.Sprint(b.values()[settings.BotModelCalls], b.count("SELECT halted FROM ledger_account"), b.count("SELECT count(*) FROM ledger_journal WHERE action IN ('pause', 'resume', 'halt', 'reset')"))
			}
			before := guards()
			event, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", true))
			if want := []any{"The bot will be on, but it opens nothing: " + tc.reason + "."}; !reflect.DeepEqual(event["notes"], any(want)) {
				t.Errorf("notes %v, want %v", event["notes"], want)
			}
			b.clicked(click)
			if after := guards(); after != before {
				t.Errorf("paid switch, halt and pauses are %s, were %s", after, before)
			}
			b.runDisabled(518, tc.skip) // the event bar gives no decision
			if n := b.count("SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL"); n != 0 {
				t.Errorf("%d open positions", n)
			}
		})
	}
}

func TestABotCardDoesNothingAfterAChangeOfItsState(t *testing.T) {
	open := func(b *botChat) { b.openPosition(513, 105.02) }
	for name, tc := range map[string]struct{ before, change func(*botChat) }{
		"a position opens":  {nil, open},
		"a position closes": {open, func(b *botChat) { b.exec("UPDATE ledger_positions SET closed_at=entry_time") }},
		"a new version": {nil, func(b *botChat) {
			b.exec(`UPDATE strategies SET active=false; INSERT INTO strategies (name,version,prompt,created_by,created_at,active,archived,dedicated)
				VALUES ('trend',2,'new rules','test',?,true,false,false)`, db.TS(eventStart))
		}},
		"an archived strategy":              {nil, func(b *botChat) { b.exec("UPDATE strategies SET archived=true") }},
		"another strategy":                  {nil, func(b *botChat) { b.exec(`UPDATE settings SET value=replace(value, 'trend', 'other') WHERE key='bot'`) }},
		"a scope that still holds the pair": {nil, func(b *botChat) { b.strategy("WTICO/USD|M5, EUR/USD|M5") }},
		"a pause starts":                    {nil, (*botChat).pause},
		"a pause ends": {(*botChat).pause, func(b *botChat) {
			id := int64(b.count("SELECT id FROM ledger_journal WHERE action='pause'"))
			if err := ledger.ResumePause(b.t.Context(), b.st.DB, id, eventBar(518)); err != nil {
				b.t.Fatal(err)
			}
		}},
		"a halt":          {nil, func(b *botChat) { b.exec("UPDATE ledger_account SET halted=true") }},
		"the paid switch": {nil, func(b *botChat) { b.paid(false) }},
	} {
		for _, on := range []bool{true, false} {
			t.Run(name+" "+onOff(on), func(t *testing.T) {
				b := newBotChat(t)
				b.entry(map[string]any{"enabled": !on, "strategyName": "trend"})
				if tc.before != nil {
					tc.before(b)
				}
				_, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", on))
				tc.change(b)
				before := b.chat.tables()
				if code, body := confirm(b.chat.Server, click); code != 412 || !strings.Contains(body, "Not done. The state changed. Ask again.") {
					t.Errorf("got %d %s", code, body)
				}
				b.chat.unchanged(name, before)
			})
		}
	}
}

// The stored key of the bot has a space, and the other bot has its own fields.
func TestAClickOnOneBotKeepsTheSaveOfAnother(t *testing.T) {
	b := newBotChat(t)
	block := func(first, second bool) map[string]any {
		return map[string]any{"reviewTriggerPct": 2.0, "leverage": map[string]any{"WTICO/USD": 5.0}, "bots": map[string]any{
			"WTICO/USD| M5": map[string]any{"enabled": first, "strategyName": "trend", "allocationPct": 40.0},
			"EUR/USD|H1":    map[string]any{"enabled": second, "strategyName": "other", "riskPct": 2.0}}}
	}
	b.write(settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,EUR/USD|H1", "bot": block(true, false)})
	_, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", false))
	b.write(settings.FromAPI, map[string]any{"bot": block(true, true)})
	want := b.values()
	want["bot"] = block(false, true)
	b.clicked(click)
	if got := b.values(); !reflect.DeepEqual(got, want) {
		t.Errorf("settings %v, want %v", got, want)
	}
}

func TestARefusedSwitchOfAPairGivesNoCard(t *testing.T) {
	bot := func(pair string, on bool) string { return switchPair("switch_bot", pair, on) }
	messages := func(pair string, on bool) string { return switchPair("switch_pair_messages", pair, on) }
	const known = "WTICO/USD M5 off"
	flat := func(b *botChat) { b.exec(`UPDATE settings SET value='{"enabled":true}' WHERE key='bot'`) }
	for name, tc := range map[string]struct {
		setup      func(*botChat)
		call, want string
	}{
		"without its watched pair":      {func(b *botChat) { b.write(settings.FromAPI, map[string]any{"watchers": "EUR/USD|M5"}) }, bot("WTICO/USD M5", true), "an enabled bot needs its pair in the watcher list: WTICO/USD|M5"},
		"while OANDA is off":            {func(b *botChat) { b.write(settings.FromAPI, map[string]any{"oandaOff": true}) }, bot("WTICO/USD M5", true), "WTICO/USD, Paper bot M5: Switch OANDA on first."},
		"another timeframe":             {nil, bot("WTICO/USD H1", true), "pair: no bot has it, expected one of: " + known},
		"no timeframe":                  {nil, bot("WTICO/USD", true), "pair: no bot has it, expected one of: " + known},
		"no pair":                       {nil, toolCalls("run_action", `{"action":"switch_bot","on":true}`), "pair: no bot has it, expected one of: " + known},
		"a pair of a wrong type":        {nil, toolCalls("run_action", `{"action":"switch_bot","pair":7,"on":true}`), "pair: no bot has it, expected one of: " + known},
		"no direction":                  {nil, toolCalls("run_action", `{"action":"switch_bot","pair":"WTICO/USD M5"}`), "on: expected true or false"},
		"already off":                   {nil, bot("WTICO/USD M5", false), "the bot of WTICO/USD M5 is already off, so nothing changed"},
		"a flat bot block":              {flat, bot("WTICO/USD M5", false), "add the bot on the page Bots"},
		"no bot":                        {func(b *botChat) { b.entry(nil) }, bot("WTICO/USD M5", true), "add the bot on the page Bots"},
		"messages of an unwatched pair": {nil, messages("EUR/USD M5", false), "pair: not watched, expected one of: WTICO/USD M5 on. For another pair, tell the operator: watch the pair on the page Alerts"},
		"messages without a timeframe":  {nil, messages("WTICO/USD", false), "pair: not watched, expected one of: WTICO/USD M5 on. For another pair, tell the operator: watch the pair on the page Alerts"},
		"messages without a direction":  {nil, toolCalls("run_action", `{"action":"switch_pair_messages","pair":"WTICO/USD M5"}`), "on: expected true or false"},
		"messages that are on":          {nil, messages("WTICO/USD M5", true), "the messages of WTICO/USD M5 are already on, so nothing changed"},
		"a fund in M1 of an older store": {func(b *botChat) {
			testutil.StoreSettings(t, b.st.DB, map[string]any{"watchers": "WTICO/USD|M5,ALP/SPY|M1", "bot": map[string]any{"bots": map[string]any{
				"ALP/SPY|M1": map[string]any{"enabled": false, "strategyName": "trend"}}}})
		}, bot("ALP/SPY M1", true), "choose M5, M15 or M30, or choose another instrument."},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBotChat(t)
			b.entry(map[string]any{"enabled": false, "strategyName": "trend"})
			if tc.setup != nil {
				tc.setup(b)
			}
			before := b.chat.tables()
			event, _ := b.chat.card(tc.call, cardCalls["memory"]) // the refused call does not use up the one card of the answer
			if event["action"] != "save_memory" || len(b.chat.results) != 2 || !strings.Contains(b.chat.results[0], tc.want) {
				t.Errorf("card %v, the model got %q, want %s", event, b.chat.results, tc.want)
			}
			b.chat.unchanged(name, before)
		})
	}
}

// The pair is no longer watched at the click, or OANDA is off. The refusal stores nothing, and the card works after the correction.
func TestABotCardWorksAgainAfterTheCorrection(t *testing.T) {
	for _, c := range []struct {
		change, back map[string]any
		want         string
	}{
		{map[string]any{"watchers": "EUR/USD|M5"}, map[string]any{"watchers": "WTICO/USD|M5"}, "an enabled bot needs its pair in the watcher list: WTICO/USD|M5"},
		{map[string]any{"oandaOff": true}, map[string]any{"oandaOff": false}, "OANDA is switched off, so the bot would get no prices. WTICO/USD, Paper bot M5: Switch OANDA on first."},
	} {
		b := newBotChat(t)
		b.entry(map[string]any{"enabled": false, "strategyName": "trend"})
		_, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", true))
		b.write(settings.FromAPI, c.change)
		before := b.chat.tables()
		if code, body := confirm(b.chat.Server, click); code != 409 || !strings.Contains(body, c.want) {
			t.Errorf("got %d %s", code, body)
		}
		b.chat.unchanged("a refused click", before)
		b.write(settings.FromAPI, c.back)
		b.clicked(click)
	}
}

// An older or changed store can hold any choice together with an open position.
func TestAPaperPositionGetsItsPricesAndItsStopWhateverIsStored(t *testing.T) {
	b := newBotRig(t, botOpen)
	b.openPosition(513, 105.02)
	bars, err := marketdata.Recent(t.Context(), b.st.DB, "WTICO/USD", "M5", 521)
	if err != nil {
		t.Fatal(err)
	}
	b.exec(`DELETE FROM candles WHERE time >= ?`, db.TS(eventBar(518))) // the bar that reaches the stop is not loaded yet
	b.entry(map[string]any{"enabled": false, "strategyName": "trend"})
	testutil.StoreSettings(t, b.st.DB, map[string]any{"oandaOff": true, "oandaHidden": []any{"WTICO/USD"}})
	var rows []string
	for _, c := range bars[515:519] {
		rows = append(rows, fmt.Sprintf(`{"time":%q,"complete":true,"volume":%v,"mid":{"o":"%v","h":"%v","l":"%v","c":"%v"}}`,
			c.Time.Format(marketdata.EngineTime), c.Volume, c.Open, c.High, c.Low, c.Close))
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"candles":[%s]}`, strings.Join(rows, ","))
	}))
	defer up.Close()
	k := &marketdata.Keeper{Store: marketdata.PGStore{DB: b.st.DB}, Feeds: oandaAt(b.st.DB, up.URL), Log: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return eventBar(519).Add(5 * time.Second) }, Pause: time.Nanosecond}
	if err := k.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.runDisabled(518, "disabled")
	if n := b.count("SELECT count(*) FROM ledger_trades WHERE close_reason='stop' AND close_price=105.02"); n != 1 {
		t.Errorf("%d positions closed at the stop, want 1: %s", n, b.book())
	}
}

func TestTheMessagesOfAPairChangeOnlyTheMutedPairs(t *testing.T) {
	for name, tc := range map[string]struct{ stored, off, on any }{
		"no list":       {nil, "WTICO/USD|M5", nil},
		"other entries": {"EUR/USD|H1 , XAU/USD|M5", "EUR/USD|H1 , XAU/USD|M5,WTICO/USD|M5", "EUR/USD|H1 , XAU/USD|M5"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBotChat(t)
			b.openPosition(505, 90)
			b.write(settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,EUR/USD|H1", "mutedPairs": tc.stored})
			original := b.values()
			for _, step := range []struct {
				on   bool
				want any
			}{{false, tc.off}, {true, tc.on}} {
				event, click := b.chat.card(switchPair("switch_pair_messages", "WTICO/USD M5", step.on))
				want := map[string]any{"type": "card", "id": event["id"], "action": "switch_pair_messages", "object": "WTICO/USD M5", "old": onOff(!step.on), "new": onOff(step.on),
					"notes": []any{"The pair stays watched. Its bot and its alert rules do not change."}}
				if !reflect.DeepEqual(event, want) {
					t.Errorf("card %v, want %v", event, want)
				}
				b.clicked(click)
				stored := maps.Clone(original)
				delete(stored, "mutedPairs")
				if step.want != nil {
					stored["mutedPairs"] = step.want
				}
				if got := b.values(); !reflect.DeepEqual(got, stored) {
					t.Errorf("settings %v, want %v", got, stored)
				}
			}
			if log := b.logRows(); log != "1 copilot switch_pair_messages WTICO/USD M5 on off|2 copilot switch_pair_messages WTICO/USD M5 off on" {
				t.Errorf("log %s", log)
			}
		})
	}
}

// A store can hold more pairs of Alpaca than the limit. The card of one of them adds none, so it works.
func TestACardWorksAboveTheLimitOfAlpacaPairs(t *testing.T) {
	b, watchers := newBotChat(t), "WTICO/USD|M5"
	for i := range 21 {
		watchers += fmt.Sprintf(",ALP/T%d|M5", i)
	}
	testutil.StoreSettings(t, b.st.DB, map[string]any{"watchers": watchers})
	_, click := b.chat.card(switchPair("switch_pair_messages", "ALP/T20 M5", false))
	b.clicked(click)
	if got := b.values(); got["mutedPairs"] != "ALP/T20|M5" || got["watchers"] != watchers {
		t.Errorf("stored %v", got)
	}
	for _, err := range []error{settings.AlpacaPairLimit, settings.AlpacaTimeframe, settings.AlpacaMissing} {
		if !refusedWrite(err) {
			t.Errorf("a card shows no text for %q", err)
		}
	}
}

func TestAMessageCardDoesNothingWhenAnotherTabMutedThePair(t *testing.T) {
	b := newBotChat(t)
	_, click := b.chat.card(switchPair("switch_pair_messages", "WTICO/USD M5", false))
	b.write(settings.FromAPI, map[string]any{"mutedPairs": "WTICO/USD|M5"})
	before := b.chat.tables()
	if code, body := confirm(b.chat.Server, click); code != 412 {
		t.Errorf("got %d %s", code, body)
	}
	b.chat.unchanged("a muted pair", before)
}

// The mark and the time of an open position move at each bar, and the card stays valid.
func TestABotCardStaysValidWhenThePriceMoves(t *testing.T) {
	b := newBotChat(t)
	b.openPosition(513, 90)
	_, click := b.chat.card(switchPair("switch_bot", "WTICO/USD M5", false))
	b.exec("UPDATE ledger_positions SET last_mark=104, last_mark_at=?", db.TS(eventBar(517).Add(time.Minute)))
	b.clicked(click)
}
