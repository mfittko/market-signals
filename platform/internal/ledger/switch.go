package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// PaperSwitch is a single-threaded rehearsal on isolated copies with explicit
// bot.bots maps. Only Run may advance the expected book. Discard both copies
// after interruption: the evidence is deliberately local to this rehearsal.
type PaperSwitch struct {
	goDB, nodeDB *sql.DB
	nodeBots     map[string]any
	pair         string
	base, latest paperBook
}

var ErrWriterStopped = errors.New("paper writer stopped")

func NewPaperSwitch(ctx context.Context, goDB, nodeDB *sql.DB, nodeBots map[string]any, pair string) (*PaperSwitch, error) {
	if nodeBots[pair] == nil || settings.NormPair(pair) != pair {
		return nil, invalid("need a canonical selected combo")
	}
	if err := settings.Check(settings.FromImport, "bot", map[string]any{"bots": nodeBots}); err != nil {
		return nil, invalid("invalid Node combo settings: " + err.Error())
	}
	h := &PaperSwitch{goDB: goDB, nodeDB: nodeDB, nodeBots: nodeBots, pair: pair}
	var err error
	h.base, err = readPaper(ctx, goDB, false)
	if err != nil {
		return nil, err
	}
	h.latest = h.base
	if err := h.base.check(ctx, nodeDB, true); err != nil {
		return nil, err
	}
	return h, nil
}

// A transfer allows no writer. A cycle allows only the selected owner.
func (h *PaperSwitch) writers(ctx context.Context, running string) (settings.Snapshot, string, error) {
	s, err := settings.Load(ctx, h.goDB)
	if err != nil {
		return s, "", err
	}
	owner := "node"
	if v := s.Values[settings.JobOwnerKey("bot")]; v != nil {
		owner, _ = v.(string)
	}
	bot, _ := s.Values["bot"].(map[string]any)
	bots, _ := bot["bots"].(map[string]any)
	if owner != "node" && owner != "go" || running != "" && running != owner {
		return s, "", ErrWriterStopped
	}
	for _, stack := range []string{"node", "go"} {
		entries := h.nodeBots
		if stack == "go" {
			entries = bots
		}
		selected, ok := entries[h.pair].(map[string]any)
		if !ok || selected == nil {
			return s, "", invalid("need explicit combo settings on both copies")
		}
		if stack == running && selected["enabled"] != true {
			return s, "", ErrWriterStopped
		}
		for _, pair := range slices.Sorted(maps.Keys(entries)) {
			if settings.NormPair(pair) != pair {
				return s, "", invalid("noncanonical combo " + pair)
			}
			entry, ok := entries[pair].(map[string]any)
			if !ok || entry["enabled"] == true && (stack != running || pair != h.pair) {
				return s, "", fmt.Errorf("stop %s writer %s", stack, pair)
			}
		}
	}
	return s, owner, nil
}

// Run gates the real paper operation supplied by the isolated driver.
func (h *PaperSwitch) Run(ctx context.Context, stack, pair string, apply func() error) error {
	if stack == "" || pair != h.pair {
		return ErrWriterStopped
	}
	_, _, err := h.writers(ctx, stack)
	if err != nil {
		return err
	}
	src := h.goDB
	if stack == "node" {
		src = h.nodeDB
	}
	if err := h.latest.check(ctx, src, stack == "node"); err != nil {
		return err
	}
	if err := apply(); err != nil {
		return err
	}
	next, err := readPaper(ctx, src, stack == "node")
	if err != nil {
		return err
	}
	if stack == "node" {
		if err := h.checkFreshness(next); err != nil {
			return err
		}
	}
	h.latest = next
	return nil
}

// Check each operation before replacing the last trusted Node snapshot.
func (h *PaperSwitch) checkFreshness(next paperBook) error {
	prior := h.latest.selectedPositions(h.pair)
	for _, row := range next.positions {
		old := prior[row[0].(int64)]
		if old == nil || old[12] == row[12] && old[13] == row[13] {
			continue
		}
		stamp, _ := row[13].(string)
		last, ok := old[13].(string)
		if !ok || stamp <= last {
			return invalid("cannot transfer stale Node marks")
		}
	}
	for i, trade := range next.trades {
		if i < len(h.latest.trades) {
			continue
		}
		id, _ := trade[9].(int64)
		stamp, _ := trade[11].(string)
		old := prior[id]
		if old == nil {
			continue
		}
		last, ok := old[13].(string)
		if !ok || stamp < last {
			return invalid("stale Node close")
		}
		// markToMarket deletes the marked position on an automatic close.
		switch trade[13] {
		case "margin", "stop", "target", "halt":
			if stamp == last && trade[10] != old[12] {
				return invalid("cannot transfer stale Node marks")
			}
		}
	}
	return nil
}

