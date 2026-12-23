package legacy

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// Read back the imported columns in bind order, excluding generated IDs and local defaults.
var projections = map[string]string{
	"candles":                    "instrument,granularity,time,open,high,low,close,volume",
	"signals":                    "instrument,granularity,time,kind,signal,price,win_rate,verdict,reason,notified",
	"signal_snapshots":           "instrument,granularity,time,schema_version,snapshot,filter_verdict,filter_model,filter_prompt_hash,filter_prompt_version,context",
	"strategies":                 "engine_id,name,version,prompt,spec,instruments,created_by,created_at,active,archived,instrument,granularity,dedicated",
	"trades":                     "source_key,position_id,instrument,granularity,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason,strategy_hash,strategy_name",
	"bot_journal":                "source_key,at,action,position_id,reason,context",
	"portfolio_account":          "starting_balance,cash,halted,peak_equity,created_at",
	"chat_threads":               "source_key,title,instrument,granularity,created_at",
	"chat_messages":              "source_key,thread_key,role,content,context,created_at",
	"standing_rules":             "source_key,content,weight,source,archived,created_at,updated_at",
	"prompt_versions":            "gate,version,prompt,created_by,created_at,active,engine_id",
	"predictions":                "engine_id,instrument,granularity,candle_time,forming,price,horizon_bars,asked_at,provider,model,action,probabilities,confidence,quality,trend_confirmed,latency_ms,state",
	"rechecks":                   "source_key,instrument,granularity,signal_time,at,verdict,reason,prompt_version",
	"news":                       "instrument,source,title,time,summary,url,tone,themes,escalation,fetched_at,provider",
	"news_provider_observations": "instrument,provider,provider_item_id,canonical_url,normalized_title,publisher,source_uri,event_uri,published_at,first_seen_at,is_duplicate,sentiment",
}

// rowKey names the columns of a printed row key. All other columns are content and are never printed.
type rowKey struct {
	unique []string // identify the row in both stores
	locate []string // help the reader find the row, but can differ between the stores
	hashed string   // unique column that is printed as a short hash, because it can hold a headline
}

// The account table has one row and no key columns.
var rowKeys = map[string]rowKey{
	"candles":                    {unique: []string{"instrument", "granularity", "time"}},
	"signals":                    {unique: []string{"instrument", "granularity", "time", "kind"}},
	"signal_snapshots":           {unique: []string{"instrument", "granularity", "time"}},
	"strategies":                 {unique: []string{"name", "version"}},
	"trades":                     {unique: []string{"source_key"}},
	"bot_journal":                {unique: []string{"source_key"}},
	"chat_threads":               {unique: []string{"source_key"}},
	"chat_messages":              {unique: []string{"source_key"}},
	"standing_rules":             {unique: []string{"source_key"}},
	"prompt_versions":            {unique: []string{"gate", "version"}},
	"predictions":                {unique: []string{"engine_id"}, locate: []string{"instrument", "granularity", "candle_time"}},
	"rechecks":                   {unique: []string{"source_key"}},
	"news":                       {unique: []string{"instrument", "url"}, locate: []string{"time"}, hashed: "url"},
	"news_provider_observations": {unique: []string{"instrument", "provider", "provider_item_id"}, locate: []string{"published_at"}, hashed: "provider_item_id"},
}

