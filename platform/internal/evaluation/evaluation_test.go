package evaluation

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

var start = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func bar(i int) time.Time { return start.Add(time.Duration(i) * 5 * time.Minute) }
func stamp(i int) string  { return bar(i).Format(marketdata.EngineTime) }

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func report(t *testing.T, d *sql.DB, id int64) Report {
	t.Helper()
	r, err := Read(t.Context(), d, "X", "M5", id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Frozen outputs from scripts/evaluation.mjs (including transportScoreboard)
// and scripts/axis-snapshot.mjs on equivalent disposable Node rows.
func TestNodeParity(t *testing.T) {
	raw, err := os.ReadFile("testdata/node.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	check := func(name string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var got any
		expected, ok := want[name]
		if json.Unmarshal(b, &got) != nil || !ok || !reflect.DeepEqual(got, expected) {
			t.Errorf("%s got %s want %v", name, b, expected)
		}
	}
	check("tradeMetrics", tradeMetrics([]float64{5, -12, 0, 3, -4}, 100))
	var trades []trade
	for i, pnl := range []float64{5, 4, -8, 0} {
		tr := trade{entry: stamp(i), close: stamp(i + 1), realized: pnl}
		if i < 3 {
			tr.Strategy = Strategy{ID: new(int64(7)), Name: new("A"), DBVersion: new(1 + i%2)}
		}
		trades = append(trades, tr)
	}
	check("strategyScoreboard", strategyScoreboard(trades, 100))

	d := testutil.DB(t)
	var bars []indicator.Candle
	for i := range 60 {
		c := float64(100 + 2*min(i%24, 24-i%24))
		bars = append(bars, indicator.Candle{Time: stamp(i), Open: c, High: c + 1, Low: c - 1, Close: c})
		exec(t, d, "INSERT INTO candles VALUES('X','M5',?, ?,?,?,?,0)", db.TS(bar(i)), c, c+1, c-1, c)
	}
	b, err := baselines(bars, "M5", bar(23).Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	check("baselines", b)
	if last, err := baselines(bars, "M5", bar(60)); err != nil || last == nil {
		t.Fatalf("end boundary: %v %v", last, err)
	}
	if after, err := baselines(bars, "M5", bar(60).Add(time.Second)); err != nil || after != nil {
		t.Fatalf("outside history: %v %v", after, err)
	}
	for _, i := range []int{59, 1, 2} {
		side, verdict := "buy", "strong"
		if i == 59 {
			verdict = "pending"
		}
		if i == 2 {
			side = "sell"
		}
		exec(t, d, "INSERT INTO signals(instrument,granularity,time,kind,signal,price,verdict) VALUES('X','M5',?,'supertrend-flip',?,?,'alert')", db.TS(bar(i)), side, bars[i].Close)
		exec(t, d, `INSERT INTO signal_snapshots(instrument,granularity,time,schema_version,snapshot) VALUES('X','M5',?,1,?)`, db.TS(bar(i)), fmt.Sprintf(`{"axes":{"trend":{"verdict":%q},"other":{"verdict":null}}}`, verdict))
		if i == 59 {
			check("unresolved", report(t, d, 0).AxisExpectancy)
		}
	}
	check("axisExpectancy", report(t, d, 0).AxisExpectancy)
	exec(t, d, `UPDATE signal_snapshots SET snapshot='{"axes":{"trend":{"verdict":"strong"},"other":false}}' WHERE time=?`, db.TS(bar(1)))
	check("axisExpectancy", report(t, d, 0).AxisExpectancy)
	// Legacy imports preserve malformed snapshot text as a JSON string.
	exec(t, d, "INSERT INTO signals(instrument,granularity,time,kind,signal,price) VALUES('X','M5',?,'supertrend-flip','buy',100)", db.TS(bar(3)))
	exec(t, d, `INSERT INTO signal_snapshots(instrument,granularity,time,schema_version,snapshot) VALUES('X','M5',?,1,'"broken {"')`, db.TS(bar(3)))
	check("axisExpectancy", report(t, d, 0).AxisExpectancy)
	for i := range 2 {
		exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,'X','M5','flip','engine',?,'test')`, fmt.Sprint(i), fmt.Sprintf(`{"engineStrategy":{"id":%d}}`, 7+i))
		exec(t, d, `INSERT INTO ledger_journal(at,action,reason,context,idempotency_key) VALUES(?,'decision','ok',?,?)`, db.TS(start), fmt.Sprintf(`{"snapshotId":%d,"proposal":{"action":"hold"}}`, i+1), fmt.Sprint(i))
	}
	for _, action := range []string{"halt", "reset"} {
		exec(t, d, "INSERT INTO ledger_journal(at,action,reason) VALUES(?,?,'ok')", db.TS(start), action)
	}
	check("decisionAudit", report(t, d, 7).Audit)
	for i := range 10 {
		key := fmt.Sprintf("gate-%d", i)
		exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,'X','M5','flip','engine',?,'test')`, key, fmt.Sprintf(`{"asOf":%q}`, stamp(1)))
		exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?,'decision',?,?)`, db.TS(start), fmt.Sprintf(`{"snapshotId":%d,"proposal":{"action":%q}}`, i+3, []string{"hold", "open"}[i%2]), key)
		if i == 8 {
			check("insufficient", report(t, d, 0).GateDisagreement)
		}
	}
	check("gateDisagreement", report(t, d, 0).GateDisagreement)
	exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES('failed','X','M5','flip','engine',?,'test')`, fmt.Sprintf(`{"asOf":%q,"sentinel":{"headlines":[]}}`, stamp(1)))
	exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?,'decision','{"snapshotId":13,"outcome":"failed","proposal":{"action":"hold"}}','failed')`, db.TS(start))
	r := report(t, d, 0)
	check("gateDisagreement", r.GateDisagreement)
	if string(r.Audit[0].News) != `{"headlines":[]}` || !r.NewestCandle.Equal(bar(59)) {
		t.Fatalf("missing context: %+v", r)
	}
	exec(t, d, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<51)
 INSERT INTO ledger_journal(at,action) SELECT ?,'halt' FROM seq`, db.TS(start))
	r = report(t, d, 0)
	if len(r.Audit) != 50 || r.Audit[49].Action != "halt" {
		t.Fatal("expected latest 50 matching entries")
	}
	check("gateDisagreement", r.GateDisagreement)
}

