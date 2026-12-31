package evaluation

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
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
	var scores []Score
	for _, row := range strategyScoreboard(trades, 100) {
		scores = append(scores, row.Score)
	}
	check("strategyScoreboard", scores)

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
		exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?,'decision',?,?)`, db.TS(start), fmt.Sprintf(`{"snapshotId":%d,"outcome":"successful","proposal":{"action":%q}}`, i+3, []string{"hold", "open"}[i%2]), key)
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
	exec(t, d, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<20000)
 INSERT INTO ledger_journal(at,action) SELECT ?,CASE i%2 WHEN 1 THEN 'halt' ELSE 'reset' END FROM seq`, db.TS(start))
	r = report(t, d, 0)
	if len(r.Audit) != 50 || r.Audit[0].Action != "reset" || r.Audit[49].Action != "halt" {
		t.Fatal("expected latest 50 matching entries")
	}
	check("gateDisagreement", r.GateDisagreement)
	const unmatched = `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO ledger_journal(at,action,context) SELECT ?,'decision','{}' FROM seq`
	exec(t, d, unmatched, 2000, db.TS(start))
	r = report(t, d, 0)
	if r.GateDisagreement != nil || len(r.Audit) != 50 {
		t.Fatal("only the gate window should be exhausted")
	}
	exec(t, d, unmatched, 18000, db.TS(start))
	if len(report(t, d, 0).Audit) != 0 {
		t.Fatal("audit exceeded its 20000-row window")
	}
}

