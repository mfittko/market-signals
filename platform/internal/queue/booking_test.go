package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

type haltStub []alert.Event

func (*haltStub) Name() string { return alert.PushoverName }
func (s *haltStub) Send(_ context.Context, e alert.Event) error {
	*s = append(*s, e)
	return nil
}

func TestPaperDrawdownHaltAndReset(t *testing.T) {
	// test/golden/portfolio.json killswitch-and-halt-reset, scaled to a 1000 book.
	ctx := t.Context()
	s := bookingStore(t)
	_, _, err := settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true}, nil)
	must(t, err)
	entry := domain.Decision{Action: "open", Side: "long", Notional: 5000, Stop: 90}
	apply := func(at time.Time) error {
		return s.BookPaperDecision(ctx, "WTICO/USD", "M5", at, PaperTerms{Leverage: 10})
	}
	bar := func(i, price int, d domain.Decision) time.Time {
		return recordBar(t, s, i, price, 94, d, ledger.DecisionSuccessful)
	}
	must(t, apply(bar(0, 100, entry)))
	for i, price := range []int{97, 96} { // 15%, then exactly 20%
		must(t, apply(bar(i+1, price, domain.Hold("wait"))))
		if count(t, s, "SELECT halted FROM ledger_account") != 0 || count(t, s, "SELECT count(*) FROM alert_deliveries") != 0 {
			t.Fatalf("premature halt at %d", price)
		}
	}
	breach := bar(3, 95, entry)
	must(t, apply(breach))
	s, _ = reopenBook(t, s)
	must(t, apply(breach))
	must(t, apply(bar(4, 95, domain.Decision{Action: "close", PositionID: 1})))
	if count(t, s, "SELECT halted FROM ledger_account") != 1 || count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='halt'") != 1 {
		t.Fatal("expected one drawdown halt at 25%")
	}
	_, err = ledger.Open(ctx, s.DB, "blocked", ledger.OpenInput{Instrument: "WTI", Price: 100, Side: "long", Notional: 1, Leverage: 10, Stop: 90}, breach)
	if !errors.Is(err, ledger.ErrHalted) {
		t.Fatalf("new entry: %v", err)
	}
	var sent haltStub
	dispatch := alert.Dispatcher{DB: s.DB, Adapters: []alert.Adapter{&sent}, Log: slog.Default(), Now: func() time.Time { return breach.Add(10 * time.Minute) }}
	exec(t, s, "UPDATE alert_deliveries SET next_attempt_at=?", db.TS(breach))
	for range 2 {
		must(t, dispatch.Tick(ctx))
	}
	if len(sent) != 1 || sent[0].ID() != "WTICO/USD|M5|2026-01-02T03:15:00Z|halt" || sent[0].Message != "bot halted — drawdown 25.0% (equity 750.00)" {
		t.Fatalf("halt notices: %+v", sent)
	}
	must(t, ledger.ResetHalt(ctx, s.DB, "reset", breach.Add(10*time.Minute)))
	must(t, apply(breach))
	must(t, apply(bar(5, 95, domain.Hold("wait"))))
	if count(t, s, "SELECT count(*) FROM ledger_account WHERE NOT halted AND cash=500 AND peak_equity=750") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 || count(t, s, "SELECT count(*) FROM ledger_trades") != 0 {
		t.Fatal("reset changed the surviving book or retried a blocked decision")
	}
	must(t, apply(bar(6, 96, domain.Hold("wait"))))
	must(t, apply(bar(7, 95, domain.Hold("wait"))))
	must(t, ledger.ResetHalt(ctx, s.DB, "healthy", breach.Add(25*time.Minute)))
	if count(t, s, "SELECT peak_equity FROM ledger_account") != 800 || count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='reset'") != 1 {
		t.Fatal("healthy reset erased a new peak or logged another transition")
	}
}