// sourceColumns lists the columns of each Node table that the import reads or leaves out on purpose.
var sourceColumns = map[string]string{
	"candles":                    projections["candles"],
	"signals":                    projections["signals"],
	"signal_snapshots":           projections["signal_snapshots"],
	"strategies":                 "id,name,version,prompt,spec,instruments,created_by,created_at,active,archived,instrument,granularity,dedicated",
	"bot_trades":                 "id,position_id,instrument,granularity,side,notional,units,entry_price,entry_time,close_price,close_time,leverage,realized,close_reason",
	"bot_journal":                "id,at,action,position_id,reason,context",
	"bot_state":                  "key,value",
	"portfolio":                  "id,starting_balance,cash,halted,created_at",
	"positions":                  "id,instrument,side,notional,units,entry_price,entry_time,leverage,margin,stop,target,last_mark,stale,granularity,last_mark_at",
	"chat_threads":               "id,title,instrument,granularity,created_at",
	"chat_messages":              "id,thread_id,role,content,context,created_at",
	"memories":                   "id,content,weight,source,archived,created_at,updated_at",
	"gate_prompts":               "id,gate,version,prompt,created_by,created_at,active",
	"predictions":                "id," + strings.TrimPrefix(projections["predictions"], "engine_id,"),
	"signal_rechecks":            "id,instrument,granularity,signal_time,at,verdict,reason,prompt_version",
	"news":                       projections["news"],
	"news_provider_observations": projections["news_provider_observations"],
	"news_provider_state":        "provider,instrument,last_attempt_at,last_success_at,disabled_reason,disabled_until,requests_used,cursor_news",
}

