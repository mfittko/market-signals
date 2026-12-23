// Package legacy imports the history of the SQLite engine into the platform store.
//
// The importer reads a private copy of the source file, writes everything in one
// transaction and proves a list of invariants before it commits. A dry run
// executes the same code and rolls back. Every table uses natural or source keys
// with ON CONFLICT DO NOTHING, so a re-run only adds what is new.
package legacy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mfittko/market-signals/platform/internal/db"
)

type Options struct {
	SQLitePath   string // legacy candles.db (holds every table)
	SettingsPath string // legacy settings.json; only the bot map is read
	SymbolsPath  string // config/candle-symbols.json
	DryRun       bool
	NewsOnly     bool // run only the news steps and their checks
	Log          *slog.Logger
}

type TableReport struct {
	Source      int `json:"source"`
	Inserted    int `json:"inserted"`
	Destination int `json:"destination"`
}

type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// Difference names one row behind a failed content check.
type Difference struct {
	Key   string `json:"key"`
	State string `json:"state"` // missing, different, unexpected or unreadable
}

type Report struct {
	DryRun           bool                    `json:"dryRun"`
	Committed        bool                    `json:"committed"`
	Tables           map[string]TableReport  `json:"tables"`
	Instruments      []string                `json:"instruments"`
	Agents           []string                `json:"agents"`
	Invariants       []Check                 `json:"invariants"`
	Differences      map[string][]Difference `json:"differences,omitempty"` // never stored
	DifferenceCounts map[string]int          `json:"differenceCounts,omitempty"`
	Notes            []string                `json:"notes"`
}

// stored returns the report for import_runs: counts without row keys.
func (r Report) stored() Report {
	r.Differences = nil
	r.Invariants = slices.Clone(r.Invariants)
	for i, c := range r.Invariants {
		// The checks print their name lists last, as " [a b]".
		r.Invariants[i].Detail, _, _ = strings.Cut(c.Detail, " [")
	}
	return r
}

func (r *Report) OK() bool {
	for _, c := range r.Invariants {
		if !c.OK {
			return false
		}
	}
	return true
}

func (r *Report) check(name string, ok bool, format string, a ...any) {
	r.Invariants = append(r.Invariants, Check{Name: name, OK: ok, Detail: fmt.Sprintf(format, a...)})
}

func Run(ctx context.Context, d *sql.DB, o Options) (*Report, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	src, cleanup, err := OpenCopy(o.SQLitePath)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	rep := &Report{DryRun: o.DryRun, Tables: map[string]TableReport{}}
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		// Hold the write lock from the trigger check through the audit insert.
		// A savepoint lets a dry run keep only the report.
		var hasTrigger bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM main.sqlite_schema WHERE type='trigger' AND tbl_name='import_runs' COLLATE NOCASE
			UNION ALL SELECT 1 FROM temp.sqlite_schema WHERE type='trigger' AND tbl_name='import_runs' COLLATE NOCASE
		)`).Scan(&hasTrigger); err != nil {
			return err
		}
		if hasTrigger {
			return errors.New("refusing import: import_runs has triggers")
		}
		if _, err := tx.ExecContext(ctx, "SAVEPOINT staged_import"); err != nil {
			return err
		}
		im := importer{ctx: ctx, tx: tx, src: src, rep: rep, log: o.Log}
		if err := im.run(o); err != nil {
			return withoutValue(err)
		}
		b, err := json.Marshal(rep.stored())
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO main.import_runs (source, dry_run, report) VALUES ($1,$2,$3)`, filepath.Base(o.SQLitePath), o.DryRun, string(b))
		return err
	})
	if err != nil {
		return nil, err
	}
	return rep, nil
}

// withoutValue cuts the row value that a time or column conversion error quotes. It can be a prompt or a headline.
func withoutValue(err error) error {
	for _, mark := range []string{"unrecognised time", "converting driver.Value"} {
		if before, _, found := strings.Cut(err.Error(), mark); found {
			return errors.New(before + mark)
		}
	}
	return err
}

// run stages the import and rolls back its rows on a dry run or failed invariant.
func (im *importer) run(o Options) error {
	rep := im.rep
	// Triggers on any imported table can affect the provider state.
	im.beforeProviders, _, im.providerErr = readProviders(im.tx.QueryContext(im.ctx, providerQuery))
	if im.providerErr == nil {
		im.srcProviders, im.providerDigest, im.providerErr = readProviders(im.src.QueryContext(im.ctx, providerQuery))
	}
	if o.DryRun {
		if err := im.checkColumns(o.NewsOnly); err != nil {
			return err
		}
		im.active = make(map[string]bool)
		im.promptsBefore = make(map[promptKey]bool)
		im.seenBefore = make(map[[3]string]string)
		im.source = make(map[string]*summary)
		for name, columns := range projections {
			if o.NewsOnly && name != "news" && name != "news_provider_observations" {
				continue
			}
			im.source[name] = &summary{columns: strings.Split(columns, ","), key: rowKeys[name]}
			if name != "portfolio_account" {
				before, err := im.readSummary(name, true)
				if err != nil {
					return err
				}
				im.source[name].before = before.rows
			}
		}
	}
	type step struct {
		name string
		fn   func() error
	}
	news := []step{
		{"news", im.news},
		{"news_provider_observations", im.newsObservations},
		{"news_provider_state", im.newsState},
	}
	steps := []step{
		{"candles", im.candles},
		{"signals", im.signals},
		{"signal_snapshots", im.signalSnapshots},
		{"strategies", im.strategies},
		{"trades", im.trades},
		{"bot_journal", im.journal},
		{"portfolio_account", im.portfolio},
		{"chat", im.chat},
		{"standing_rules", im.rules},
		{"prompt_versions", im.prompts},
		{"predictions", im.predictions},
		{"rechecks", im.rechecks},
	}
	if o.NewsOnly {
		steps = news
	} else {
		steps = append(steps, news...)
	}
	for _, s := range steps {
		start := time.Now()
		if err := s.fn(); err != nil {
			return fmt.Errorf("import %s: %w", s.name, err)
		}
		o.Log.Info("imported", "step", s.name, "took", time.Since(start).Round(time.Millisecond))
	}
	if !o.NewsOnly {
		if err := im.instrumentsAndAgents(o); err != nil {
			return fmt.Errorf("instruments and agents: %w", err)
		}
	}
	if err := im.finishProviders(); err != nil {
		return fmt.Errorf("provider state: %w", err)
	}
	if err := im.invariants(o); err != nil {
		return fmt.Errorf("invariants: %w", err)
	}
	if o.DryRun || !rep.OK() {
		if !o.DryRun {
			rep.Notes = append(rep.Notes, "an invariant failed: nothing was committed")
		}
		_, err := im.tx.ExecContext(im.ctx, "ROLLBACK TO staged_import")
		return err
	}
	rep.Committed = true
	return nil
}