func TestPaperConfiguredHaltRollsBackWithNotice(t *testing.T) {
	ctx := t.Context()
	s := bookingStore(t)
	_, _, err := settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{"PUSHOVER_ENABLED": true}, nil)
	must(t, err)
	terms := PaperTerms{Leverage: 10, KillSwitchDrawdownPct: 2}
	for i, price := range []int{100, 99, 98} {
		d := domain.Hold("wait")
		if i == 0 {
			d = bookingOpen
		}
		at := recordBar(t, s, i, price, 97, d, ledger.DecisionSuccessful)
		must(t, s.BookPaperDecision(ctx, "WTICO/USD", "M5", at, terms))
	}
	at := recordBar(t, s, 3, 97, 97, domain.Hold("wait"), ledger.DecisionSuccessful)
	exec(t, s, "CREATE TRIGGER interrupt BEFORE INSERT ON alert_deliveries BEGIN SELECT RAISE(ABORT,'interrupt'); END")
	if s.BookPaperDecision(ctx, "WTICO/USD", "M5", at, terms) == nil ||
		count(t, s, "SELECT halted FROM ledger_account") != 0 || count(t, s, "SELECT last_mark FROM ledger_positions") != 98 {
		t.Fatal("expected atomic rollback on notice failure at 3% drawdown")
	}
	s, _ = reopenBook(t, s)
	exec(t, s, "DROP TRIGGER interrupt")
	must(t, s.BookPaperDecision(ctx, "WTICO/USD", "M5", at, terms))
	if count(t, s, "SELECT halted FROM ledger_account") != 1 || count(t, s, "SELECT count(*) FROM alert_deliveries") != 1 {
		t.Fatal("expected a single halt and notice on retry")
	}
}

var bookingStart = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
var bookingOpen = domain.Decision{Action: "open", Side: "long", Notional: 1000, Stop: 95}
var bookingTerms = PaperTerms{Leverage: 10, Commission: 1}

func recordBar(t *testing.T, s *Store, i, price, low int, d domain.Decision, outcome ledger.DecisionOutcome) time.Time {
	t.Helper()
	at := bookingStart.Add(time.Duration(i) * 5 * time.Minute)
	exec(t, s, "INSERT INTO candles VALUES ('WTICO/USD','M5',?,100,110,?,?,NULL)", db.TS(at), low, price)
	raw := fmt.Sprintf(`{"asOf":%q,"close":%d,%s`, at.Format(time.RFC3339), price, decisionSnapshot[1:])
	in, err := PreparePaperDecision([]byte(raw))
	must(t, err)
	_, err = s.RecordDecisionOutcome(t.Context(), in.IdemKey, in.Payload, d, outcome)
	must(t, err)
	return at
}

func book(t *testing.T, s *Store, at time.Time) error {
	t.Helper()
	return s.BookPaperDecision(t.Context(), "WTICO/USD", "M5", at, bookingTerms)
}

func bookingStore(t *testing.T) *Store {
	t.Helper()
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("bot")))
	must(t, ledger.Seed(ctx, s.DB, 1000, bookingStart))
	watch(t, s, "WTICO/USD|M5")
	return s
}

// watch replaces the watched pairs.
func watch(t *testing.T, s *Store, pairs string) {
	t.Helper()
	_, _, err := settings.Write(t.Context(), s.DB, settings.FromAPI, map[string]any{"watchers": pairs}, nil)
	must(t, err)
}

func reopenBook(t *testing.T, s *Store) (*Store, string) {
	t.Helper()
	var path string
	must(t, s.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	must(t, s.DB.Close())
	d, err := db.Open(t.Context(), path)
	must(t, err)
	t.Cleanup(func() { d.Close() })
	return NewDB(d), path
}

func TestSettlePaperBarSharesBookingKeys(t *testing.T) {
	ctx := t.Context()
	s := bookingStore(t)
	terms := PaperTerms{Leverage: 10, KillSwitchDrawdownPct: 2}
	must(t, s.BookPaperDecision(ctx, "WTICO/USD", "M5", recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful), terms))
	// The stop at 95 fills on the next bar: equity 950 is a 5% drawdown from the peak of 1000.
	at := recordBar(t, s, 1, 96, 94, bookingOpen, ledger.DecisionSuccessful)
	for _, step := range []string{"settle", "book", "settle again"} {
		if step == "book" {
			must(t, s.BookPaperDecision(ctx, "WTICO/USD", "M5", at, terms))
			continue
		}
		halted, err := s.SettlePaperBar(ctx, "WTICO/USD", "M5", at, terms)
		if err != nil || !halted {
			t.Fatalf("%s: halted %v, %v", step, halted, err)
		}
	}
	mark := PaperDecisionKey("WTICO/USD", "M5", at) + ":mark"
	if count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='replay'") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='mark' AND idempotency_key=?", mark) != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='mark'") != 2 ||
		count(t, s, "SELECT count(*) FROM ledger_trades WHERE close_price=95") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_positions") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='halt'") != 1 {
		t.Fatal("the bar was settled twice or the halted account booked the open")
	}
}

