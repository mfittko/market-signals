package evaluation

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

type Report struct {
	Scoreboard       []ScoreRow                   `json:"scoreboard"`
	Baselines        map[string]any               `json:"baselines"`
	Audit            []Entry                      `json:"audit"`
	GateDisagreement *Gate                        `json:"gateDisagreement"`
	AxisExpectancy   map[string]map[string]Bucket `json:"axisExpectancy"`
	NewestCandle     time.Time                    `json:"-"`
}

type Entry struct {
	ID                int64            `json:"id"`
	At                string           `json:"at"`
	Action            string           `json:"action"`
	Reason            *string          `json:"reason"`
	Skip              *string          `json:"skip,omitempty"` // why the ledger refused this decision
	Instrument        *string          `json:"instrument"`
	Granularity       *string          `json:"granularity"`
	Event             *string          `json:"event"`
	Decision          *domain.Decision `json:"decision"`
	Executed          any              `json:"executed"`
	Error             any              `json:"error"`
	ExecSizing        any              `json:"execSizing"`
	StrategyID        *int64           `json:"strategyId"`
	StrategyName      *string          `json:"strategyName"`
	StrategyDBVersion *int             `json:"strategyDbVersion"`
	ToolTrace         []any            `json:"toolTrace"`
	Snapshot          any              `json:"snapshot"`
	News              json.RawMessage  `json:"news"`
}

type Gate struct {
	Checked       int `json:"checked"`
	Disagreements int `json:"disagreements"`
}

type Bucket struct {
	Signals       int      `json:"signals"`
	ExpectancyPct *float64 `json:"expectancyPct"`
	total         float64
}

// Read scopes market history to one pair. Positive strategy IDs filter the
// audit only. Neither an unseeded account nor empty history needs a write.
func Read(ctx context.Context, d *sql.DB, instrument, gran string, strategyID int64) (Report, error) {
	var r Report
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Report{}, err
	}
	defer tx.Rollback()
	r.Scoreboard, err = readTrades(ctx, tx)
	if err != nil {
		return Report{}, err
	}
	candles, err := marketdata.Recent(ctx, tx, instrument, gran, -1)
	if err != nil {
		return Report{}, err
	}
	bars := make([]indicator.Candle, len(candles))
	for i, c := range candles {
		bars[i] = indicator.Candle{Time: c.Time.Format(marketdata.EngineTime), Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
		r.NewestCandle = c.Time
	}
	// The scoreboard covers every pair and strategy, so use the full candle window.
	r.Baselines, err = baselines(bars, gran, time.Time{})
	if err != nil {
		return Report{}, err
	}
	r.Audit, r.GateDisagreement, err = readJournal(ctx, tx, instrument, gran, strategyID)
	if err != nil {
		return Report{}, err
	}
	r.AxisExpectancy, err = axisExpectancy(ctx, tx, instrument, gran, candles)
	return r, err
}

// LedgerTradesFrom joins each ledger trade t with its position p, the journal row j of its open and the snapshot s
// of that decision. The bot journals its open as "<decision key>:open", and the snapshot under the decision key
// names the strategy. A partial close books a child position, while the open row names its parent.
const LedgerTradesFrom = `FROM ledger_trades t
		JOIN ledger_positions p ON p.id=t.position_id
		LEFT JOIN ledger_journal j ON j.action='open' AND j.position_id=COALESCE(p.parent_id,p.id)
			AND j.idempotency_key LIKE '%:open'
		LEFT JOIN snapshots s ON s.idem_key=substr(j.idempotency_key,1,length(j.idempotency_key)-length(':open'))`