// Transfer requires both stacks stopped. The inactive copy must still match
// the common baseline, the outgoing one the last successful operation.
func (h *PaperSwitch) Transfer(ctx context.Context, to string, at time.Time) error {
	s, owner, err := h.writers(ctx, "")
	if err != nil {
		return err
	}
	if to != "node" && to != "go" || at.IsZero() {
		return invalid("need destination and transfer time")
	}
	if to == "go" {
		bot := s.Values["bot"].(map[string]any)
		bot["bots"].(map[string]any)[h.pair].(map[string]any)["enabled"] = true
		if err := s.CheckBotPairs(); err != nil {
			return err
		}
	}
	src, dst := h.nodeDB, h.goDB
	if owner == "go" {
		src, dst = dst, src
	}
	if err := h.latest.check(ctx, src, owner == "node"); err != nil {
		return err
	}
	if owner == to {
		if err := h.latest.check(ctx, dst, owner != "node"); err != nil {
			return err
		}
	} else {
		err := db.Write(ctx, dst, func(tx *sql.Tx) error {
			if err := h.base.check(ctx, tx, to == "node"); err != nil {
				return err
			}
			if to == "go" {
				if err := h.importDelta(ctx, tx, at); err != nil {
					return err
				}
			} else if err := h.restoreNode(ctx, tx); err != nil {
				return err
			}
			return h.latest.check(ctx, tx, to == "node")
		})
		if err != nil {
			return err
		}
	}
	h.base = h.latest
	updated, _, err := settings.Write(ctx, h.goDB, settings.FromOperator, map[string]any{settings.JobOwnerKey("bot"): to}, &s.Revision)
	if err != nil {
		return err
	}
	if to == "node" {
		selected := maps.Clone(h.nodeBots[h.pair].(map[string]any))
		selected["enabled"] = true
		h.nodeBots[h.pair] = selected
		return nil
	}
	_, _, err = settings.Write(ctx, h.goDB, settings.FromAPI, map[string]any{"bot": s.Values["bot"]}, &updated.Revision)
	return err
}