func TestSettlePaperBarThenBookOpens(t *testing.T) {
	ctx := t.Context()
	s := bookingStore(t)
	terms := PaperTerms{Leverage: 10}
	must(t, s.BookPaperDecision(ctx, "WTICO/USD", "M5", recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful), terms))
	// The low of 98 stays above the stop at 95, so the account stays healthy.
	at := recordBar(t, s, 1, 101, 98, bookingOpen, ledger.DecisionSuccessful)
	halted, err := s.SettlePaperBar(ctx, "WTICO/USD", "M5", at, terms)
	if err != nil || halted {
		t.Fatalf("settle: halted %v, %v", halted, err)
	}
	replays := count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='replay'")
	must(t, s.BookPaperDecision(ctx, "WTICO/USD", "M5", at, terms))
	key := PaperDecisionKey("WTICO/USD", "M5", at)
	if replays != 1 || count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='replay'") != replays ||
		count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='mark' AND idempotency_key=?", key+":mark") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='open' AND idempotency_key=?", key+":open") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 2 {
		t.Fatal("the book after a settle replayed or marked again or missed the open")
	}
}

func TestSettlePaperBarSkipsAPositionClosedMeanwhile(t *testing.T) {
	ctx := t.Context()
	s := bookingStore(t)
	m5 := "M5"
	for i := range 3 {
		_, err := ledger.Open(ctx, s.DB, fmt.Sprintf("open%d", i), ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m5,
			Price: 100, Side: "long", Notional: 1000, Stop: 90, Leverage: 10}, bookingStart)
		must(t, err)
	}
	at := recordBar(t, s, 0, 101, 98, domain.Hold("wait"), ledger.DecisionSuccessful)
	// The replay of the first position runs after the open list was read, so this closes the second one in between.
	exec(t, s, `CREATE TRIGGER meanwhile AFTER INSERT ON ledger_requests WHEN NEW.op='replay' AND NEW.target_id=1
		BEGIN UPDATE ledger_positions SET closed_at=entry_time WHERE id=2; END`)
	halted, err := s.SettlePaperBar(ctx, "WTICO/USD", "M5", at, PaperTerms{Leverage: 10})
	if err != nil || halted {
		t.Fatalf("settle: halted %v, %v", halted, err)
	}
	if count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='replay' AND target_id IN (1,3)") != 2 ||
		count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='replay'") != 2 ||
		count(t, s, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL AND last_mark=101") != 2 {
		t.Fatal("the settle did not replay and mark the positions that stayed open")
	}
}

func TestSettlePaperBarNeedsTheExactBar(t *testing.T) {
	s := bookingStore(t)
	at := recordBar(t, s, 0, 100, 99, domain.Hold("wait"), ledger.DecisionSuccessful)
	for _, missing := range []time.Time{at.Add(time.Nanosecond), at.Add(5 * time.Minute)} {
		if _, err := s.SettlePaperBar(t.Context(), "WTICO/USD", "M5", missing, bookingTerms); err == nil {
			t.Fatalf("settled %v without its stored bar", missing)
		}
	}
	if _, err := s.SettlePaperBar(t.Context(), "WTICO/USD", "M7", at, bookingTerms); err == nil {
		t.Fatal("settled an unknown granularity")
	}
	if count(t, s, "SELECT count(*) FROM ledger_requests") != 0 {
		t.Fatal("a refused settle wrote a request")
	}
}

func TestBookPaperDecisionRequiresExactCandleTime(t *testing.T) {
	s := bookingStore(t)
	at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
	must(t, book(t, s, at))
	later := at.Add(time.Nanosecond)
	raw := fmt.Sprintf(`{"asOf":%q,"close":100,%s`, later.Format(time.RFC3339Nano), decisionSnapshot[1:])
	in, err := PreparePaperDecision([]byte(raw))
	must(t, err)
	_, err = s.RecordDecision(t.Context(), in.IdemKey, in.Payload, bookingOpen)
	must(t, err)
	if book(t, s, later) == nil || count(t, s, "SELECT count(*) FROM ledger_requests") != 2 {
		t.Fatal("a second decision reused the same microsecond candle")
	}
}