func TestGateThreshold(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		want         *Gate
	}{
		{"successful hold", `{"proposal":{"action":"hold"},"outcome":"successful"}`, &Gate{10, 1}},
		{"untagged open", `{"proposal":{"action":"open"}}`, &Gate{10, 0}},
		{"untagged hold", `{"proposal":{"action":"hold","reasoning":"model timeout"}}`, nil},
		{"failed hold", `{"proposal":{"action":"hold"},"outcome":"failed"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testutil.DB(t)
			exec(t, d, `INSERT INTO signals(instrument,granularity,time,kind,signal,price,verdict) VALUES('X','M5',?,'supertrend-flip','buy',100,'alert')`, db.TS(start))
			for i := range 10 {
				detail := `{"proposal":{"action":"open"}}`
				if i == 0 {
					detail = tc.detail
				}
				exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,'X','M5','flip','engine',?,'test')`, fmt.Sprint(i), fmt.Sprintf(`{"asOf":%q}`, stamp(0)))
				exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?,'decision',json_set(?,'$.snapshotId',?),?)`, db.TS(start), detail, i+1, fmt.Sprint(i))
			}
			r := report(t, d, 0)
			if !reflect.DeepEqual(r.GateDisagreement, tc.want) || len(r.Audit) != 10 || r.Audit[9].Decision == nil {
				t.Fatalf("gate=%+v want %+v, audit entries=%d", r.GateDisagreement, tc.want, len(r.Audit))
			}
		})
	}
}

func TestFinitePct(t *testing.T) {
	if v := finitePct(1); v == nil || *v != 1 {
		t.Fatal("expected 1 percent")
	}
	for _, v := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		if finitePct(v) != nil {
			t.Errorf("expected null for %v", v)
		}
	}
}

func TestOverflowingPercentages(t *testing.T) {
	d := testutil.DB(t)
	for i := range 20 {
		price := 1.0
		if i == 0 {
			price = 1e-305
		}
		exec(t, d, "INSERT INTO candles VALUES('X','M5',?1,?2,?2,?2,?2,0)", db.TS(bar(i)), price)
	}
	for i, verdict := range []string{"up", "down", "both", "both", "finite"} {
		side, price := "buy", 1e-308
		if i%2 == 1 {
			side = "sell"
		}
		if verdict == "finite" {
			price = 0.5
		}
		exec(t, d, "INSERT INTO signals(instrument,granularity,time,kind,signal,price) VALUES('X','M5',?,'supertrend-flip',?,?)", db.TS(bar(i)), side, price)
		exec(t, d, `INSERT INTO signal_snapshots(instrument,granularity,time,schema_version,snapshot) VALUES('X','M5',?,1,?)`, db.TS(bar(i)), fmt.Sprintf(`{"axes":{"trend":{"verdict":%q}}}`, verdict))
	}
	raw, err := json.Marshal(report(t, d, 0))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Baselines      struct{ BuyAndHold map[string]any }
		AxisExpectancy map[string]map[string]map[string]any
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if v, ok := result.Baselines.BuyAndHold["totalReturnPct"]; !ok || v != nil {
		t.Fatalf("overflowing buy and hold: %s", raw)
	}
	want := map[string]map[string]any{
		"up":     {"signals": 1.0, "expectancyPct": nil},
		"down":   {"signals": 1.0, "expectancyPct": nil},
		"both":   {"signals": 2.0, "expectancyPct": nil},
		"finite": {"signals": 1.0, "expectancyPct": 100.0},
	}
	if !reflect.DeepEqual(result.AxisExpectancy["trend"], want) {
		t.Fatalf("unexpected buckets: %s", raw)
	}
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
	if err := ledger.JournalDecision(ctx, tx, "key", 1, proposal, nil, ledger.DecisionSuccessful, true); err != nil {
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

// bookBar stores bar i, records decision p for it under the strategy version and books it with a spread of 1.
func bookBar(t *testing.T, d *sql.DB, i int, price float64, version int, p domain.Decision) {
	t.Helper()
	bookPair(t, d, "X", "M5", i, price, version, p, 0)
}

// bookPair is bookBar for any pair, with a maximum of positions when maxPositions is not 0.
func bookPair(t *testing.T, d *sql.DB, instrument, gran string, i int, price float64, version int, p domain.Decision, maxPositions int) {
	t.Helper()
	ctx, s := t.Context(), queue.NewDB(d)
	testutil.StoreSettings(t, d, map[string]any{"watchers": "X|M5"})
	exec(t, d, "INSERT INTO candles VALUES(?1,?2,?3,?4,?4,?4,?4,0)", instrument, gran, db.TS(bar(i)), price)
	raw := fmt.Sprintf(`{"instrument":%q,"granularity":%q,"event":"bar","envelopeVersion":1,"contextStatus":"missing","asOf":%q,"close":%v,
		"engineStrategy":{"name":"A","dbVersion":%d,"version":"abcd1234"}}`, instrument, gran, stamp(i), price, version)
	in, err := queue.PreparePaperDecision([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordDecision(ctx, in.IdemKey, in.Payload, p); err != nil {
		t.Fatal(err)
	}
	if err := s.BookPaperDecision(ctx, instrument, gran, bar(i), queue.PaperTerms{Leverage: 10, Spread: 1, MaxPositions: maxPositions}); err != nil {
		t.Fatal(err)
	}
}

func seeded(t *testing.T) *sql.DB {
	t.Helper()
	d := testutil.DB(t)
	if err := ledger.Seed(t.Context(), d, 1000, start); err != nil {
		t.Fatal(err)
	}
	return d
}

func near(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }

// auditSkips returns the JSON field skip of each entry, newest first. An entry without the field gives "none".
func auditSkips(t *testing.T, d *sql.DB, instrument, gran string) []any {
	t.Helper()
	r, err := Read(t.Context(), d, instrument, gran, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(r.Audit)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	skips := []any{}
	for _, e := range entries {
		if e["action"] != "decision" {
			t.Fatalf("want only decisions: %s", raw)
		}
		skip, ok := e["skip"]
		if !ok {
			skip = "none"
		}
		skips = append(skips, skip)
	}
	return skips
}

func TestARefusedDecisionShowsItsReason(t *testing.T) {
	d := seeded(t)
	long := domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 91}
	wrongStop := domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 110}
	closing := func(id int64) domain.Decision { return domain.Decision{Action: "close", PositionID: id} }
	bookBar(t, d, 0, 100, 1, long)
	bookPair(t, d, "X", "M5", 1, 100, 1, long, 1)
	bookBar(t, d, 2, 100, 1, wrongStop)
	bookBar(t, d, 3, 100, 1, closing(97))
	// The same bar of another instrument and of another timeframe, each with its own skip.
	bookPair(t, d, "Y", "M5", 3, 100, 1, closing(98), 0)
	bookBar(t, d, 4, 100, 1, domain.Hold("wait"))
	bookPair(t, d, "X", "M15", 3, 100, 1, closing(99), 0)
	for _, c := range []struct {
		instrument, gran string
		want             []any
	}{
		{"X", "M5", []any{"none", "close target 97 is no position of the combo",
			"stop and target must be on the loss and profit side of the price", "max 1 concurrent positions", "none"}},
		{"Y", "M5", []any{"close target 98 is no position of the combo"}},
		{"X", "M15", []any{"close target 99 is no position of the combo"}},
	} {
		if got := auditSkips(t, d, c.instrument, c.gran); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s %s: got %q, want %q", c.instrument, c.gran, got, c.want)
		}
	}
}

// refuse stores a decision of X M5 under key and a skip of it with the reason.
func refuse(t *testing.T, d *sql.DB, key, reason string) {
	t.Helper()
	exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,'X','M5','bar','engine','{}','test')`, key)
	exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key)
		SELECT ?,'decision',json_object('snapshotId',id,'proposal',json('{"action":"open"}')),idem_key FROM snapshots WHERE idem_key=?`, db.TS(start), key)
	exec(t, d, "INSERT INTO ledger_journal(at,action,reason,idempotency_key) VALUES(?,'skip',?,?)", db.TS(start), reason, key+":open")
}

func TestSkipsTakeNoPlaceInTheEntries(t *testing.T) {
	d := testutil.DB(t)
	var want []any
	for i := range 51 {
		reason := fmt.Sprintf("reason %d", i)
		refuse(t, d, fmt.Sprintf("key-%d", i), reason)
		if i > 0 {
			want = append([]any{reason}, want...)
		}
	}
	if got := auditSkips(t, d, "X", "M5"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSkipsTakeNoPlaceInTheWindow(t *testing.T) {
	d := testutil.DB(t)
	refuse(t, d, "key", "older")
	exec(t, d, "INSERT INTO ledger_journal(at,action,reason,idempotency_key) VALUES(?,'skip','newest','key:skip')", db.TS(start))
	exec(t, d, "INSERT INTO ledger_journal(at,action,reason) VALUES(?,'skip','without a key')", db.TS(start))
	exec(t, d, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<19999)
		INSERT INTO ledger_journal(at,action,context) SELECT ?,'decision','{}' FROM seq`, db.TS(start))
	if got := auditSkips(t, d, "X", "M5"); !reflect.DeepEqual(got, []any{"newest"}) {
		t.Fatalf("decision in row 20000: %q", got)
	}
	exec(t, d, "INSERT INTO ledger_journal(at,action,context) VALUES(?,'decision','{}')", db.TS(start))
	if got := auditSkips(t, d, "X", "M5"); len(got) != 0 {
		t.Fatalf("decision in row 20001: %q", got)
	}
}