func TestZeroPriceFlip(t *testing.T) {
	d := testutil.DB(t)
	for i := range 20 {
		price := 100
		if i == 12 {
			price = 0
		}
		exec(t, d, "INSERT INTO candles VALUES('X','M5',?1,?2,?2,?2,?2,0)", db.TS(bar(i)), price)
	}
	raw, err := json.Marshal(report(t, d, 0))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Baselines struct{ FlipFollowing map[string]any }
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	flip := result.Baselines.FlipFollowing
	if total, ok := flip["totalReturnPct"]; !ok || total != nil || flip["trades"] != float64(2) {
		t.Fatalf("zero entry should give null total on a closed flip: %v", flip)
	}
}

func TestPaperJournal(t *testing.T) {
	d := testutil.DB(t)
	ctx := t.Context()
	exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES('key','X','M5','bar','engine','{"engineStrategy":{"name":"A","dbVersion":2,"version":"abcd1234"}}','test')`)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	proposal := domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 90, Reasoning: "test"}
	if err := ledger.JournalDecision(ctx, tx, "key", 1, proposal, ledger.DecisionSuccessful, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?1,'decision','{"snapshotId":1,"proposal":{"action":"hold"}}','wrong'),(?1,'decision','{"snapshotId":2,"proposal":{"action":"hold"}}','key')`, db.TS(start))
	exec(t, d, "CREATE TABLE bot_trades(realized); INSERT INTO bot_trades VALUES(999)")
	r := report(t, d, 0)
	if len(r.Scoreboard) != 0 || len(r.Audit) != 1 || !reflect.DeepEqual(r.Audit[0].Decision, &proposal) || r.Audit[0].StrategyName == nil || *r.Audit[0].StrategyName != "A" || r.Audit[0].StrategyID != nil || len(report(t, d, 2).Audit) != 0 {
		t.Fatalf("proposal: %+v", r)
	}
	if err := ledger.Seed(ctx, d, 500, start); err != nil {
		t.Fatal(err)
	}
	id, err := ledger.Open(ctx, d, "open", ledger.OpenInput{Instrument: "X", Side: "long", Notional: 100, Price: 100, Leverage: 1, Stop: 90}, start)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(ctx, d, "close", id, 105, "test", bar(1)); err != nil {
		t.Fatal(err)
	}
	board := report(t, d, 2).Scoreboard
	if len(board) != 1 || board[0].Strategy != (Strategy{}) || board[0].Trades != 1 || board[0].TotalRealized != 5 || board[0].EquityCurve[0] != 500 {
		t.Fatalf("board: %+v", board)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(ctx, d, "X", "M5", 0); err == nil {
		t.Fatal("closed database returned an empty report")
	}
}

func TestGateExclusions(t *testing.T) {
	var g Gate
	g.compare("alert", &domain.Decision{Action: "close"})
	g.compare("alert", &domain.Decision{Action: "hold", Reasoning: "no budget left"})
	g.compare("alert", &domain.Decision{Action: "hold", Reasoning: "fail-safe hold: invalid"})
	g.compare("backfill", &domain.Decision{Action: "open"})
	g.compare("suppress", &domain.Decision{Action: "open"})
	g.compare("suppress", &domain.Decision{Action: "hold"})
	if g != (Gate{Checked: 2, Disagreements: 1}) {
		t.Fatalf("gate: %+v", g)
	}
}