func TestBookPaperDecisionRestart(t *testing.T) {
	s := bookingStore(t)
	first := recordBar(t, s, 0, 100, 90, bookingOpen, ledger.DecisionSuccessful)
	must(t, book(t, s, first))
	s, _ = reopenBook(t, s)
	must(t, book(t, s, first.In(time.FixedZone("east", 3600))))
	if count(t, s, "SELECT cash FROM ledger_account") != 899 || count(t, s, "SELECT count(*) FROM ledger_requests") != 2 {
		t.Fatal("duplicate open or replay of signal bar")
	}
	exit := recordBar(t, s, 1, 105, 98, domain.Decision{Action: "close", PositionID: 1}, ledger.DecisionSuccessful)
	exec(t, s, "CREATE TRIGGER interrupt BEFORE INSERT ON ledger_trades BEGIN SELECT RAISE(ABORT,'interrupt'); END")
	if book(t, s, exit) == nil || count(t, s, "SELECT last_mark FROM ledger_positions") != 105 {
		t.Fatal("expected interruption after mark")
	}
	s, _ = reopenBook(t, s)
	exec(t, s, "DROP TRIGGER interrupt")
	must(t, book(t, s, exit))
	later := recordBar(t, s, 2, 100, 99, bookingOpen, ledger.DecisionSuccessful)
	must(t, book(t, s, later))
	s, _ = reopenBook(t, s)
	for range 2 {
		must(t, book(t, s, first))
		must(t, book(t, s, exit))
		if count(t, s, "SELECT cash FROM ledger_account") != 948 ||
			count(t, s, "SELECT count(*) FROM ledger_positions") != 2 ||
			count(t, s, "SELECT count(*) FROM ledger_trades") != 1 ||
			count(t, s, "SELECT count(*) FROM ledger_journal") != 10 ||
			count(t, s, "SELECT count(*) FROM ledger_requests") != 7 {
			t.Fatal("duplicate effects or changed balance")
		}
	}
}

func TestBookPaperDecisionReplay(t *testing.T) {
	s := bookingStore(t)
	must(t, book(t, s, recordBar(t, s, 0, 100, 90, bookingOpen, ledger.DecisionSuccessful)))
	g := "M1"
	_, err := ledger.Open(t.Context(), s.DB, "other", ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &g,
		Price: 100, Side: "long", Notional: 100, Leverage: 10, Stop: 95}, bookingStart)
	must(t, err)
	holdAt := recordBar(t, s, 1, 102, 99, domain.Hold("wait"), ledger.DecisionSuccessful)
	failed := recordBar(t, s, 2, 103, 99, domain.Hold("timeout"), ledger.DecisionFailed)
	skipped := bookingStart.Add(15 * time.Minute)
	exec(t, s, "INSERT INTO candles VALUES ('WTICO/USD','M5',?,100,101,94,100,NULL)", db.TS(skipped))
	for i, at := range []time.Time{holdAt, failed} {
		must(t, book(t, s, at))
		if count(t, s, "SELECT count(*) FROM ledger_trades") != 0 ||
			count(t, s, "SELECT last_mark FROM ledger_positions WHERE id=1") != 102+i ||
			count(t, s, "SELECT last_mark FROM ledger_positions WHERE id=2") != 100 {
			t.Fatal("future fill, unexpected trade or wrong combo mark")
		}
	}
	exit := recordBar(t, s, 4, 105, 99, domain.Decision{Action: "close", PositionID: 1}, ledger.DecisionSuccessful)
	exec(t, s, "CREATE TRIGGER interrupt BEFORE INSERT ON ledger_requests WHEN NEW.op='mark' BEGIN SELECT RAISE(ABORT,'interrupt'); END")
	if book(t, s, exit) == nil || count(t, s, "SELECT count(*) FROM ledger_trades") != 1 {
		t.Fatal("expected interruption after replay")
	}
	s, _ = reopenBook(t, s)
	exec(t, s, "DROP TRIGGER interrupt")
	for range 2 {
		must(t, book(t, s, exit))
		if count(t, s, "SELECT count(*) FROM ledger_trades WHERE close_price=95 AND close_time=?", db.TS(skipped)) != 1 ||
			count(t, s, "SELECT count(*) FROM ledger_trades") != 1 ||
			count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='mark' AND id>(SELECT id FROM ledger_journal WHERE action='close')") != 1 {
			t.Fatal("skipped stop must fill once before mark")
		}
	}
}

