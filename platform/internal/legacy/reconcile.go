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
	first, last string
	invalid     bool
}

func (im *importer) record(name string, args []any) {
	if im.rep.DryRun && name != "news_provider_state" {
		im.source[name].add(args)
	}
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

func (im *importer) readSummary(name string) (*summary, error) {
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
	}
	return dst, rows.Err()
}

func (im *importer) reconcile(name string, counts TableReport) error {
	src := im.source[name]
	dst, err := im.readSummary(name)
	if err != nil {
		return err
	}
	source, destination := src.digest(), dst.digest()
	// All history keys are unique and append-only. A repeat import must preserve
	// every local row as well as cover the source. Only the account is replaced.
	ok := !src.invalid && !dst.invalid && len(src.rows) == counts.Source && len(dst.rows) == counts.Destination
	if name == "portfolio_account" {
		ok = ok && source == destination
	} else {
		ok = ok && len(dst.rows) == len(src.before)+counts.Inserted
		slices.SortFunc(src.before, compareRows)
		for _, required := range [][][sha256.Size]byte{src.rows, src.before} {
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
	im.rep.check("content:"+name, ok, "source %s, destination %s, retained %d",
		source, destination, max(0, len(dst.rows)-counts.Source))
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