type importer struct {
	ctx                           context.Context
	tx                            *sql.Tx
	src                           *sql.DB
	rep                           *Report
	log                           *slog.Logger
	source                        map[string]*summary
	beforeProviders, srcProviders providerRows
	providerDigest                string
	providerErr                   error
	providerChanges               int
	active                        map[string]bool
	promptsBefore                 map[promptKey]bool
	seenBefore                    map[[3]string]string
}

// OpenCopy takes a consistent snapshot of the live database with VACUUM INTO on a
// read-only connection, the same guarantee as the online backup, and opens the copy.
// The engine may keep writing meanwhile; the copy holds one committed state.
func OpenCopy(path string) (*sql.DB, func(), error) {
	if _, err := os.Stat(path); err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "ms-import-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	copyPath := filepath.Join(dir, "src.db")
	live, err := sql.Open("sqlite", "file:"+db.EscapePath(path)+"?mode=ro&_pragma=busy_timeout(10000)")
	if err == nil {
		_, err = live.Exec(`VACUUM INTO ?`, copyPath)
		live.Close()
	}
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("snapshot %s: %w", path, err)
	}
	db, err := sql.Open("sqlite", "file:"+db.EscapePath(copyPath)+"?mode=ro")
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return db, func() { db.Close(); cleanup() }, nil
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05", "2006-01-02T15:04:05Z"}

// ParseTime reads the time formats the SQLite engine writes and returns UTC.
func ParseTime(s string) (time.Time, error) {
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognised time %q", s)
}

func nullJSON(s sql.NullString) any {
	if !s.Valid || strings.TrimSpace(s.String) == "" {
		return nil
	}
	if !json.Valid([]byte(s.String)) { // keep unparseable text instead of failing the import
		b, _ := json.Marshal(s.String)
		return string(b)
	}
	return s.String
}

func (im *importer) count(table string) (int, error) {
	var n int
	err := im.tx.QueryRowContext(im.ctx, `SELECT count(*) FROM `+table).Scan(&n)
	return n, err
}

func (im *importer) srcCount(q string) (int, error) {
	var n int
	err := im.src.QueryRowContext(im.ctx, q).Scan(&n)
	return n, err
}

// Destination counts are read after the last write, alongside the invariants.
func (im *importer) finish(name, srcQuery string, inserted int) error {
	s, err := im.srcCount(srcQuery)
	if err != nil {
		return err
	}
	im.rep.Tables[name] = TableReport{Source: s, Inserted: inserted}
	return nil
}