func (h *PaperSwitch) importDelta(ctx context.Context, tx *sql.Tx, at time.Time) error {
	var path string
	if err := h.nodeDB.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		return err
	}
	_, rows, err := readNodeBook(path)
	if err != nil {
		return err
	}
	// Go-origin positions have no Node import key. Both copies agreed on their IDs.
	inst, gran, _ := strings.Cut(h.pair, "|")
	existing := h.base.selectedPositions(h.pair)
	// Trades append in ID order. Replay against the agreed position so Go
	// calculates realized profit and releases margin before funding new entries.
	for i, trade := range h.latest.trades {
		if i < len(h.base.trades) || trade[1] != inst || trade[2] != gran {
			continue
		}
		id, _ := trade[9].(int64)
		if existing[id] == nil {
			return invalid("cannot recover original stop for a Node position opened and closed between transfers")
		}
		price, _ := trade[10].(float64)
		stamp, _ := trade[11].(string)
		reason, _ := trade[13].(string)
		closed, err := legacy.ParseTime(stamp)
		if err != nil || !positive(price) || strings.TrimSpace(reason) == "" {
			return invalid("invalid Node close")
		}
		p, err := load(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := settleClose(ctx, tx, fmt.Sprintf("node-import:close:%d", id), p, price, reason, closed, true); err != nil {
			return err
		}
	}
	for _, n := range rows {
		if n.instrument+"|"+n.granularity.String != h.pair {
			continue
		}
		if why := n.refusal(); why != "" {
			return invalid(why)
		}
		if prior := existing[n.id]; prior != nil {
			stamp := db.TS(n.markAt)
			if prior[12] == n.lastMark && prior[13] == stamp {
				continue
			}
			if _, err := tx.ExecContext(ctx, "UPDATE ledger_positions SET last_mark=?,last_mark_at=? WHERE id=?", n.lastMark, stamp, n.id); err != nil {
				return err
			}
			continue
		}
		if _, _, err := importPosition(ctx, tx, n, true, h.base.halted, at); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE ledger_account SET peak_equity=?, halted=? WHERE id=1", h.latest.peak, h.latest.halted)
	return err
}

const positionFields = "id,instrument,granularity,side,notional,units,entry_price,entry_time,leverage,margin,stop,target,last_mark,last_mark_at"
const tradeFields = "id,instrument,granularity,side,notional,units,entry_price,entry_time,leverage,position_id,close_price,close_time,realized,close_reason"

func (h *PaperSwitch) restoreNode(ctx context.Context, tx *sql.Tx) error {
	inst, gran, _ := strings.Cut(h.pair, "|")
	if _, err := tx.ExecContext(ctx, "DELETE FROM positions WHERE instrument=? AND granularity=?", inst, gran); err != nil {
		return err
	}
	for _, row := range h.latest.positions {
		if row[1] == inst && row[2] == gran {
			if _, err := tx.ExecContext(ctx, "INSERT INTO positions ("+positionFields+") VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)", row...); err != nil {
				return err
			}
		}
	}
	for _, row := range h.latest.trades {
		if row[1] == inst && row[2] == gran {
			if _, err := tx.ExecContext(ctx, "INSERT INTO bot_trades ("+tradeFields+") VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING", row...); err != nil {
				return err
			}
		}
	}
	// A Go position closed before rollback only reaches Node through bot_trades.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sqlite_sequence(name,seq) SELECT 'positions',0
			WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name='positions');
		UPDATE sqlite_sequence SET seq=max(seq,coalesce((SELECT max(position_id) FROM bot_trades),0))
			WHERE name='positions'`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE portfolio SET cash=?, halted=? WHERE id=1", h.latest.cash, h.latest.halted); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE bot_state SET value=? WHERE key='peak_equity'", h.latest.peak)
	return err
}

type paperBook struct {
	start, cash, peak float64
	halted            bool
	positions, trades [][]any
}

func (b paperBook) selectedPositions(pair string) map[int64][]any {
	inst, gran, _ := strings.Cut(pair, "|")
	positions := make(map[int64][]any)
	for _, row := range b.positions {
		if row[1] == inst && row[2] == gran {
			positions[row[0].(int64)] = row
		}
	}
	return positions
}

type bookReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readPaper(ctx context.Context, q bookReader, node bool) (paperBook, error) {
	var b paperBook
	account := "SELECT starting_balance,cash,peak_equity,halted FROM ledger_account WHERE id=1"
	positions, trades := "ledger_positions WHERE closed_at IS NULL", "ledger_trades"
	if node {
		var stale bool
		if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM positions WHERE stale<>0)").Scan(&stale); err != nil {
			return b, err
		}
		if stale {
			return b, invalid("cannot transfer stale Node marks")
		}
		account = "SELECT starting_balance,cash,(SELECT value FROM bot_state WHERE key='peak_equity'),halted FROM portfolio WHERE id=1"
		positions, trades = "positions", "bot_trades"
	}
	if err := q.QueryRowContext(ctx, account).Scan(&b.start, &b.cash, &b.peak, &b.halted); err != nil {
		return b, err
	}
	for _, table := range []struct {
		fields, from string
		result       *[][]any
	}{
		{positionFields, positions, &b.positions},
		{tradeFields, trades, &b.trades},
	} {
		rows, err := q.QueryContext(ctx, "SELECT "+table.fields+" FROM "+table.from+" ORDER BY id")
		if err != nil {
			return b, err
		}
		defer rows.Close()
		names := strings.Split(table.fields, ",")
		for rows.Next() {
			values := make([]any, len(names))
			args := make([]any, len(values))
			for j := range values {
				args[j] = &values[j]
			}
			if err := rows.Scan(args...); err != nil {
				return b, err
			}
			// Node stores ISO strings, the Go driver returns time.Time.
			for j, name := range names {
				if name != "entry_time" && name != "last_mark_at" && name != "close_time" {
					continue
				}
				switch x := values[j].(type) {
				case time.Time:
					values[j] = db.TS(x)
				case string:
					at, err := legacy.ParseTime(x)
					if err != nil {
						return b, err
					}
					values[j] = db.TS(at)
				}
			}
			*table.result = append(*table.result, values)
		}
		if err := rows.Err(); err != nil {
			return b, err
		}
	}
	return b, nil
}

func (b paperBook) check(ctx context.Context, q bookReader, node bool) error {
	got, err := readPaper(ctx, q, node)
	if err != nil {
		return err
	}
	for _, field := range []struct {
		name      string
		want, got any
	}{
		{"starting balance", b.start, got.start}, {"cash", b.cash, got.cash},
		{"peak", b.peak, got.peak}, {"halt", b.halted, got.halted},
		{"positions", b.positions, got.positions}, {"trades", b.trades, got.trades},
	} {
		if !reflect.DeepEqual(field.want, field.got) {
			return fmt.Errorf("%s differ: expected %v, got %v", field.name, field.want, field.got)
		}
	}
	return nil
}