func TestBookPaperDecisionRejectsBrokenLink(t *testing.T) {
	for name, sql := range map[string]string{
		"digest":    "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET digest='bad'",
		"event":     "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET event='other'",
		"asOf":      "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET payload=json_set(payload,'$.asOf','2026-01-02T03:05:00.000000000Z')",
		"combo":     "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET granularity='M1'",
		"reason":    "UPDATE ledger_journal SET reason='different' WHERE action='decision'",
		"malformed": "UPDATE ledger_journal SET context=json_set(context,'$.proposal.stop','bad') WHERE action='decision'",
		"snapshot":  "UPDATE ledger_journal SET context=json_set(context,'$.snapshotId',99) WHERE action='decision'",
		"shape":     "UPDATE ledger_journal SET context=json_remove(context,'$.proposal.stop') WHERE action='decision'",
		"outcome":   "UPDATE ledger_journal SET context=json_set(context,'$.outcome','failed') WHERE action='decision'",
		"legacy":    "UPDATE ledger_journal SET context=json_remove(context,'$.outcome') WHERE action='decision'",
		"duplicate": "INSERT INTO ledger_journal(at,action,context,idempotency_key) SELECT at,action,context,idempotency_key FROM ledger_journal WHERE action='decision'",
		"price":     "UPDATE candles SET close=101",
	} {
		t.Run(name, func(t *testing.T) {
			s := bookingStore(t)
			_, err := ledger.Open(t.Context(), s.DB, "foreign", ledger.OpenInput{Instrument: "other",
				Price: 100, Side: "long", Notional: 100, Leverage: 10, Stop: 95}, bookingStart)
			must(t, err)
			at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
			exec(t, s, sql)
			if book(t, s, at) == nil || count(t, s, "SELECT count(*) FROM ledger_requests") != 1 {
				t.Fatal("booked an invalid decision")
			}
		})
	}
}

func TestBookPaperDecisionInvalidEntry(t *testing.T) {
	s := bookingStore(t)
	at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
	for _, terms := range []PaperTerms{{}, {Leverage: 10, Commission: -1}, {Leverage: 10, Spread: 100}} {
		if s.BookPaperDecision(t.Context(), "WTICO/USD", "M5", at, terms) == nil {
			t.Fatal("accepted invalid terms")
		}
	}
	if count(t, s, "SELECT count(*) FROM ledger_requests") != 0 {
		t.Fatal("marked before validating entry terms")
	}
	must(t, book(t, s, at))
}