func (im *importer) candles() error {
	stmt, err := im.tx.PrepareContext(im.ctx, `INSERT INTO candles (instrument, granularity, time, open, high, low, close, volume)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	rows, err := im.src.QueryContext(im.ctx, `SELECT instrument, granularity, time, open, high, low, close, volume FROM candles`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var bad, inserted int
	for rows.Next() {
		var inst, gran, ts string
		var o, h, l, c float64
		var v sql.NullFloat64
		if err := rows.Scan(&inst, &gran, &ts, &o, &h, &l, &c, &v); err != nil {
			return err
		}
		t, err := ParseTime(ts)
		if err != nil {
			bad++
			if im.rep.DryRun {
				src := im.source["candles"]
				src.skipped = append(src.skipped, strings.Join([]string{inst, gran, unreadable(ts)}, "|"))
			}
			continue
		}
		args := []any{inst, gran, db.TS(t), o, h, l, c, nf(v)}
		im.record("candles", args)
		res, err := stmt.ExecContext(im.ctx, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		inserted += int(n)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if bad > 0 {
		im.rep.Notes = append(im.rep.Notes, fmt.Sprintf("candles: %d rows skipped for an unreadable time", bad))
	}
	return im.finish("candles", `SELECT count(*) FROM candles`, inserted)
}

func (im *importer) signals() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT instrument, granularity, time, kind, signal, price, win_rate, verdict, reason, COALESCE(notified,0) FROM signals`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var inst, gran, ts, kind, sig string
		var price, win sql.NullFloat64
		var verdict, reason sql.NullString
		var notified int
		if err := rows.Scan(&inst, &gran, &ts, &kind, &sig, &price, &win, &verdict, &reason, &notified); err != nil {
			return err
		}
		t, err := ParseTime(ts)
		if err != nil {
			return fmt.Errorf("%s|%s|%s: %w", inst, gran, kind, err)
		}
		b.Queue(`INSERT INTO signals (instrument,granularity,time,kind,signal,price,win_rate,verdict,reason,notified)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`,
			inst, gran, db.TS(t), kind, sig, nf(price), nf(win), ns(verdict), ns(reason), notified != 0)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("signals", b)
	if err != nil {
		return err
	}
	return im.finish("signals", `SELECT count(*) FROM signals`, n)
}

func (im *importer) signalSnapshots() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT instrument, granularity, time, schema_version, snapshot, filter_verdict, filter_model, filter_prompt_hash, filter_prompt_version, context FROM signal_snapshots`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var inst, gran, ts string
		var ver int
		var snap string
		var fv, fm, fh, fpv, ctxt sql.NullString
		if err := rows.Scan(&inst, &gran, &ts, &ver, &snap, &fv, &fm, &fh, &fpv, &ctxt); err != nil {
			return err
		}
		t, err := ParseTime(ts)
		if err != nil {
			return fmt.Errorf("%s|%s: %w", inst, gran, err)
		}
		b.Queue(`INSERT INTO signal_snapshots (instrument,granularity,time,schema_version,snapshot,filter_verdict,filter_model,filter_prompt_hash,filter_prompt_version,context)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`,
			inst, gran, db.TS(t), ver, nullJSON(sql.NullString{String: snap, Valid: true}), ns(fv), ns(fm), ns(fh), ns(fpv), nullJSON(ctxt))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("signal_snapshots", b)
	if err != nil {
		return err
	}
	return im.finish("signal_snapshots", `SELECT count(*) FROM signal_snapshots`, n)
}

// EngineStrategy is one row of the engine's strategies table. ID is the engine row id.
type EngineStrategy struct {
	ID                                         int64
	Name, Prompt, CreatedBy                    string
	Version                                    int
	CreatedAt                                  time.Time
	Active, Archived, Dedicated                bool
	Spec, Instruments, Instrument, Granularity any // nil when unset
}

// StrategyInsert stores one EngineStrategy (Args order) with its engine id and skips a stored (name, version).
const StrategyInsert = `INSERT INTO strategies (engine_id,name,version,prompt,spec,instruments,created_by,created_at,active,archived,instrument,granularity,dedicated)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT DO NOTHING`

func (s EngineStrategy) Args() []any {
	return []any{s.ID, s.Name, s.Version, s.Prompt, s.Spec, s.Instruments, s.CreatedBy, db.TS(s.CreatedAt), s.Active, s.Archived, s.Instrument, s.Granularity, s.Dedicated}
}

// ReadStrategies reads every engine strategy from a snapshot of the SQLite file at path.
func ReadStrategies(ctx context.Context, path string) ([]EngineStrategy, error) {
	src, cleanup, err := OpenCopy(path)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	return readStrategies(ctx, src)
}

func readStrategies(ctx context.Context, src *sql.DB) ([]EngineStrategy, error) {
	rows, err := src.QueryContext(ctx, `SELECT id, name, version, prompt, spec, instruments, created_by, created_at, active, archived, instrument, granularity, dedicated FROM strategies ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EngineStrategy
	for rows.Next() {
		var s EngineStrategy
		var created string
		var active, archived, dedicated int
		var spec, insts, inst, gran sql.NullString
		if err := rows.Scan(&s.ID, &s.Name, &s.Version, &s.Prompt, &spec, &insts, &s.CreatedBy, &created, &active, &archived, &inst, &gran, &dedicated); err != nil {
			return nil, err
		}
		if s.CreatedAt, err = ParseTime(created); err != nil {
			return nil, fmt.Errorf("strategy:%d: %w", s.ID, err)
		}
		s.Active, s.Archived, s.Dedicated = active != 0, archived != 0, dedicated != 0
		s.Spec, s.Instruments, s.Instrument, s.Granularity = nullJSON(spec), ns(insts), ns(inst), ns(gran)
		out = append(out, s)
	}
	return out, rows.Err()
}

func (im *importer) strategies() error {
	rows, err := readStrategies(im.ctx, im.src)
	if err != nil {
		return err
	}
	b := &batch{}
	for _, s := range rows {
		b.Queue(StrategyInsert, s.Args()...)
	}
	n, err := im.send("strategies", b)
	if err != nil {
		return err
	}
	return im.finish("strategies", `SELECT count(*) FROM strategies`, n)
}

// trades also links each trade to the strategy version recorded when its
// position opened (the journal's open entry carries a strategyVersion hash)
// and to the strategy name (the bot's decision entry carries strategyName and
// the id of the position it opened). The grill finds trades by that name.
func (im *importer) trades() error {
	hashes := map[int64]string{}
	jr, err := im.src.QueryContext(im.ctx, `SELECT position_id, context FROM bot_journal WHERE action='open' AND position_id IS NOT NULL`)
	if err != nil {
		return err
	}
	for jr.Next() {
		var pid int64
		var c sql.NullString
		if err := jr.Scan(&pid, &c); err != nil {
			jr.Close()
			return err
		}
		var v struct {
			StrategyVersion string `json:"strategyVersion"`
		}
		if c.Valid && json.Unmarshal([]byte(c.String), &v) == nil && v.StrategyVersion != "" {
			hashes[pid] = v.StrategyVersion
		}
	}
	jr.Close()
	if err := jr.Err(); err != nil {
		return err
	}

	names := map[int64]string{}
	dr, err := im.src.QueryContext(im.ctx, `SELECT context FROM bot_journal WHERE action='decision' AND context IS NOT NULL`)
	if err != nil {
		return err
	}
	for dr.Next() {
		var c string
		if err := dr.Scan(&c); err != nil {
			dr.Close()
			return err
		}
		var v struct {
			StrategyName string `json:"strategyName"`
			Executed     struct {
				Opened int64 `json:"opened"`
			} `json:"executed"`
		}
		if json.Unmarshal([]byte(c), &v) == nil && v.StrategyName != "" && v.Executed.Opened != 0 {
			names[v.Executed.Opened] = v.StrategyName
		}
	}
	dr.Close()
	if err := dr.Err(); err != nil {
		return err
	}

	rows, err := im.src.QueryContext(im.ctx, `SELECT id, position_id, instrument, granularity, side, notional, units, entry_price, entry_time, close_price, close_time, leverage, realized, close_reason FROM bot_trades`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var id, pid int64
		var inst, side, et, ct, reason string
		var gran sql.NullString
		var notional, units, ep, cp, lev, realized float64
		if err := rows.Scan(&id, &pid, &inst, &gran, &side, &notional, &units, &ep, &et, &cp, &ct, &lev, &realized, &reason); err != nil {
			return err
		}
		entry, err := ParseTime(et)
		if err != nil {
			return fmt.Errorf("trade:%d: %w", id, err)
		}
		closed, err := ParseTime(ct)
		if err != nil {
			return fmt.Errorf("trade:%d: %w", id, err)
		}
		var h any
		if v, ok := hashes[pid]; ok {
			h = v
		}
		var sn any
		if v, ok := names[pid]; ok {
			sn = v
		}
		b.Queue(`INSERT INTO trades (source_key,position_id,instrument,granularity,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason,strategy_hash,strategy_name)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16) ON CONFLICT DO NOTHING`,
			fmt.Sprintf("trade:%d", id), pid, inst, ns(gran), side, notional, units, ep, db.TS(entry), cp, db.TS(closed), lev, realized, reason, h, sn)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("trades", b)
	if err != nil {
		return err
	}
	return im.finish("trades", `SELECT count(*) FROM bot_trades`, n)
}

func (im *importer) journal() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT id, at, action, position_id, reason, context FROM bot_journal`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var id int64
		var at, action string
		var pid sql.NullInt64
		var reason, c sql.NullString
		if err := rows.Scan(&id, &at, &action, &pid, &reason, &c); err != nil {
			return err
		}
		t, err := ParseTime(at)
		if err != nil {
			return fmt.Errorf("journal:%d: %w", id, err)
		}
		var p any
		if pid.Valid {
			p = pid.Int64
		}
		b.Queue(`INSERT INTO bot_journal (source_key,at,action,position_id,reason,context) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			fmt.Sprintf("journal:%d", id), db.TS(t), action, p, ns(reason), nullJSON(c))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("bot_journal", b)
	if err != nil {
		return err
	}
	return im.finish("bot_journal", `SELECT count(*) FROM bot_journal`, n)
}