func TestSkipsTakeNoPlaceInTheComparison(t *testing.T) {
	d := testutil.DB(t)
	exec(t, d, `INSERT INTO signals(instrument,granularity,time,kind,signal,price,verdict) VALUES('X','M5',?,'supertrend-flip','buy',100,'alert')`, db.TS(start))
	for i := range 10 {
		exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES(?,'X','M5','flip','engine',?,'test')`, fmt.Sprint(i), fmt.Sprintf(`{"asOf":%q}`, stamp(0)))
		exec(t, d, `INSERT INTO ledger_journal(at,action,context,idempotency_key) VALUES(?,'decision',json_object('snapshotId',?,'proposal',json('{"action":"open"}')),?)`, db.TS(start), i+1, fmt.Sprint(i))
	}
	want := &Gate{Checked: 10}
	if got := report(t, d, 0).GateDisagreement; !reflect.DeepEqual(got, want) {
		t.Fatalf("without skips: %+v", got)
	}
	exec(t, d, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<2000)
		INSERT INTO ledger_journal(at,action,reason,idempotency_key) SELECT ?,'skip','test','other-'||i||':open' FROM seq`, db.TS(start))
	if got := report(t, d, 0).GateDisagreement; !reflect.DeepEqual(got, want) {
		t.Fatalf("with 2000 newer skips: %+v", got)
	}
}