// checkColumns fails when a source table holds a column that the import would drop without a word.
func (im *importer) checkColumns(newsOnly bool) error {
	var unknown []string
	for _, table := range slices.Sorted(maps.Keys(sourceColumns)) {
		if newsOnly && !strings.HasPrefix(table, "news") {
			continue
		}
		rows, err := im.src.QueryContext(im.ctx, "SELECT name FROM pragma_table_info(?)", table)
		if err != nil {
			return err
		}
		known := strings.Split(sourceColumns[table], ",")
		for rows.Next() {
			var column string
			if err := rows.Scan(&column); err != nil {
				rows.Close()
				return err
			}
			if !slices.Contains(known, column) {
				unknown = append(unknown, table+"."+column)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	// The import leaves out the local predictions, so only a detail of another provider would be lost.
	if i := slices.Index(unknown, "predictions.detail"); i >= 0 {
		lost, err := im.srcCount(`SELECT count(*)` + importedPredictions + ` AND detail IS NOT NULL`)
		if err != nil {
			return err
		}
		if lost == 0 {
			unknown = slices.Delete(unknown, i, i+1)
		}
	}
	im.rep.check("source columns", len(unknown) == 0, "%d source columns are not imported %v", len(unknown), unknown)
	return nil
}

type row struct {
	hash    [sha256.Size]byte
	id      string // unique key columns
	key     string // unique and locating key columns, as printed
	invalid bool   // holds a time that cannot be read
}

type summary struct {
	columns     []string
	key         rowKey
	rows        []row
	before      []row
	expected    []row
	skipped     []string // keys of source rows that were not imported
	retained    int
	first, last string
	invalid     bool
}

func shortHash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:12] }

func unreadable(value string) string { return "unreadable-" + shortHash(value) }

type promptKey struct {
	gate    string
	version int64
}

func observationKey(row []any) [3]string {
	return [3]string{fmt.Sprint(row[0]), fmt.Sprint(row[1]), fmt.Sprint(row[2])}
}

func (im *importer) record(name string, args []any) {
	if !im.rep.DryRun || name == "news_provider_state" {
		return
	}
	src := im.source[name]
	src.add(args)
	// Keep the raw source digest separate from the projected retained fields.
	var column int
	var value any
	switch name {
	case "prompt_versions":
		gate := args[0].(string)
		active, found := im.promptsBefore[promptKey{gate, int64(args[1].(int))}]
		if !found {
			active = args[5].(bool) && !im.active[gate]
			im.active[gate] = im.active[gate] || active
		}
		column, value = 5, active
	case "news_provider_observations":
		column, value = 9, args[9]
		if seen, found := im.seenBefore[observationKey(args)]; found {
			value = seen
		}
	default:
		return
	}
	if args[column] == value {
		src.expected = append(src.expected, src.rows[len(src.rows)-1])
		return
	}
	projected := slices.Clone(args)
	projected[column] = value
	expected := summary{columns: src.columns, key: src.key, rows: src.expected}
	expected.add(projected)
	src.expected = expected.rows
	src.retained++
}

// canonicalJSON sorts the object keys of s and gives equal float64 numbers one form. Text that cannot be decoded
// stays as it is.
func canonicalJSON(s string) string {
	var v any
	if json.Unmarshal([]byte(s), &v) == nil {
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
	}
	return s
}

// Hash normalized bind values and keep the row key, without retaining payloads. SQLite reads booleans as
// integers and TIMESTAMPs as time.Time. Quoting preserves text, blobs and NULLs. JSON columns compare by content.
func (s *summary) add(values []any) {
	h := sha256.New()
	var r row
	var id, key []string
	var nullKey bool
	for i, v := range values {
		col := s.columns[i]
		switch x := v.(type) {
		case bool:
			v = 0
			if x {
				v = 1
			}
		case time.Time:
			v = db.TS(x)
		case string:
			if col == "context" || col == "snapshot" || col == "spec" {
				v = canonicalJSON(x)
			}
		}
		text := "none"
		if v != nil {
			text = fmt.Sprint(v)
		}
		if v != nil && (col == "at" || col == "time" || strings.HasSuffix(col, "_at") || strings.HasSuffix(col, "_time")) {
			t, err := ParseTime(text)
			if err != nil {
				s.invalid, r.invalid = true, true
				text = unreadable(text)
			} else {
				ts := db.TS(t)
				text = ts
				if s.first == "" || ts < s.first {
					s.first = ts
				}
				s.last = max(s.last, ts)
			}
		}
		fmt.Fprintf(h, "%#v\n", v)
		if col == s.key.hashed {
			text = shortHash(text)
		}
		if slices.Contains(s.key.unique, col) {
			id, key = append(id, text), append(key, text)
			nullKey = nullKey || v == nil
		} else if slices.Contains(s.key.locate, col) {
			key = append(key, text)
		}
	}
	r.hash, r.id, r.key = [sha256.Size]byte(h.Sum(nil)), strings.Join(id, "|"), strings.Join(key, "|")
	if r.id == r.key {
		r.id = r.key // share one string, because every row stays in memory
	}
	if nullKey {
		// Rows that only Go holds have no Node ID, so several rows can share a NULL key.
		r.id = string(r.hash[:])
	}
	if len(key) == 0 {
		r.key = "account"
	}
	s.rows = append(s.rows, r)
}

func compareRows(a, b row) int { return bytes.Compare(a.hash[:], b.hash[:]) }

// unmatched returns the rows of want that have holds with no equal content. Both must be sorted.
func unmatched(want, have []row) (out []row) {
	i := 0
	for _, r := range want {
		for i < len(have) && compareRows(have[i], r) < 0 {
			i++
		}
		if i < len(have) && have[i].hash == r.hash {
			i++
		} else {
			out = append(out, r)
		}
	}
	return out
}

// The states that stop the handover come first, because the text report cuts long lists.
var stateOrder = []string{"unreadable", "unexpected", "missing", "different"}

// differ adds the sorted differences of one table to the report.
func (r *Report) differ(table string, diffs []Difference) {
	if len(diffs) == 0 {
		return
	}
	if r.Differences == nil {
		r.Differences, r.DifferenceCounts = map[string][]Difference{}, map[string]int{}
	}
	slices.SortFunc(diffs, func(a, b Difference) int {
		return cmp.Or(slices.Index(stateOrder, a.State)-slices.Index(stateOrder, b.State), strings.Compare(a.Key, b.Key))
	})
	r.Differences[table], r.DifferenceCounts[table] = diffs, len(diffs)
}

// differences names the rows behind a failed content check: lost holds the required rows without an equal
// destination row, known every required row. Each row is named once, with the first state that applies.
func (src *summary) differences(dst *summary, lost, known []row) []Difference {
	var out []Difference
	seen := map[string]bool{}
	name := func(r row, state string) {
		if !seen[r.id] {
			seen[r.id] = true
			out = append(out, Difference{r.key, state})
		}
	}
	for _, key := range src.skipped {
		name(row{id: key, key: key}, "unreadable")
	}
	for _, rows := range [][]row{src.rows, dst.rows, lost} {
		for _, r := range rows {
			if r.invalid {
				name(r, "unreadable")
			}
		}
	}
	stored := make(map[string]bool, len(dst.rows))
	for _, r := range dst.rows {
		stored[r.id] = true
	}
	for _, r := range lost {
		state := "missing"
		if stored[r.id] {
			state = "different"
		}
		name(r, state)
	}
	slices.SortFunc(known, compareRows)
	for _, r := range unmatched(dst.rows, known) {
		name(r, "unexpected")
	}
	return out
}

func (s *summary) digest() string {
	slices.SortFunc(s.rows, compareRows)
	h := sha256.New()
	for _, row := range s.rows {
		h.Write(row.hash[:])
	}
	return fmt.Sprintf("sha256=%x range=[%s,%s]", h.Sum(nil), s.first, s.last)
}

func (im *importer) readSummary(name string, before bool) (*summary, error) {
	dst := &summary{columns: im.source[name].columns, key: im.source[name].key}
	rows, err := im.tx.QueryContext(im.ctx, "SELECT "+projections[name]+" FROM "+name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make([]any, len(dst.columns))
	ptrs := make([]any, len(values))
	for i := range values {
		ptrs[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		dst.add(values)
		if before {
			switch name {
			case "prompt_versions":
				gate := fmt.Sprint(values[0])
				version, ok := values[1].(int64)
				if !ok {
					return nil, errors.New("invalid stored prompt version")
				}
				active := values[5] == int64(1)
				im.promptsBefore[promptKey{gate, version}] = active
				im.active[gate] = im.active[gate] || active
			case "news_provider_observations":
				if seen, ok := values[9].(time.Time); ok {
					im.seenBefore[observationKey(values)] = db.TS(seen)
				}
			}
		}
	}
	return dst, rows.Err()
}

func (im *importer) reconcile(name string, counts TableReport) error {
	src := im.source[name]
	dst, err := im.readSummary(name, false)
	if err != nil {
		return err
	}
	source, destination := src.digest(), dst.digest()
	requiredRows := src.rows
	retention := ""
	if src.retained > 0 {
		slices.SortFunc(src.expected, compareRows)
		requiredRows = src.expected
		field := "active"
		if name == "news_provider_observations" {
			field = "first_seen_at"
		}
		retention = fmt.Sprintf(", retained %s %d", field, src.retained)
	}
	// All history keys are unique and append-only. A repeat import must preserve
	// every local row as well as cover the source. Only the account is replaced.
	ok := !src.invalid && !dst.invalid && len(src.rows) == counts.Source && len(dst.rows) == counts.Destination
	slices.SortFunc(src.before, compareRows)
	lost := append(unmatched(requiredRows, dst.rows), unmatched(src.before, dst.rows)...)
	if name == "portfolio_account" {
		ok = ok && source == destination
	} else {
		ok = ok && len(dst.rows) == len(src.before)+counts.Inserted && len(lost) == 0
	}
	im.rep.check("content:"+name, ok, "source %s, destination %s, retained %d%s",
		source, destination, max(0, len(dst.rows)-counts.Source), retention)
	if !ok {
		im.rep.differ(name, src.differences(dst, lost, slices.Concat(requiredRows, src.before)))
	}
	return nil
}

func (im *importer) balances() error {
	var start, cash, dstStart, dstCash float64
	err := im.src.QueryRowContext(im.ctx, "SELECT starting_balance,cash FROM portfolio WHERE id=1").Scan(&start, &cash)
	if errors.Is(err, sql.ErrNoRows) {
		im.rep.check("balances", false, "missing source portfolio")
		return nil
	}
	if err != nil {
		return err
	}
	err = im.tx.QueryRowContext(im.ctx, "SELECT starting_balance,cash FROM portfolio_account WHERE id=1").Scan(&dstStart, &dstCash)
	if errors.Is(err, sql.ErrNoRows) {
		im.rep.check("balances", false, "missing destination account")
		return nil
	}
	if err != nil {
		return err
	}
	im.rep.check("balances", start == dstStart && cash == dstCash,
		"source start %g, cash %g, destination start %g, cash %g", start, cash, dstStart, dstCash)
	return nil
}