func (im *importer) portfolio() error {
	var start, cash float64
	var halted int
	var created string
	if err := im.src.QueryRowContext(im.ctx, `SELECT starting_balance, cash, halted, created_at FROM portfolio WHERE id=1`).Scan(&start, &cash, &halted, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			im.rep.Notes = append(im.rep.Notes, "no portfolio row in the source")
			return nil
		}
		return err
	}
	t, err := ParseTime(created)
	if err != nil {
		return err
	}
	var peak sql.NullFloat64
	// The engine creates bot_state on first use. A malformed value is not a missing peak.
	hasState, err := im.srcCount(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='bot_state' COLLATE NOCASE`)
	if err != nil {
		return err
	}
	if hasState > 0 {
		err = im.src.QueryRowContext(im.ctx, `SELECT value FROM bot_state WHERE key='peak_equity'`).Scan(&peak)
		if (err != nil && !errors.Is(err, sql.ErrNoRows)) || math.IsNaN(peak.Float64) || math.IsInf(peak.Float64, 0) {
			return errors.New("invalid or unreadable peak_equity")
		}
	}
	args := []any{start, cash, halted != 0, nf(peak), db.TS(t)}
	im.record("portfolio_account", args)
	res, err := im.tx.ExecContext(im.ctx, `INSERT INTO portfolio_account (id,starting_balance,cash,halted,peak_equity,created_at) VALUES (1,$1,$2,$3,$4,$5)
		ON CONFLICT (id) DO UPDATE SET cash=EXCLUDED.cash, halted=EXCLUDED.halted, peak_equity=EXCLUDED.peak_equity
		WHERE (portfolio_account.cash, portfolio_account.halted, portfolio_account.peak_equity) IS DISTINCT FROM (EXCLUDED.cash, EXCLUDED.halted, EXCLUDED.peak_equity)`,
		args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	return im.finish("portfolio_account", `SELECT count(*) FROM portfolio`, int(n))
}

func (im *importer) chat() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT id, title, instrument, granularity, created_at FROM chat_threads`)
	if err != nil {
		return err
	}
	b := &batch{}
	for rows.Next() {
		var id int64
		var title, created string
		var inst, gran sql.NullString
		if err := rows.Scan(&id, &title, &inst, &gran, &created); err != nil {
			rows.Close()
			return err
		}
		t, err := ParseTime(created)
		if err != nil {
			rows.Close()
			return fmt.Errorf("thread:%d: %w", id, err)
		}
		b.Queue(`INSERT INTO chat_threads (source_key,title,instrument,granularity,created_at) VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			fmt.Sprintf("thread:%d", id), title, ns(inst), ns(gran), db.TS(t))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("chat_threads", b)
	if err != nil {
		return err
	}
	if err := im.finish("chat_threads", `SELECT count(*) FROM chat_threads`, n); err != nil {
		return err
	}

	// A retained destination thread must not resurrect source orphans.
	const messages = ` FROM chat_messages WHERE thread_id IN (SELECT id FROM chat_threads)`
	mrows, err := im.src.QueryContext(im.ctx, `SELECT id, thread_id, role, content, context, created_at`+messages)
	if err != nil {
		return err
	}
	defer mrows.Close()
	mb := &batch{}
	for mrows.Next() {
		var id, tid int64
		var role, content, created string
		var c sql.NullString
		if err := mrows.Scan(&id, &tid, &role, &content, &c, &created); err != nil {
			return err
		}
		t, err := ParseTime(created)
		if err != nil {
			return fmt.Errorf("message:%d: %w", id, err)
		}
		mb.Queue(`INSERT INTO chat_messages (source_key,thread_key,role,content,context,created_at)
			SELECT $1,$2,$3,$4,$5,$6 WHERE EXISTS (SELECT 1 FROM chat_threads WHERE source_key=$2) ON CONFLICT DO NOTHING`,
			fmt.Sprintf("message:%d", id), fmt.Sprintf("thread:%d", tid), role, content, nullJSON(c), db.TS(t))
	}
	if err := mrows.Err(); err != nil {
		return err
	}
	mn, err := im.send("chat_messages", mb)
	if err != nil {
		return err
	}
	return im.finish("chat_messages", `SELECT count(*)`+messages, mn)
}

func (im *importer) rules() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT id, content, weight, source, archived, created_at, updated_at FROM memories`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var id int64
		var content, source, created, updated string
		var weight, archived int
		if err := rows.Scan(&id, &content, &weight, &source, &archived, &created, &updated); err != nil {
			return err
		}
		ct, err := ParseTime(created)
		if err != nil {
			return fmt.Errorf("memory:%d: %w", id, err)
		}
		ut, err := ParseTime(updated)
		if err != nil {
			return fmt.Errorf("memory:%d: %w", id, err)
		}
		b.Queue(`INSERT INTO standing_rules (source_key,content,weight,source,archived,created_at,updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`,
			fmt.Sprintf("memory:%d", id), content, weight, source, archived != 0, db.TS(ct), db.TS(ut))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("standing_rules", b)
	if err != nil {
		return err
	}
	return im.finish("standing_rules", `SELECT count(*) FROM memories`, n)
}

func (im *importer) prompts() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT id, gate, version, prompt, created_by, created_at, active FROM gate_prompts`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var gate, prompt, by, created string
		var id int64
		var version, active int
		if err := rows.Scan(&id, &gate, &version, &prompt, &by, &created, &active); err != nil {
			return err
		}
		t, err := ParseTime(created)
		if err != nil {
			return fmt.Errorf("prompt:%d: %w", id, err)
		}
		// Bulk import only appends history. memories-import -prompts reconciles activation.
		b.Queue(`INSERT INTO prompt_versions (gate,version,prompt,created_by,created_at,active,engine_id)
			VALUES ($1,$2,$3,$4,$5,$6 AND NOT EXISTS(SELECT 1 FROM prompt_versions WHERE gate=$1 AND active=1),$7)
			ON CONFLICT(gate,version) DO NOTHING`, gate, version, prompt, by, db.TS(t), active != 0, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("prompt_versions", b)
	if err != nil {
		return err
	}
	return im.finish("prompt_versions", `SELECT count(*) FROM gate_prompts`, n)
}

// The provider local comes from a dropped spike. Most of its rows hold null probabilities, which the store refuses.
const importedPredictions = ` FROM predictions WHERE provider IS NOT 'local'`

func (im *importer) predictions() error {
	// Node creates the table on first use.
	has, err := im.srcCount(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='predictions'`)
	if err != nil {
		return err
	}
	if has == 0 {
		im.rep.Notes = append(im.rep.Notes, "predictions not compared: the source has no such table")
		return nil
	}
	local, err := im.srcCount(`SELECT count(*) FROM predictions WHERE provider IS 'local'`)
	if err != nil {
		return err
	}
	if local > 0 {
		im.rep.Notes = append(im.rep.Notes, fmt.Sprintf("predictions: %d rows of the provider local left out", local))
	}
	const fields = `instrument,granularity,candle_time,forming,price,horizon_bars,asked_at,provider,model,
		action,probabilities,confidence,quality,trend_confirmed,latency_ms,state`
	n, err := im.copyRows("predictions", `SELECT id,`+fields+importedPredictions+` ORDER BY id`,
		`INSERT INTO predictions (engine_id,`+fields+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(engine_id) DO NOTHING`)
	if err != nil {
		return err
	}
	return im.finish("predictions", `SELECT count(*)`+importedPredictions, n)
}

func (im *importer) rechecks() error {
	rows, err := im.src.QueryContext(im.ctx, `SELECT id, instrument, granularity, signal_time, at, verdict, reason, prompt_version FROM signal_rechecks`)
	if err != nil {
		return err
	}
	defer rows.Close()
	b := &batch{}
	for rows.Next() {
		var id int64
		var inst, gran, st, at, verdict string
		var reason, pv sql.NullString
		if err := rows.Scan(&id, &inst, &gran, &st, &at, &verdict, &reason, &pv); err != nil {
			return err
		}
		sig, err := ParseTime(st)
		if err != nil {
			return fmt.Errorf("recheck:%d: %w", id, err)
		}
		t, err := ParseTime(at)
		if err != nil {
			return fmt.Errorf("recheck:%d: %w", id, err)
		}
		b.Queue(`INSERT INTO rechecks (source_key,instrument,granularity,signal_time,at,verdict,reason,prompt_version) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`,
			fmt.Sprintf("recheck:%d", id), inst, gran, db.TS(sig), db.TS(t), verdict, ns(reason), ns(pv))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	n, err := im.send("rechecks", b)
	if err != nil {
		return err
	}
	return im.finish("rechecks", `SELECT count(*) FROM signal_rechecks`, n)
}

// news skips the Node poll markers: they throttle the Node poller only.
func (im *importer) news() error {
	const srcWhere = ` FROM news WHERE source <> 'poll-marker'`
	n, err := im.copyRows("news", `SELECT instrument, source, title, time, summary, url, tone, themes, escalation, fetched_at, provider`+srcWhere,
		`INSERT INTO news (instrument, source, title, time, summary, url, tone, themes, escalation, fetched_at, provider)
		VALUES (?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT (instrument, url) DO NOTHING`, 3, 9)
	if err != nil {
		return err
	}
	return im.finish("news", `SELECT count(*)`+srcWhere, n)
}

// newsObservations keeps the stored first_seen_at, so a re-import never moves a first sighting.
func (im *importer) newsObservations() error {
	n, err := im.copyRows("news_provider_observations", `SELECT instrument, provider, provider_item_id, canonical_url, normalized_title, publisher, source_uri, event_uri, published_at, first_seen_at, is_duplicate, sentiment FROM news_provider_observations`,
		`INSERT INTO news_provider_observations (instrument, provider, provider_item_id, canonical_url, normalized_title, publisher, source_uri, event_uri, published_at, first_seen_at, is_duplicate, sentiment)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, 8, 9)
	if err != nil {
		return err
	}
	return im.finish("news_provider_observations", `SELECT count(*) FROM news_provider_observations`, n)
}