func TestScorecardFollowsTheDecisionThatOpened(t *testing.T) {
	d := seeded(t)
	long := domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 91}
	short := domain.Decision{Action: "open", Side: "short", Notional: 100, Stop: 109}
	closing := func(id int64) domain.Decision { return domain.Decision{Action: "close", PositionID: id} }
	bookBar(t, d, 0, 100, 1, long) // 1 unit at 101, risk 10
	bookBar(t, d, 1, 106, 2, closing(1))
	bookBar(t, d, 2, 100, 1, short) // 1 unit at 99, risk 10
	bookBar(t, d, 3, 102, 2, closing(2))
	bookBar(t, d, 288, 100, 2, long)
	bookBar(t, d, 289, 97, 1, closing(3))

	board := report(t, d, 0).Scoreboard
	if len(board) != 2 {
		t.Fatalf("want one row per version: %+v", board)
	}
	for i, want := range []struct {
		trades, days    int
		realized, meanR float64
	}{
		{2, 1, 5 - 3, (0.5 - 0.3) / 2}, // long win and short loss on one day
		{1, 1, -4, -0.4},
	} {
		row := board[i]
		if row.Name == nil || *row.Name != "A" || row.DBVersion == nil || *row.DBVersion != i+1 || row.Version == nil || *row.Version != "abcd1234" ||
			row.Trades != want.trades || row.Days != want.days || row.TotalRealized != want.realized || !near(row.MeanR, want.meanR) {
			t.Errorf("version %d: %+v, meanR %v", i+1, row, row.MeanR)
		}
	}

	bookBar(t, d, 576, 100, 1, short)
	bookBar(t, d, 577, 94, 1, closing(4)) // short win: 5 of 10 at risk
	if row := report(t, d, 0).Scoreboard[0]; row.Trades != 3 || row.Days != 2 || !near(row.MeanR, (0.5-0.3+0.5)/3) {
		t.Errorf("second entry day: %+v, meanR %v", row, row.MeanR)
	}
}

func TestScorecardCountsAPartialCloseForTheOpen(t *testing.T) {
	d := seeded(t)
	bookBar(t, d, 0, 100, 1, domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 91})
	if _, err := ledger.ClosePartial(t.Context(), d, "partial", 1, 0.25, 111, "test", bar(1)); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Close(t.Context(), d, "rest", 1, 96, "test", bar(2)); err != nil {
		t.Fatal(err)
	}
	board := report(t, d, 0).Scoreboard
	// The parts realize 2.5 of 2.5 and -3.75 of 7.5 at risk.
	if len(board) != 1 || board[0].Name == nil || board[0].Trades != 2 || board[0].Days != 1 || !near(board[0].MeanR, (1-0.5)/2) {
		t.Fatalf("board: %+v", board)
	}
}

func TestBotAndScorecardRestartAtTheBalanceReset(t *testing.T) {
	ctx, d := t.Context(), seeded(t)
	long := domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 91}
	closing := func(id int64) domain.Decision { return domain.Decision{Action: "close", PositionID: id} }
	count := func(q string, want int) {
		t.Helper()
		var n int
		if err := d.QueryRowContext(ctx, q).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: %d, want %d, %v", q, n, want, err)
		}
	}
	bookBar(t, d, 0, 100, 1, long)
	bookBar(t, d, 1, 106, 1, closing(1))
	bookBar(t, d, 2, 100, 1, long)
	if board := report(t, d, 0).Scoreboard; len(board) != 1 || board[0].Trades != 1 {
		t.Fatalf("before the reset: %+v", board)
	}
	if err := ledger.ResetBalance(ctx, d, "reset", bar(3)); err != nil {
		t.Fatal(err)
	}
	if board := report(t, d, 0).Scoreboard; len(board) != 0 {
		t.Fatalf("after the reset: %+v", board)
	}

	// The next bar settles, and its close decision targets the position that the reset closed.
	bookBar(t, d, 3, 103, 1, closing(2))
	count(`SELECT count(*) FROM ledger_trades`, 2)
	count(`SELECT count(*) FROM ledger_requests WHERE op='mark'`, 4)
	bookBar(t, d, 4, 100, 2, long)
	count(`SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL`, 1)
	bookBar(t, d, 5, 106, 2, closing(3))
	board := report(t, d, 0).Scoreboard
	if len(board) != 1 || *board[0].DBVersion != 2 || board[0].Trades != 1 || board[0].TotalRealized != 5 ||
		board[0].EquityCurve[0] != 1000 || !near(board[0].MeanR, 0.5) {
		t.Fatalf("trades after the reset: %+v", board)
	}
}

