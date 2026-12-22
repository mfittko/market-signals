package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	process "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestPaperSwitch(t *testing.T) {
	for _, scenario := range []string{
		"round trip", "mark", "close", "fractional close", "open then close",
		"margin", "equal margin", "equal mark", "equal close",
		"sibling mark", "stale mark", "stale close", "regressed mark", "regressed close",
	} {
		t.Run(scenario, func(t *testing.T) { paperSwitch(t, scenario) })
	}
}

func paperSwitch(t *testing.T, scenario string) {
	const selected = "WTICO/USD|M5"
	sibling := "WTICO/USD|M15"
	if scenario == "mark" || scenario == "stale mark" || strings.HasPrefix(scenario, "regressed ") ||
		scenario == "equal mark" || strings.HasSuffix(scenario, "margin") {
		sibling = "EUR/USD|M15" // Node marks all positions in a quoted instrument.
	}
	ctx, dir := t.Context(), t.TempDir()
	s, _ := lite(t)
	must(t, s.UpsertAgent(ctx, agent("bot")))
	script, err := filepath.Abs("testdata/paper-switch.mjs")
	must(t, err)
	nodeBots := map[string]any{sibling: map[string]any{"enabled": true}, selected: map[string]any{"enabled": false}}
	eventTime := bookingStart.Add(-4 * time.Minute)
	nodeOperation := func(pair, operation string) error {
		raw, err := json.Marshal(map[string]any{"bot": map[string]any{"bots": nodeBots}})
		must(t, err)
		timeout, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		at := bookingStart.Add(-5 * time.Minute)
		if operation != "open" {
			at = eventTime
			if strings.HasPrefix(scenario, "stale ") {
				at = at.Add(-2 * time.Minute)
			}
		}
		notional := "100"
		if scenario == "fractional close" && pair == selected {
			notional = "102"
		}
		cmd := process.CommandContext(timeout, "node", script, pair, string(raw), operation, db.TS(at), notional)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			var exit *process.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 2 {
				return ledger.ErrWriterStopped
			}
			t.Fatalf("Node paper operation needs node:sqlite: %v %s", err, out)
		}
		return nil
	}
	must(t, nodeOperation(sibling, "open"))
	if scenario != "round trip" && scenario != "open then close" {
		nodeBots[sibling], nodeBots[selected] = nodeBots[selected], nodeBots[sibling]
		must(t, nodeOperation(selected, "open"))
	}
	path := filepath.Join(dir, "node.db")
	n, err := db.Open(ctx, path)
	must(t, err)
	defer n.Close()
	node := NewDB(n)
	exec(t, node, "CREATE TABLE bot_state (key TEXT PRIMARY KEY, value REAL); INSERT INTO bot_state VALUES ('peak_equity',10000)")
	report, err := ledger.ImportNode(ctx, s.DB, path, true, bookingStart)
	must(t, err)
	if !report.OK() {
		t.Fatal(report.Differences)
	}
	exec(t, s, "UPDATE ledger_account SET peak_equity=10000")
	enable := func(owner, pair string) {
		bots := map[string]any{}
		for _, k := range []string{selected, sibling} {
			nodeBots[k] = map[string]any{"enabled": owner == "node" && pair == k}
			bots[k] = map[string]any{"enabled": owner == "go" && pair == k}
		}
		_, _, err := settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{
			"watchers": selected + "," + sibling, "bot": map[string]any{"bots": bots},
		}, nil)
		must(t, err)
	}
	// Dedicated observers see any commit by another connection, including settings.
	versions := func(d *sql.DB) func() int {
		c, err := d.Conn(ctx)
		must(t, err)
		t.Cleanup(func() { c.Close() })
		return func() int {
			var version int
			must(t, c.QueryRowContext(ctx, "PRAGMA data_version").Scan(&version))
			return version
		}
	}
	gv, nv := versions(s.DB), versions(n)
	refuse := func(reason string, op func() error) {
		t.Helper()
		g, n := gv(), nv()
		before, err := json.Marshal(nodeBots)
		must(t, err)
		err = op()
		after, _ := json.Marshal(nodeBots)
		if err == nil || !strings.Contains(err.Error(), reason) || gv() != g || nv() != n || string(before) != string(after) {
			t.Fatalf("want refusal %q without writes, got %v", reason, err)
		}
		t.Log(err)
	}
	enable("node", selected)
	for _, pair := range []string{"WTICO/USD", "WTICO/USD| M5", "WTICO/USD|bogus"} {
		nodeBots[pair] = map[string]any{"enabled": false}
		refuse("combo", func() error {
			_, err := ledger.NewPaperSwitch(ctx, s.DB, n, nodeBots, pair)
			return err
		})
		delete(nodeBots, pair)
	}
	h, err := ledger.NewPaperSwitch(ctx, s.DB, n, nodeBots, selected)
	must(t, err)
	open := func(pair string) error {
		return h.Run(ctx, "node", pair, func() error { return nodeOperation(pair, "open") })
	}
	apply := func(pair string, at time.Time) error {
		return h.Run(ctx, "go", pair, func() error {
			return s.BookPaperDecision(ctx, "WTICO/USD", strings.Split(pair, "|")[1], at, bookingTerms)
		})
	}
	move := func(from, to string) {
		t.Helper()
		transfer := func() error { return h.Transfer(ctx, to, bookingStart) }
		refuse("writer", transfer)
		enable(from, sibling)
		refuse("writer", transfer)
		enable("go", sibling)
		nodeBots[selected] = map[string]any{"enabled": true}
		nodeBots[sibling] = map[string]any{"enabled": true}
		for range 16 {
			refuse("stop node writer "+sibling, transfer)
		}
		enable("", "")
		// A mismatched staged write must roll back even after the initial checks pass.
		target, table := s, "ledger_account"
		if to == "node" {
			target, table = node, "portfolio"
		}
		exec(t, target, "CREATE TRIGGER drift AFTER UPDATE OF halted ON "+table+" BEGIN UPDATE "+table+" SET cash=cash+1; END")
		refuse("cash", transfer)
		exec(t, target, "DROP TRIGGER drift")
		if to == "go" {
			stopped := func() {
				refuse("stopped", func() error { return open(selected) })
				refuse("stopped", func() error { return apply(selected, bookingStart) })
			}
			exec(t, s, `CREATE TRIGGER stale AFTER UPDATE OF halted ON ledger_account BEGIN
				INSERT INTO settings_revisions(source,keys) VALUES ('api','["watchers"]'); END`)
			var stale settings.StaleError
			if err := transfer(); !errors.As(err, &stale) {
				t.Fatalf("expected stale settings: %v", err)
			}
			stopped()
			exec(t, s, "DROP TRIGGER stale")
			// Interrupt after committing the book but before changing owner.
			exec(t, s, "CREATE TRIGGER interrupt BEFORE INSERT ON settings_revisions BEGIN SELECT RAISE(ABORT,'interrupt'); END")
			if err := transfer(); err == nil || !strings.Contains(err.Error(), "interrupt") {
				t.Fatalf("expected interrupted owner write: %v", err)
			}
			stopped()
			exec(t, s, "DROP TRIGGER interrupt")
			exec(t, s, "CREATE TRIGGER resume BEFORE INSERT ON settings_revisions WHEN NEW.source='api' BEGIN SELECT RAISE(ABORT,'resume'); END")
			if err := transfer(); err == nil || !strings.Contains(err.Error(), "resume") {
				t.Fatalf("expected interrupted enablement: %v", err)
			}
			if count(t, s, `SELECT count(*) FROM settings WHERE key='jobOwner.bot' AND value='"go"'`) != 1 {
				t.Fatal("expected owner to have changed before resume")
			}
			stopped()
			exec(t, s, "DROP TRIGGER resume")
		} else {
			nodeBots[sibling] = nodeBots[selected] // shared disabled defaults
		}
		must(t, transfer())
		if nodeBots[sibling].(map[string]any)["enabled"] != false {
			t.Fatal("transfer enabled the sibling through shared defaults")
		}
		refuse("writer", transfer)
		snap, err := settings.Load(ctx, s.DB)
		must(t, err)
		if snap.Values["jobOwner.bot"] != to {
			t.Fatal(snap)
		}
		enable("", "")
		must(t, transfer()) // repeating a stopped import cannot duplicate a trade
	}
	if scenario != "round trip" {
		op, reason := strings.TrimPrefix(scenario, "equal "), ""
		if op != scenario {
			eventTime = eventTime.Add(-time.Minute)
		}
		profit, cash := 2.0, 9992.0
		price, closeReason := 102.0, "decision"
		switch scenario {
		case "margin":
			price, closeReason, profit, cash = 90, "margin", -10, 9980
		case "fractional close":
			op, profit, cash = "close", 2.04, 9992.04
		case "regressed mark", "regressed close":
			eventTime = eventTime.Add(time.Minute)
			must(t, h.Run(ctx, "node", selected, func() error { return nodeOperation(selected, "mark") }))
			eventTime = eventTime.Add(-time.Minute)
			op = strings.TrimPrefix(scenario, "regressed ")
		case "open then close":
			must(t, open(selected))
			op, reason = "close", "original stop"
		case "sibling mark":
			op, reason = "mark", "positions"
		case "stale mark", "stale close":
			op = strings.TrimPrefix(scenario, "stale ")
		}
		err := h.Run(ctx, "node", selected, func() error { return nodeOperation(selected, op) })
		if strings.HasPrefix(scenario, "regressed ") || strings.HasPrefix(scenario, "stale ") ||
			scenario == "equal mark" || scenario == "equal margin" {
			if err == nil || !strings.Contains(err.Error(), "stale") {
				t.Fatalf("expected stale %s refusal, got %v", op, err)
			}
			enable("", "")
			diff := "positions"
			if op == "close" {
				diff = "cash"
			}
			refuse(diff, func() error { return h.Transfer(ctx, "go", bookingStart) })
			return
		}
		must(t, err)
		if reason != "" {
			enable("", "")
			refuse(reason, func() error { return h.Transfer(ctx, "go", bookingStart) })
			return
		}
		move("node", "go")
		move("go", "node")
		_, err = ledger.NewPaperSwitch(ctx, s.DB, n, nodeBots, selected)
		must(t, err) // compare both current books again after rollback
		if count(t, s, "SELECT count(*) FROM ledger_positions WHERE id=1 AND granularity='M15' AND last_mark=100 AND closed_at IS NULL") != 1 ||
			count(t, s, "SELECT count(*) FROM ledger_account WHERE starting_balance=10000 AND peak_equity=10000 AND halted=0") != 1 {
			t.Fatal("changed sibling or shared account")
		}
		stamp := db.TS(eventTime)
		if op == "mark" {
			if count(t, s, "SELECT count(*) FROM ledger_positions WHERE id=2 AND last_mark=102 AND last_mark_at=? AND closed_at IS NULL", stamp) != 1 ||
				count(t, s, "SELECT cash FROM ledger_account") != 9980 || count(t, s, "SELECT count(*) FROM ledger_trades") != 0 {
				t.Fatal("expected only the selected mark and timestamp to change")
			}
		} else if count(t, s, "SELECT count(*) FROM ledger_positions WHERE id=2 AND closed_at=? AND stop=90", stamp) != 1 ||
			count(t, s, "SELECT count(*) FROM ledger_trades WHERE position_id=2 AND close_price=? AND close_time=? AND realized=? AND close_reason=?", price, stamp, profit, closeReason) != 1 ||
			count(t, s, "SELECT count(*) FROM ledger_trades") != 1 || count(t, s, "SELECT count(*) FROM ledger_account WHERE cash=?", cash) != 1 {
			t.Fatal("expected one close returning margin and profit")
		}
		return
	}
	nodeBots[sibling] = map[string]any{"enabled": true}
	refuse("writer", func() error { return open(selected) })
	enable("node", selected)
	must(t, open(selected))
	enable("", "")
	nodeBots["WTICO/USD | M5"] = map[string]any{"enabled": false}
	refuse("combo", func() error { return h.Transfer(ctx, "go", bookingStart) })
	delete(nodeBots, "WTICO/USD | M5")
	for _, change := range []struct{ field, table, column string }{
		{"stale", "positions", "stale"},
		{"positions", "positions", "stop"}, {"cash", "portfolio", "cash"},
		{"peak", "bot_state", "value"}, {"halt", "portfolio", "halted"},
	} {
		q := "UPDATE " + change.table + " SET " + change.column + "=" + change.column + "+?"
		if change.table == "positions" {
			q += " WHERE granularity='M5'"
		}
		exec(t, node, q, 1)
		refuse(change.field, func() error { return h.Transfer(ctx, "go", bookingStart) })
		exec(t, node, q, -1)
	}
	exec(t, s, "UPDATE ledger_account SET cash=cash-1")
	refuse("cash", func() error { return h.Transfer(ctx, "go", bookingStart) })
	refuse("cash", func() error {
		_, err := ledger.NewPaperSwitch(ctx, s.DB, n, nodeBots, selected)
		return err
	})
	exec(t, s, "UPDATE ledger_account SET cash=cash+1")
	enable("node", selected)
	move("node", "go")
	at := recordBar(t, s, 0, 105, 99, domain.Decision{Action: "close", PositionID: 2}, ledger.DecisionSuccessful)
	refuse("stopped", func() error { return open(selected) })
	refuse("stopped", func() error { return open(sibling) })
	refuse("stopped", func() error { return apply(sibling, at) })
	nodeBots[selected] = map[string]any{"enabled": true}
	refuse("writer", func() error { return apply(selected, at) })
	enable("go", selected)
	must(t, apply(selected, at))
	must(t, apply(selected, recordBar(t, s, 1, 105, 99, bookingOpen, ledger.DecisionSuccessful)))
	must(t, apply(selected, recordBar(t, s, 2, 105, 99, bookingOpen, ledger.DecisionSuccessful)))
	must(t, apply(selected, recordBar(t, s, 3, 105, 99, domain.Decision{Action: "close", PositionID: 4}, ledger.DecisionSuccessful)))
	if count(t, s, "SELECT count(*) FROM ledger_trades WHERE realized=5") != 1 {
		t.Fatal("expected one profitable Go close")
	}
	enable("", "")
	exec(t, s, "UPDATE ledger_trades SET realized=6 WHERE position_id=2")
	refuse("trades", func() error { return h.Transfer(ctx, "node", bookingStart) })
	exec(t, s, "UPDATE ledger_trades SET realized=5 WHERE position_id=2")
	exec(t, node, "UPDATE positions SET stale=1 WHERE id=2")
	refuse("stale", func() error { return h.Transfer(ctx, "node", bookingStart) })
	exec(t, node, "UPDATE positions SET stale=0 WHERE id=2")
	enable("go", selected)
	move("go", "node")
	if count(t, node, "SELECT count(*) FROM bot_trades WHERE realized=5 AND position_id=2") != 1 ||
		count(t, node, "SELECT count(*) FROM bot_trades WHERE realized=0 AND position_id=4") != 1 ||
		count(t, node, "SELECT count(*) FROM positions WHERE id=1 AND granularity='M15' AND last_mark=100") != 1 ||
		count(t, node, "SELECT count(*) FROM positions WHERE id=3 AND granularity='M5' AND last_mark=105") != 1 ||
		count(t, node, "SELECT count(*) FROM portfolio WHERE cash=9893 AND halted=0") != 1 ||
		count(t, node, "SELECT value FROM bot_state WHERE key='peak_equity'") != 10005 {
		t.Fatal("rollback lost the trade, positions or shared account")
	}
	next := recordBar(t, s, 4, 105, 99, bookingOpen, ledger.DecisionSuccessful)
	refuse("stopped", func() error { return apply(selected, next) })
	refuse("stopped", func() error { return apply(sibling, next) })
	refuse("stopped", func() error { return open(sibling) })
	must(t, open(selected))
	if count(t, node, "SELECT max(id) FROM positions") != 5 {
		t.Fatal("Node reused the last closed Go position ID")
	}
	enable("", "")
	// Only the import may drop the pair of an open position.
	_, _, err = settings.Write(ctx, s.DB, settings.FromImport, map[string]any{"watchers": sibling}, nil)
	must(t, err)
	refuse("watcher list: "+selected, func() error { return h.Transfer(ctx, "go", bookingStart) })
	_, _, err = settings.Write(ctx, s.DB, settings.FromImport, map[string]any{"watchers": selected}, nil)
	must(t, err)
	must(t, h.Transfer(ctx, "go", bookingStart))
	refuse("stopped", func() error { return open(selected) })
	refuse("stopped", func() error { return apply(sibling, next) })
	must(t, h.Run(ctx, "go", selected, func() error { return nil }))
	if count(t, s, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 3 ||
		count(t, s, "SELECT cash FROM ledger_account") != 9883 {
		t.Fatal("second switch duplicated a position or its margin")
	}
}
