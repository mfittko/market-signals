package legacy

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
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

type summary struct {
	columns     []string
	rows        [][sha256.Size]byte
	before      [][sha256.Size]byte
	expected    [][sha256.Size]byte
	retained    int
	first, last string
	invalid     bool
}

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
	expected := summary{columns: src.columns, rows: src.expected}
	expected.add(projected)
	src.expected = expected.rows
	src.retained++
}

// Hash normalized bind values without retaining payloads. SQLite reads booleans as
// integers and TIMESTAMPs as time.Time. Quoting preserves text, blobs and NULLs.
func (s *summary) add(values []any) {
	h := sha256.New()
	for i, v := range values {
		switch x := v.(type) {
		case bool:
			v = 0
			if x {
				v = 1
			}
		case time.Time:
			v = db.TS(x)
		}
		col := s.columns[i]
		if v != nil && (col == "at" || col == "time" || strings.HasSuffix(col, "_at") || strings.HasSuffix(col, "_time")) {
			t, err := ParseTime(fmt.Sprint(v))
			if err != nil {
				s.invalid = true
			} else {
				ts := db.TS(t)
				if s.first == "" || ts < s.first {
					s.first = ts
				}
				s.last = max(s.last, ts)
			}
		}
		fmt.Fprintf(h, "%#v\n", v)
	}
	s.rows = append(s.rows, [sha256.Size]byte(h.Sum(nil)))
}

func compareRows(a, b [sha256.Size]byte) int { return bytes.Compare(a[:], b[:]) }

func (s *summary) digest() string {
	slices.SortFunc(s.rows, compareRows)
	h := sha256.New()
	for _, row := range s.rows {
		h.Write(row[:])
	}
	return fmt.Sprintf("sha256=%x range=[%s,%s]", h.Sum(nil), s.first, s.last)
}

func (im *importer) readSummary(name string, before bool) (*summary, error) {
	dst := &summary{columns: im.source[name].columns}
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
	if name == "portfolio_account" {
		ok = ok && source == destination
	} else {
		ok = ok && len(dst.rows) == len(src.before)+counts.Inserted
		slices.SortFunc(src.before, compareRows)
		for _, required := range [][][sha256.Size]byte{requiredRows, src.before} {
			for _, row := range dst.rows {
				if len(required) > 0 && required[0] == row {
					required = required[1:]
				}
			}
			if len(required) > 0 {
				ok = false
				break
			}
		}
	}
	im.rep.check("content:"+name, ok, "source %s, destination %s, retained %d%s",
		source, destination, max(0, len(dst.rows)-counts.Source), retention)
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