type providerRow struct {
	Provider, Instrument            string
	Attempt, Success, Reason, Until sql.NullString
	Used                            int64
}

type providerRows map[[2]string]providerRow

var errProviderTime = errors.New("invalid provider timestamp")
var errProviderData = errors.New("invalid provider row")

const providerQuery = `SELECT provider, instrument, CAST(last_attempt_at AS TEXT), CAST(last_success_at AS TEXT),
	disabled_reason, CAST(disabled_until AS TEXT), requests_used,
	typeof(provider)='text' AND typeof(instrument)='text' AND typeof(requests_used)='integer'
	AND typeof(last_attempt_at) IN ('null','text') AND typeof(last_success_at) IN ('null','text')
	AND typeof(disabled_reason) IN ('null','text') AND typeof(disabled_until) IN ('null','text')
	FROM news_provider_state ORDER BY provider, instrument`

func readProviders(rows *sql.Rows, err error) (providerRows, string, error) {
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	state := providerRows{}
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	var first, last string
	for rows.Next() {
		var r providerRow
		var validTypes bool
		if err := rows.Scan(&r.Provider, &r.Instrument, &r.Attempt, &r.Success, &r.Reason, &r.Until, &r.Used, &validTypes); err != nil || !validTypes {
			// A conversion error can contain the raw requests_used value.
			return nil, "", errProviderData
		}
		for _, ts := range []*sql.NullString{&r.Attempt, &r.Success, &r.Until} {
			if !ts.Valid {
				continue
			}
			t, err := ParseTime(ts.String)
			if err != nil {
				return nil, "", errProviderTime
			}
			ts.String = db.TS(t)
			if first == "" || ts.String < first {
				first = ts.String
			}
			last = max(last, ts.String)
		}
		state[[2]string{r.Provider, r.Instrument}] = r
		if err := enc.Encode(r); err != nil {
			return nil, "", err
		}
	}
	return state, fmt.Sprintf("sha256=%x range=[%s,%s]", hash.Sum(nil), first, last), rows.Err()
}