func TestScorecardKeepsUnprovenTradesUnattributed(t *testing.T) {
	ctx := t.Context()
	d := seeded(t)
	hold := domain.Hold("wait")
	bookBar(t, d, 0, 100, 1, hold)
	key := queue.PaperDecisionKey("X", "M5", bar(0))
	exec(t, d, `INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest) VALUES
		('hash-only','X','M5','bar','engine','{"engineStrategy":{"version":"abcd1234"}}','test')`)
	in := ledger.OpenInput{Instrument: "X", Side: "long", Notional: 100, Price: 100, Leverage: 10, Stop: 90}
	for i, open := range []string{"manual", key, key + ":skip", "no-snapshot:open", "hash-only:open", key + ":open"} {
		id, err := ledger.Open(ctx, d, open, in, bar(1))
		if err != nil {
			t.Fatal(err)
		}
		if open == key+":open" {
			// An imported position has an import row in place of the open row.
			exec(t, d, "UPDATE ledger_journal SET action='import' WHERE action='open' AND position_id=?", id)
		}
		if err := ledger.Close(ctx, d, fmt.Sprint("close", i), id, 105, "test", bar(2)); err != nil {
			t.Fatal(err)
		}
	}
	board := report(t, d, 0).Scoreboard
	if len(board) != 1 || board[0].Strategy != (Strategy{}) || board[0].Trades != 6 || !near(board[0].MeanR, 0.5) {
		t.Fatalf("board: %+v", board)
	}
}

func TestMeanRSkipsATradeWithoutAUsableStop(t *testing.T) {
	ctx := t.Context()
	d := seeded(t)
	in := ledger.OpenInput{Instrument: "X", Side: "long", Notional: 100, Price: 100, Leverage: 10, Stop: 90}
	for i, stop := range []float64{100, 0, 90} {
		id, err := ledger.Open(ctx, d, fmt.Sprint("open", i), in, bar(i))
		if err != nil {
			t.Fatal(err)
		}
		// The ledger refuses such a stop, so only a damaged row can hold it.
		exec(t, d, "UPDATE ledger_positions SET stop=? WHERE id=?", stop, id)
		if err := ledger.Close(ctx, d, fmt.Sprint("close", i), id, 105, "test", bar(i+1)); err != nil {
			t.Fatal(err)
		}
		row := report(t, d, 0).Scoreboard[0]
		if stop != 90 && row.MeanR != nil || stop == 90 && !near(row.MeanR, 0.5) || row.Trades != i+1 {
			t.Fatalf("stop %v: %+v, meanR %v", stop, row, row.MeanR)
		}
	}
}

func TestHaltBetweenReportReads(t *testing.T) {
	d := testutil.DB(t)
	ctx := t.Context()
	if err := ledger.Seed(ctx, d, 500, start); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Open(ctx, d, "open", ledger.OpenInput{Instrument: "X", Side: "long", Notional: 100, Price: 100, Leverage: 1, Stop: 90}, start); err != nil {
		t.Fatal(err)
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	board, err := readTrades(ctx, tx)
	if err != nil || len(board) != 0 {
		t.Fatalf("before halt: %+v %v", board, err)
	}
	// The transaction pins one connection, so Halt uses a second one.
	if err := ledger.Halt(ctx, d, "halt", "test", bar(1)); err != nil {
		t.Fatal(err)
	}
	audit, _, err := readJournal(ctx, tx, "X", "M5", 0)
	if err != nil || len(audit) != 0 {
		t.Fatalf("halt leaked into earlier snapshot: %+v %v", audit, err)
	}
	r := report(t, d, 0)
	if len(r.Scoreboard) != 1 || len(r.Audit) != 1 || r.Audit[0].Action != "halt" {
		t.Fatalf("after halt: %+v", r)
	}
}

func TestGateExclusions(t *testing.T) {
	var g Gate
	g.compare("alert", &domain.Decision{Action: "close"}, "successful")
	g.compare("alert", &domain.Decision{Action: "hold", Reasoning: "no budget left"}, "successful")
	g.compare("alert", &domain.Decision{Action: "hold", Reasoning: "fail-safe hold: invalid"}, "successful")
	g.compare("backfill", &domain.Decision{Action: "open"}, "")
	if g != (Gate{}) {
		t.Fatalf("excluded decisions count: %+v", g)
	}
	// a model can write the fail-safe text into an accepted trade, which still counts
	g.compare("alert", &domain.Decision{Action: "open", Reasoning: "fail-safe hold: x"}, "successful")
	if g != (Gate{Checked: 1}) {
		t.Fatalf("an accepted trade with the fail-safe text does not count: %+v", g)
	}
	g.compare("suppress", &domain.Decision{Action: "open"}, "")
	g.compare("suppress", &domain.Decision{Action: "hold"}, "successful")
	if g != (Gate{Checked: 3, Disagreements: 1}) {
		t.Fatalf("gate: %+v", g)
	}
}