func TestResolvePaperTerms(t *testing.T) {
	spreads := filepath.Join(t.TempDir(), "spreads.json")
	must(t, os.WriteFile(spreads, []byte(`{"WTICO/USD":0.06,"NEG/USD":-1,"TEXT/USD":"0.1"}`), 0o600))
	settings := map[string]any{"bot": map[string]any{"riskPct": 2.0, "maxPositions": 5.0, "killSwitchDrawdownPct": 15.0,
		"leverage": map[string]any{"WTICO/USD": 30.0, "NEG/USD": 5.0}}}
	for _, c := range []struct {
		name, instrument string
		settings         map[string]any
		bot              strategy.BotFor
		want             PaperTerms
	}{
		{"node defaults", "EUR/USD", nil, strategy.BotFor{}, PaperTerms{Leverage: 10, RiskPct: 1, MaxPositions: 3, KillSwitchDrawdownPct: 20}},
		{"bot block, leverage cap", "WTICO/USD", settings, strategy.BotFor{},
			PaperTerms{Spread: 0.06, Leverage: 20, RiskPct: 2, MaxPositions: 5, KillSwitchDrawdownPct: 15}},
		{"combo over bot block", "NEG/USD", settings, strategy.BotFor{RiskPct: new(0.5), AllocationPct: new(40.0), KillSwitchDrawdownPct: new(10.0)},
			PaperTerms{Leverage: 5, RiskPct: 0.5, AllocationPct: 40, MaxPositions: 5, KillSwitchDrawdownPct: 10}},
		{"spread not a number", "TEXT/USD", nil, strategy.BotFor{}, PaperTerms{Leverage: 10, RiskPct: 1, MaxPositions: 3, KillSwitchDrawdownPct: 20}},
	} {
		got, err := ResolvePaperTerms(c.settings, c.bot, c.instrument, 70, spreads)
		if err != nil || got != c.want {
			t.Fatalf("%s: %+v, %v", c.name, got, err)
		}
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	must(t, os.WriteFile(bad, []byte(`{`), 0o600))
	null := filepath.Join(t.TempDir(), "null.json")
	must(t, os.WriteFile(null, []byte(`null`), 0o600))
	for _, path := range []string{bad, null, filepath.Join(t.TempDir(), "missing.json")} {
		if _, err := ResolvePaperTerms(nil, strategy.BotFor{}, "WTICO/USD", 70, path); err == nil {
			t.Fatalf("%s: want an error", path)
		}
	}
}

func TestResolvePaperTermsOfAFundOrAStock(t *testing.T) {
	spreads := filepath.Join(t.TempDir(), "spreads.json")
	must(t, os.WriteFile(spreads, []byte(`{"ALP/OWN":0.5,"ALP/ZERO":0}`), 0o600))
	bot := func(fields map[string]any) map[string]any { return map[string]any{"bot": fields} }
	five := map[string]any{"ALP/AAPL": 5.0}
	for _, c := range []struct {
		name, instrument        string
		price                   float64
		settings                map[string]any
		own                     *float64 // riskPct of the bot
		spread, leverage, trade float64  // trade is the largest trade in percent of the account
	}{
		{"a first fund", "ALP/SPY", 700, nil, nil, 0.21, 1, 10},
		{"another first fund", "ALP/USO", 130, nil, nil, 0.039, 1, 10},
		{"a stock", "ALP/AAPL", 250, nil, nil, 0.25, 1, 10},
		{"a stock at 5 dollars", "ALP/LOW", 5, nil, nil, 0.01, 1, 10},
		{"a spread in the file", "ALP/OWN", 250, nil, nil, 0.5, 1, 10},
		{"a zero in the file", "ALP/ZERO", 250, nil, nil, 0.25, 1, 10},
		{"riskPct 2", "ALP/AAPL", 250, bot(map[string]any{"riskPct": 2.0}), nil, 0.25, 1, 20},
		{"riskPct 2 of the bot", "ALP/AAPL", 250, nil, new(2.0), 0.25, 1, 20},
		{"riskPct 5 with 3 positions", "ALP/AAPL", 250, bot(map[string]any{"riskPct": 5.0, "maxPositions": 3.0}), nil, 0.25, 1, 100.0 / 3},
		{"leverage 5", "ALP/AAPL", 250, bot(map[string]any{"leverage": five}), nil, 0.25, 5, 10},
		{"leverage 5 with riskPct 2", "ALP/AAPL", 250, bot(map[string]any{"leverage": five, "riskPct": 2.0}), nil, 0.25, 5, 20},
		{"an instrument of oanda", "WTICO/USD", 70, bot(map[string]any{"leverage": five}), nil, 0, 10, 10},
	} {
		got, err := ResolvePaperTerms(c.settings, strategy.BotFor{RiskPct: c.own}, c.instrument, c.price, spreads)
		must(t, err)
		if math.Abs(got.Spread-c.spread) > 1e-9 || got.Leverage != c.leverage || math.Abs(got.RiskPct*got.Leverage-c.trade) > 1e-9 || got.MaxPositions != 3 {
			t.Errorf("%s: %+v, want spread %v, leverage %v and a trade of %v%%", c.name, got, c.spread, c.leverage, c.trade)
		}
	}
}

func TestBookPaperDecisionSizesOpen(t *testing.T) {
	// openPosition at equity 1000: the 1% risk cap gives a margin of 10, so 1000 sizes down to 100 at leverage 10.
	s := bookingStore(t)
	at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
	must(t, s.BookPaperDecision(t.Context(), "WTICO/USD", "M5", at, PaperTerms{Leverage: 10, Spread: 0.06, RiskPct: 1, MaxPositions: 3}))
	var notional, margin, entry, cash float64
	must(t, s.DB.QueryRow(`SELECT notional, margin, entry_price, cash FROM ledger_positions, ledger_account`).Scan(&notional, &margin, &entry, &cash))
	if math.Abs(notional-100) > 1e-9 || math.Abs(margin-10) > 1e-9 || math.Abs(entry-100.06) > 1e-9 || math.Abs(cash-990) > 1e-9 {
		t.Fatalf("notional %v margin %v entry %v cash %v", notional, margin, entry, cash)
	}
}

func TestBookPaperDecisionRefusalsJournalOnce(t *testing.T) {
	m1, m5 := "M1", "M5"
	sized := PaperTerms{Leverage: 10, Spread: 0.06, RiskPct: 1, MaxPositions: 3}
	for _, c := range []struct {
		name, reason string
		d            domain.Decision
		terms        PaperTerms
		// other seeds the position on another instrument with the combo's granularity, opened before the bar.
		other bool
	}{
		{"exhausted budget", "no budget (allocation cap exhausted)", bookingOpen, PaperTerms{Leverage: 10, RiskPct: 1, AllocationPct: 1, MaxPositions: 3}, false},
		{"max positions", "max 1 concurrent positions", bookingOpen, PaperTerms{Leverage: 10, MaxPositions: 1}, false},
		{"insufficient cash", "insufficient cash", bookingOpen, PaperTerms{Leverage: 10, Commission: 1000, MaxPositions: 3}, false},
		{"stop side", "stop and target must be on the loss and profit side of the price", domain.Decision{Action: "open", Side: "long", Notional: 1000, Stop: 105}, sized, false},
		{"target side", "target must lie beyond the entry price after spread", domain.Decision{Action: "open", Side: "long", Notional: 1000, Stop: 95, Target: new(100.03)}, sized, false},
		{"close outside the combo", "no position of the combo", domain.Decision{Action: "close", PositionID: 1}, sized, false},
		{"close on another instrument", "no position of the combo", domain.Decision{Action: "close", PositionID: 1}, sized, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := bookingStore(t)
			// One open position of the instrument on another granularity, margin 10 = 1% of the equity.
			seed, seedAt := ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m1,
				Price: 100, Side: "long", Notional: 100, Leverage: 10, Stop: 95}, bookingStart
			if c.other {
				seed.Instrument, seed.Granularity, seedAt = "other", &m5, bookingStart.Add(-time.Minute)
			}
			_, err := ledger.Open(t.Context(), s.DB, "m1", seed, seedAt)
			must(t, err)
			at := recordBar(t, s, 0, 100, 99, c.d, ledger.DecisionSuccessful)
			must(t, s.BookPaperDecision(t.Context(), "WTICO/USD", "M5", at, c.terms))
			journal := count(t, s, "SELECT count(*) FROM ledger_journal")
			must(t, s.BookPaperDecision(t.Context(), "WTICO/USD", "M5", at, c.terms))
			if count(t, s, "SELECT count(*) FROM ledger_positions") != 1 || count(t, s, "SELECT count(*) FROM ledger_trades") != 0 ||
				count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='skip'") != 1 ||
				count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='skip' AND instr(reason, ?) > 0 AND reason NOT LIKE 'ledger:%'", c.reason) != 1 ||
				count(t, s, "SELECT count(*) FROM ledger_journal") != journal {
				t.Fatal("a refusal booked an effect or journaled other than once")
			}
		})
	}
}