// Project the upsert over the pre-import rows so that a stronger stored limit is distinguishable from drift.
func (im *importer) checkProviders(expected, src providerRows, source string) (bool, error) {
	dst, destination, err := readProviders(im.tx.QueryContext(im.ctx, providerQuery))
	if err != nil {
		return false, err
	}
	for k, row := range src {
		if old, ok := expected[k]; ok {
			if row.Until.String <= old.Until.String {
				if row.Used <= old.Used {
					continue
				}
				row.Until, row.Reason = old.Until, old.Reason
			}
			row.Used = max(row.Used, old.Used)
		}
		expected[k] = row
	}
	retained := 0
	for k, row := range expected {
		if orig, ok := src[k]; !ok || row != orig {
			retained++
		}
	}
	match := maps.Equal(expected, dst)
	im.rep.check("content:news_provider_state", match,
		"source %s, destination %s, expected retained %d", source, destination, retained)
	var diffs []Difference
	for k, row := range expected {
		if got, ok := dst[k]; !ok {
			diffs = append(diffs, Difference{k[0] + "|" + k[1], "missing"})
		} else if got != row {
			diffs = append(diffs, Difference{k[0] + "|" + k[1], "different"})
		}
	}
	for k := range dst {
		if _, ok := expected[k]; !ok {
			// Neither store held this name, so it can be any text.
			diffs = append(diffs, Difference{shortHash(k[0] + "|" + k[1]), "unexpected"})
		}
	}
	im.rep.differ("news_provider_state", diffs)
	return match, nil
}

// newsState replaces a stored row only when Node used more requests or holds a later disable window, and keeps
// the higher count either way, so a re-import never lowers a budget count. Only a later Node window replaces the
// stored window and reason, so a re-import never closes or shortens a window: the import cannot tell a window
// Node opened from one Go opened.
func (im *importer) newsState() error {
	if im.providerErr != nil {
		return nil
	}
	n, err := im.copyRows("news_provider_state", `SELECT provider, instrument, last_attempt_at, last_success_at, disabled_reason, disabled_until, requests_used FROM news_provider_state`,
		`INSERT INTO news_provider_state (provider, instrument, last_attempt_at, last_success_at, disabled_reason, disabled_until, requests_used)
		VALUES (?,?,?,?,?,?,?) ON CONFLICT (provider, instrument) DO UPDATE SET
			last_attempt_at = excluded.last_attempt_at, last_success_at = excluded.last_success_at,
			disabled_reason = CASE WHEN COALESCE(excluded.disabled_until, '') > COALESCE(news_provider_state.disabled_until, '')
				THEN excluded.disabled_reason ELSE news_provider_state.disabled_reason END,
			disabled_until = CASE WHEN COALESCE(excluded.disabled_until, '') > COALESCE(news_provider_state.disabled_until, '')
				THEN excluded.disabled_until ELSE news_provider_state.disabled_until END,
			requests_used = max(excluded.requests_used, news_provider_state.requests_used)
		WHERE excluded.requests_used > news_provider_state.requests_used
			OR COALESCE(excluded.disabled_until, '') > COALESCE(news_provider_state.disabled_until, '')`, 2, 3, 5)
	if err != nil {
		return err
	}
	im.providerChanges = n
	return nil
}