func readTrades(ctx context.Context, d *sql.Tx) ([]ScoreRow, error) {
	_, through, err := ledger.BalanceReset(ctx, d)
	if err != nil {
		return nil, err
	}
	// The stop never changes, so it gives the initial risk. SQLite returns NULL for a division by zero.
	rows, err := d.QueryContext(ctx, `SELECT t.entry_time,t.close_time,t.realized,
		t.realized/(abs(t.entry_price-NULLIF(p.stop,0))*t.units),
		s.payload->>'$.engineStrategy.name',s.payload->>'$.engineStrategy.dbVersion',s.payload->>'$.engineStrategy.version',
		COALESCE((SELECT starting_balance FROM ledger_account WHERE id=1),10000),
		t.instrument,t.granularity,t.side,t.close_reason,t.entry_price,p.stop,p.target,
		CASE WHEN json_type(j.context,'$.spread') IN ('integer','real') THEN j.context->>'$.spread' END
		`+LedgerTradesFrom+`
		WHERE t.id>? ORDER BY t.id`, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var trades []trade
	var balance float64
	for rows.Next() {
		var t trade
		if err := rows.Scan(&t.entryTime, &t.closeTime, &t.realized, &t.r, &t.Name, &t.DBVersion, &t.Version, &balance,
			&t.instrument, &t.granularity, &t.side, &t.closeReason, &t.entryPrice, &t.stop, &t.target, &t.spread); err != nil {
			return nil, err
		}
		t.entry, t.close = t.entryTime.Format(marketdata.EngineTime), t.closeTime.Format(marketdata.EngineTime)
		trades = append(trades, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	board := strategyScoreboard(trades, balance)
	return board, addBaselines(ctx, d, board)
}

func readJournal(ctx context.Context, d *sql.Tx, instrument, gran string, strategyID int64) ([]Entry, *Gate, error) {
	// The envelope's asOf has nine fractional digits, SQLite stores six.
	rows, err := d.QueryContext(ctx, `SELECT j.id,j.at,j.action,j.reason,j.context,COALESCE(j.idempotency_key,''),
		s.instrument,s.granularity,s.event,s.payload->>'$.engineStrategy.id',
		s.payload->>'$.engineStrategy.name',s.payload->>'$.engineStrategy.dbVersion',
		s.payload->'sentinel',g.verdict
		FROM ledger_journal j
		LEFT JOIN snapshots s ON j.action='decision' AND s.idem_key=j.idempotency_key
			AND json_type(j.context,'$.snapshotId')='integer' AND s.id=j.context->>'snapshotId'
		LEFT JOIN signals g ON s.event='flip' AND g.instrument=s.instrument AND g.granularity=s.granularity
			AND g.kind='supertrend-flip' AND g.time=substr(s.payload->>'asOf',1,26)||'Z'
		WHERE j.action IN ('decision','halt','reset','skip') ORDER BY j.id DESC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	audit := []Entry{}
	var gate Gate
	// Halts and resets consume the audit window but never the decision window.
	decisions := 0
	// The booking stores a skip after its decision, so this loop reads the skip first. A skip consumes no window.
	skips := map[string]*string{}
	for scanned := 0; ; {
		wantAudit := len(audit) < 50 && scanned < 20000
		wantGate := gate.Checked < 10 && decisions < 2000
		if (!wantAudit && !wantGate) || !rows.Next() {
			break
		}
		var e Entry
		var at time.Time
		var key string
		var raw, news, verdict *string
		if err := rows.Scan(&e.ID, &at, &e.Action, &e.Reason, &raw, &key, &e.Instrument, &e.Granularity, &e.Event, &e.StrategyID, &e.StrategyName, &e.StrategyDBVersion, &news, &verdict); err != nil {
			return nil, nil, err
		}
		if e.Action == "skip" {
			key = strings.TrimSuffix(strings.TrimSuffix(key, ":open"), ":skip")
			if skips[key] == nil { // the newest skip wins
				skips[key] = e.Reason
			}
			continue
		}
		scanned++
		e.At = at.Format(marketdata.EngineTime)
		e.ToolTrace = []any{}
		if e.Action == "decision" {
			decisions++
			if e.Instrument == nil || *e.Instrument != instrument || *e.Granularity != gran {
				continue
			}
			var detail struct {
				Proposal *domain.Decision
				Outcome  string
			}
			if err := json.Unmarshal([]byte(*raw), &detail); err != nil {
				return nil, nil, err
			}
			e.Decision = detail.Proposal
			e.Skip = skips[key]
			if news != nil {
				e.News = json.RawMessage(*news)
			}
			if wantGate && verdict != nil {
				gate.compare(*verdict, e.Decision, detail.Outcome)
			}
			if strategyID > 0 && (e.StrategyID == nil || *e.StrategyID != strategyID) {
				continue
			}
		}
		if wantAudit {
			audit = append(audit, e)
		}
	}
	if gate.Checked < 10 {
		return audit, nil, rows.Err()
	}
	return audit, &gate, rows.Err()
}

func (g *Gate) compare(verdict string, p *domain.Decision, outcome string) {
	if p == nil || outcome == "failed" || verdict != "alert" && verdict != "suppress" ||
		strings.HasPrefix(p.Reasoning, "no budget") || p.Action == "hold" && strings.HasPrefix(p.Reasoning, "fail-safe hold:") {
		return
	}
	if !(p.Action == "open" || p.Action == "hold" && outcome == "successful") {
		return
	}
	g.Checked++
	if (p.Action == "open") != (verdict == "alert") {
		g.Disagreements++
	}
}

func axisExpectancy(ctx context.Context, d *sql.Tx, instrument, gran string, candles []marketdata.Candle) (map[string]map[string]Bucket, error) {
	rows, err := d.QueryContext(ctx, `WITH flips AS (
		SELECT instrument,granularity,time,signal,price FROM signals
		WHERE instrument=? AND granularity=? AND kind='supertrend-flip' ORDER BY time DESC LIMIT 100000)
		SELECT f.time,f.signal,f.price,s.snapshot FROM flips f
		JOIN signal_snapshots s USING(instrument,granularity,time)
		WHERE f.price IS NOT NULL AND f.price!=0 ORDER BY f.time`, instrument, gran)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]map[string]Bucket
	for rows.Next() {
		var at time.Time
		var side string
		var price float64
		var raw []byte
		if err := rows.Scan(&at, &side, &price, &raw); err != nil {
			return nil, err
		}
		i := sort.Search(len(candles), func(i int) bool { return candles[i].Time.After(at) }) + 5
		if i >= len(candles) {
			continue
		}
		move := (candles[i].Close - price) / price * 100
		if side != "buy" {
			move = -move
		}
		var snap struct {
			Axes map[string]json.RawMessage
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			continue // Legacy imports can preserve malformed snapshot text as a JSON string.
		}
		outcome := indicator.ToFixed(move, 3)
		for axis, value := range snap.Axes {
			var data struct{ Verdict string }
			if err := json.Unmarshal(value, &data); err != nil || data.Verdict == "" {
				continue
			}
			if out == nil {
				out = make(map[string]map[string]Bucket)
			}
			if out[axis] == nil {
				out[axis] = make(map[string]Bucket)
			}
			b := out[axis][data.Verdict]
			b.Signals++
			b.total += outcome
			out[axis][data.Verdict] = b
		}
	}
	for _, buckets := range out {
		for verdict, b := range buckets {
			b.ExpectancyPct = finitePct(jsRound(b.total/float64(b.Signals)*10000) / 10000)
			buckets[verdict] = b
		}
	}
	return out, rows.Err()
}