func TestBookPaperDecisionRefusesAnOpenAfterThePairIsUnwatched(t *testing.T) {
	for name, terms := range map[string]PaperTerms{"uncapped": bookingTerms, "capped": {Leverage: 10, RiskPct: 1, MaxPositions: 3}} {
		t.Run(name, func(t *testing.T) {
			s := bookingStore(t)
			at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
			apply := func() error { return s.BookPaperDecision(t.Context(), "WTICO/USD", "M5", at, terms) }
			watch(t, s, "WTICO/USD|M1,EUR/USD|M5")
			// The update of the request is the last write before the commit.
			exec(t, s, "CREATE TRIGGER interrupt BEFORE UPDATE ON ledger_requests WHEN NEW.op='open' BEGIN SELECT RAISE(ABORT,'interrupt'); END")
			if apply() == nil || count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='skip'") != 0 {
				t.Fatal("an interrupted refusal left its skip")
			}
			s, _ = reopenBook(t, s)
			exec(t, s, "DROP TRIGGER interrupt")
			for _, step := range []string{"first", "repeated", "after a restart", "watched again"} {
				switch step {
				case "after a restart":
					s, _ = reopenBook(t, s)
				case "watched again":
					watch(t, s, "WTICO/USD|M5")
				}
				must(t, apply())
				if count(t, s, "SELECT count(*) FROM ledger_positions") != 0 || count(t, s, "SELECT cash FROM ledger_account") != 1000 ||
					count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='skip'") != 1 ||
					count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='skip' AND idempotency_key=? AND reason='the pair WTICO/USD|M5 is not watched any more'",
						PaperDecisionKey("WTICO/USD", "M5", at)+":open") != 1 {
					t.Fatalf("%s: the refused open booked an effect or journaled other than one skip", step)
				}
			}
		})
	}
}

func TestBookPaperDecisionOpensOnTheDefaultPair(t *testing.T) {
	s := bookingStore(t)
	_, _, err := settings.Write(t.Context(), s.DB, settings.FromAPI, map[string]any{"watchers": nil, "instrument": "WTICO/USD", "granularity": "M5"}, nil)
	must(t, err)
	must(t, book(t, s, recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)))
	if count(t, s, "SELECT count(*) FROM ledger_positions") != 1 || count(t, s, "SELECT cash FROM ledger_account") != 899 {
		t.Fatal("the default pair opened no position")
	}
}