func (im *importer) finishProviders() error {
	if err := im.finish("news_provider_state", `SELECT count(*) FROM news_provider_state`, im.providerChanges); err != nil {
		return err
	}
	match, err := false, im.providerErr
	if err == nil {
		match, err = im.checkProviders(im.beforeProviders, im.srcProviders, im.providerDigest)
	}
	if err == errProviderTime || err == errProviderData {
		im.rep.check("content:news_provider_state", false, "%s", err)
		return nil
	}
	if err != nil || !match {
		return err
	}
	rows, err := im.tx.QueryContext(im.ctx, `SELECT provider, sum(requests_used) FROM news_provider_state GROUP BY provider ORDER BY provider`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		var used int
		if err := rows.Scan(&p, &used); err != nil {
			return err
		}
		im.rep.Notes = append(im.rep.Notes, fmt.Sprintf("news budget %s: %d requests used", p, used))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return nil
}

// copyRows streams srcQuery through the prepared insert and returns the rows it changed. The columns at
// timeCols move from the Node time form to db.TS; NULL stays NULL and an unreadable time fails the step.
func (im *importer) copyRows(name, srcQuery, insert string, timeCols ...int) (int, error) {
	stmt, err := im.tx.PrepareContext(im.ctx, insert)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	rows, err := im.src.QueryContext(im.ctx, srcQuery)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	changed := 0
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, err
		}
		for _, i := range timeCols {
			if vals[i] == nil {
				continue
			}
			t, err := ParseTime(fmt.Sprint(vals[i]))
			if err != nil {
				s := summary{columns: cols, key: rowKeys[name]}
				s.add(vals)
				return 0, fmt.Errorf("%s: %s: %w", s.rows[0].key, cols[i], err)
			}
			vals[i] = db.TS(t)
		}
		im.record(name, vals)
		res, err := stmt.ExecContext(im.ctx, vals...)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		changed += int(n)
	}
	return changed, rows.Err()
}

// batch holds the statements of one table until send runs them.
type batch []struct {
	sql  string
	args []any
}

func (b *batch) Queue(sql string, args ...any) {
	*b = append(*b, struct {
		sql  string
		args []any
	}{sql, args})
}

// send runs a batch in the import transaction and returns how many rows were newly inserted.
func (im *importer) send(name string, b *batch) (int, error) {
	total := 0
	for _, s := range *b {
		im.record(name, s.args)
		res, err := im.tx.ExecContext(im.ctx, s.sql, s.args...)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		total += int(n)
	}
	return total, nil
}

func (im *importer) instrumentsAndAgents(o Options) error {
	// instruments: the validated symbol list plus anything the data mentions
	names := map[string][2]string{}
	if b, err := os.ReadFile(o.SymbolsPath); err == nil {
		var f struct {
			Markets map[string][]struct {
				Symbol string `json:"symbol"`
				Name   string `json:"name"`
			} `json:"markets"`
		}
		if json.Unmarshal(b, &f) == nil {
			// sorted, so a symbol listed in two markets always lands in the same one
			for _, market := range slices.Sorted(maps.Keys(f.Markets)) {
				list := f.Markets[market]
				for _, s := range list {
					names[s.Symbol] = [2]string{s.Name, market}
				}
			}
		}
	} else {
		im.rep.Notes = append(im.rep.Notes, "symbols file unreadable: "+err.Error())
	}
	rows, err := im.tx.QueryContext(im.ctx, `SELECT DISTINCT instrument FROM candles UNION SELECT DISTINCT instrument FROM signals UNION SELECT DISTINCT instrument FROM trades ORDER BY 1`)
	if err != nil {
		return err
	}
	var seen []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return err
		}
		seen = append(seen, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	all := map[string]bool{}
	for s := range names {
		all[s] = true
	}
	for _, s := range seen {
		if !all[s] {
			im.rep.Notes = append(im.rep.Notes, "instrument "+s+" is in the data but not in the symbols file")
		}
		all[s] = true
	}
	for _, s := range slices.Sorted(maps.Keys(all)) {
		n, ok := names[s]
		if !ok {
			n = [2]string{s, "unknown"}
		}
		if _, err := im.tx.ExecContext(im.ctx, `INSERT INTO instruments (symbol,name,market) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, s, n[0], n[1]); err != nil {
			return err
		}
		im.rep.Instruments = append(im.rep.Instruments, s)
	}
	sort.Strings(im.rep.Instruments)

	// agents: one LLM agent per legacy bot. It stays off until the operator turns
	// it on, so an import never spends money. A manual entry check still runs it.
	sb, err := os.ReadFile(o.SettingsPath)
	if err != nil {
		im.rep.Notes = append(im.rep.Notes, "settings unreadable, no agents created: "+err.Error())
		return nil
	}
	var st struct {
		Bot struct {
			Bots map[string]struct {
				Enabled      *bool   `json:"enabled"`
				StrategyName *string `json:"strategyName"`
			} `json:"bots"`
		} `json:"bot"`
	}
	if err := json.Unmarshal(sb, &st); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	keys := make([]string, 0, len(st.Bot.Bots))
	for k := range st.Bot.Bots {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tools, _ := json.Marshal([]string{"get_snapshot", "get_portfolio", "get_recent_candles", "get_recent_signals", "get_prediction", "schedule_followup"})
	for _, k := range keys {
		bot := st.Bot.Bots[k]
		parts := strings.Split(k, "|")
		if len(parts) != 2 {
			im.rep.Notes = append(im.rep.Notes, "skipped malformed bot key "+k)
			continue
		}
		inst, gran := parts[0], parts[1]
		enabled := bot.Enabled != nil && *bot.Enabled
		strat := ""
		if bot.StrategyName != nil {
			strat = *bot.StrategyName
		}
		base := "legacy-" + strings.NewReplacer("/", "-").Replace(strings.ToLower(inst)) + "-" + strings.ToLower(gran)
		_ = enabled // the legacy bot's own on/off stays in the engine; the agent starts off
		for _, v := range []struct{ suffix, runtime string }{{"llm", "llm"}} {
			id := base + "-" + v.suffix
			on := false
			res, err := im.tx.ExecContext(im.ctx, `INSERT INTO agents (id,name,instrument,granularity,runtime,strategy_name,allowed_tools,enabled,legacy_bot)
				VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,true) ON CONFLICT (id) DO NOTHING`,
				id, fmt.Sprintf("%s %s · %s", inst, gran, v.runtime), inst, gran, v.runtime, strat, string(tools), on)
			if err != nil {
				return err
			}
			if _, err := im.tx.ExecContext(im.ctx, `INSERT INTO sessions (agent_id) VALUES ($1) ON CONFLICT (agent_id) DO NOTHING`, id); err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n > 0 {
				im.rep.Agents = append(im.rep.Agents, id)
			}
		}
	}
	return nil
}

func (im *importer) invariants(o Options) error {
	ctx := im.ctx

	// 1. every table holds at least what the source held
	for _, name := range slices.Sorted(maps.Keys(im.rep.Tables)) {
		t := im.rep.Tables[name]
		n, err := im.count(name)
		if err != nil {
			return err
		}
		t.Destination = n
		im.rep.Tables[name] = t
		if o.DryRun && name != "news_provider_state" {
			if err := im.reconcile(name, t); err != nil {
				return err
			}
		}
		im.rep.check("rows:"+name, t.Destination >= t.Source, "source %d, destination %d, newly inserted %d", t.Source, t.Destination, t.Inserted)
	}
	if o.NewsOnly {
		return nil
	}

	if o.DryRun {
		im.rep.Notes = append(im.rep.Notes, "correlation_windows not checked: no Go table")
		if err := im.balances(); err != nil {
			return err
		}
	}

	// 1b. a console-authored version with the same name and number would make the
	// insert skip the legacy row; the row counts alone would still pass
	var clashes []string
	srows, err := im.src.QueryContext(ctx, `SELECT name, version, prompt FROM strategies`)
	if err != nil {
		return err
	}
	type sv struct {
		name, prompt string
		version      int
	}
	var svs []sv
	for srows.Next() {
		var s sv
		if err := srows.Scan(&s.name, &s.version, &s.prompt); err != nil {
			srows.Close()
			return err
		}
		svs = append(svs, s)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return err
	}
	for _, s := range svs {
		var same bool
		if err := im.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM strategies WHERE name=$1 AND version=$2 AND prompt=$3)`, s.name, s.version, s.prompt).Scan(&same); err != nil {
			return err
		}
		if !same {
			clashes = append(clashes, fmt.Sprintf("%s v%d", s.name, s.version))
		}
	}
	im.rep.check("legacy strategy versions kept intact", len(clashes) == 0, "%d clash with a different console version %v", len(clashes), clashes)

	// 2. candles match per instrument and granularity
	src := map[string]int{}
	rows, err := im.src.QueryContext(ctx, `SELECT instrument||'|'||granularity, count(*) FROM candles GROUP BY 1`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return err
		}
		src[k] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	dst := map[string]int{}
	drows, err := im.tx.QueryContext(ctx, `SELECT instrument||'|'||granularity, count(*) FROM candles GROUP BY 1`)
	if err != nil {
		return err
	}
	for drows.Next() {
		var k string
		var n int
		if err := drows.Scan(&k, &n); err != nil {
			drows.Close()
			return err
		}
		dst[k] = n
	}
	drows.Close()
	if err := drows.Err(); err != nil {
		return err
	}
	var short []string
	for k, n := range src {
		if dst[k] < n {
			short = append(short, fmt.Sprintf("%s src %d dst %d", k, n, dst[k]))
		}
	}
	sort.Strings(short)
	im.rep.check("candles per instrument and granularity", len(short) == 0, "%d groups checked, %d short %v", len(src), len(short), short)

	// 3. account: cash minus the starting balance equals realized profit while no position is open
	// The import must not commit unless cash reconciles, so every case where it
	// cannot be checked is a failed check, never a skip.
	const cashCheck = "cash reconciles with realized profit"
	var start, cash float64
	err = im.tx.QueryRowContext(ctx, `SELECT starting_balance, cash FROM portfolio_account WHERE id=1`).Scan(&start, &cash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		im.rep.check(cashCheck, false, "no portfolio account row to reconcile")
	case err != nil:
		return err
	default:
		var realized float64
		if err := im.tx.QueryRowContext(ctx, `SELECT COALESCE(sum(realized),0) FROM trades`).Scan(&realized); err != nil {
			return err
		}
		open, err := im.srcCount(`SELECT count(*) FROM positions`)
		if err != nil {
			return err
		}
		if open == 0 {
			im.rep.check(cashCheck, math.Abs((cash-start)-realized) < 0.01,
				"cash %.4f - start %.4f = %.4f, sum of trades %.4f", cash, start, cash-start, realized)
		} else {
			im.rep.check(cashCheck, false, "%d open positions in the source: cash cannot reconcile, close them before importing", open)
		}
	}

	// 4. each trade has its open entry in the journal
	var orphan int
	if err := im.tx.QueryRowContext(ctx, `SELECT count(*) FROM trades t WHERE NOT EXISTS (SELECT 1 FROM bot_journal j WHERE j.action='open' AND j.position_id=t.position_id)`).Scan(&orphan); err != nil {
		return err
	}
	im.rep.check("every trade has a journal open entry", orphan == 0, "%d trades without one", orphan)

	// 5. each enabled imported agent points at a strategy that exists and is active
	var missing []string
	arows, err := im.tx.QueryContext(ctx, `SELECT DISTINCT strategy_name FROM agents WHERE legacy_bot AND enabled AND strategy_name IS NOT NULL`)
	if err != nil {
		return err
	}
	var names []string
	for arows.Next() {
		var n string
		if err := arows.Scan(&n); err != nil {
			arows.Close()
			return err
		}
		names = append(names, n)
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return err
	}
	for _, n := range names {
		var ok bool
		if err := im.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM strategies WHERE name=$1 AND active AND NOT archived)`, n).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			missing = append(missing, n)
		}
	}
	im.rep.check("every bot strategy exists and is active", len(missing) == 0, "%d checked, %d missing %v", len(names), len(missing), missing)
	return nil
}

func ns(s sql.NullString) any {
	if s.Valid {
		return s.String
	}
	return nil
}

func nf(f sql.NullFloat64) any {
	if f.Valid {
		return f.Float64
	}
	return nil
}