func TestBookPaperDecisionFailsWithoutTheSettings(t *testing.T) {
	s := bookingStore(t)
	at := recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)
	exec(t, s, "ALTER TABLE settings RENAME TO away")
	if book(t, s, at) == nil || count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='mark'") != 1 ||
		count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='open'") != 0 || count(t, s, "SELECT count(*) FROM ledger_positions") != 0 ||
		count(t, s, "SELECT cash FROM ledger_account") != 1000 || count(t, s, "SELECT count(*) FROM ledger_journal WHERE action='skip'") != 0 {
		t.Fatal("a failed read of the watched pairs did not roll back the open")
	}
	exec(t, s, "ALTER TABLE away RENAME TO settings")
	must(t, book(t, s, at))
	if count(t, s, "SELECT count(*) FROM ledger_positions") != 1 {
		t.Fatal("the retry opened no position")
	}
}

func TestBookPaperDecisionClosesOnAnUnwatchedPair(t *testing.T) {
	s := bookingStore(t)
	must(t, book(t, s, recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)))
	// settings.Write refuses to unwatch the pair of an open position, but an older store can hold one.
	exec(t, s, `UPDATE settings SET value='"EUR/USD|M5"' WHERE key='watchers'`)
	must(t, book(t, s, recordBar(t, s, 1, 105, 98, domain.Decision{Action: "close", PositionID: 1}, ledger.DecisionSuccessful)))
	if count(t, s, "SELECT count(*) FROM ledger_trades WHERE close_price=105 AND close_reason='decision'") != 1 {
		t.Fatal("the close on an unwatched pair booked no trade")
	}
}

func TestAnOpenAndTheSwitchOfOandaAtTheSameTimeLeaveNoPositionWithoutPrices(t *testing.T) {
	ctx, s := t.Context(), bookingStore(t)
	off := func(on bool) error {
		_, _, err := settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{"oandaOff": on}, nil)
		return err
	}
	for i := range 20 {
		must(t, off(false))
		m5 := "M5"
		in := ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m5, Price: 100, Side: "long", Notional: 100, Leverage: 10, Stop: 95,
			WatchedPair: "WTICO/USD|M5"}
		var id int64
		var openErr, offErr error
		var wg sync.WaitGroup
		wg.Go(func() { id, openErr = ledger.Open(ctx, s.DB, fmt.Sprint("open", i), in, bookingStart) })
		wg.Go(func() { offErr = off(true) })
		wg.Wait()
		must(t, openErr)
		var held settings.UseError
		if offErr != nil && !errors.As(offErr, &held) {
			t.Fatalf("round %d: %v", i, offErr)
		}
		if by, err := settings.Blocked(ctx, s.DB, "WTICO/USD"); err != nil || by != "" {
			t.Fatalf("round %d: the open position gets no prices: %q %v", i, by, err)
		}
		must(t, ledger.Close(ctx, s.DB, fmt.Sprint("close", i), id, 100, "test", bookingStart))
		if by, err := settings.Blocked(ctx, s.DB, "WTICO/USD"); err != nil || (by == settings.OandaOff) != (offErr == nil) {
			t.Fatalf("round %d: after the close %q %v, switch %v", i, by, err, offErr)
		}
	}
	// a decision that was in progress at the switch
	s = bookingStore(t)
	must(t, off(true))
	must(t, book(t, s, recordBar(t, s, 0, 100, 99, bookingOpen, ledger.DecisionSuccessful)))
	if by, err := settings.Blocked(ctx, s.DB, "WTICO/USD"); err != nil || by != "" || count(t, s, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL") != 1 {
		t.Fatalf("a position after the switch gets no prices: %q %v", by, err)
	}
}

func TestOpenAndUnwatchAtTheSameTime(t *testing.T) {
	ctx, s := t.Context(), bookingStore(t)
	for i := range 20 {
		watch(t, s, "WTICO/USD|M5")
		m5 := "M5"
		in := ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m5, Price: 100, Side: "long", Notional: 100, Leverage: 10, Stop: 95,
			WatchedPair: "WTICO/USD|M5"}
		var id int64
		var openErr, unwatchErr error
		var wg sync.WaitGroup
		wg.Go(func() { id, openErr = ledger.Open(ctx, s.DB, fmt.Sprint("open", i), in, bookingStart) })
		wg.Go(func() {
			_, _, unwatchErr = settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{"watchers": "EUR/USD|M5"}, nil)
		})
		wg.Wait()
		open := count(t, s, "SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL")
		var held settings.PositionError
		switch {
		case openErr == nil && errors.As(unwatchErr, &held) && open == 1:
			must(t, ledger.Close(ctx, s.DB, fmt.Sprint("close", i), id, 100, "test", bookingStart))
		case errors.Is(openErr, ledger.ErrRefused) && unwatchErr == nil && open == 0:
		default:
			t.Fatalf("round %d: open %v, unwatch %v, %d open positions", i, openErr, unwatchErr, open)
		}
	}
}
