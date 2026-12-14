package queue

import (
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
)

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
	return s
}

func reopenBook(t *testing.T, s *Store) *Store {
	t.Helper()
	var path string
	must(t, s.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	must(t, s.DB.Close())
	d, err := db.Open(t.Context(), path)
	must(t, err)
	t.Cleanup(func() { d.Close() })
	return NewDB(d)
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
	s = reopenBook(t, s)
	must(t, book(t, s, first.In(time.FixedZone("east", 3600))))
	if count(t, s, "SELECT cash FROM ledger_account") != 899 || count(t, s, "SELECT count(*) FROM ledger_requests") != 2 {
		t.Fatal("duplicate open or replay of signal bar")
	}
	exit := recordBar(t, s, 1, 105, 98, domain.Decision{Action: "close", PositionID: 1}, ledger.DecisionSuccessful)
	exec(t, s, "CREATE TRIGGER interrupt BEFORE INSERT ON ledger_trades BEGIN SELECT RAISE(ABORT,'interrupt'); END")
	if book(t, s, exit) == nil || count(t, s, "SELECT last_mark FROM ledger_positions") != 105 {
		t.Fatal("expected interruption after mark")
	}
	s = reopenBook(t, s)
	exec(t, s, "DROP TRIGGER interrupt")
	must(t, book(t, s, exit))
	later := recordBar(t, s, 2, 100, 99, bookingOpen, ledger.DecisionSuccessful)
	must(t, book(t, s, later))
	s = reopenBook(t, s)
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
	s = reopenBook(t, s)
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
		"missing run": "DELETE FROM run_events; DELETE FROM runs",
		"digest":      "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET digest='bad'",
		"event":       "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET event='other'",
		"asOf":        "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET payload=json_set(payload,'$.asOf','2026-01-02T03:05:00.000000000Z')",
		"combo":       "DROP TRIGGER snapshots_no_update; UPDATE snapshots SET granularity='M1'",
		"reason":      "UPDATE ledger_journal SET reason='different' WHERE action='decision'",
		"malformed":   "UPDATE ledger_journal SET context=json_set(context,'$.proposal.stop','bad') WHERE action='decision'",
		"snapshot":    "UPDATE ledger_journal SET context=json_set(context,'$.snapshotId',99) WHERE action='decision'",
		"shape":       "UPDATE ledger_journal SET context=json_remove(context,'$.proposal.stop') WHERE action='decision'",
		"outcome":     "UPDATE ledger_journal SET context=json_set(context,'$.outcome','failed') WHERE action='decision'",
		"legacy":      "UPDATE ledger_journal SET context=json_remove(context,'$.outcome') WHERE action='decision'",
		"duplicate":   "INSERT INTO ledger_journal(at,action,context,idempotency_key) SELECT at,action,context,idempotency_key FROM ledger_journal WHERE action='decision'",
		"price":       "UPDATE candles SET close=101",
		"foreign":     "UPDATE ledger_journal SET context=json_set(context,'$.proposal',json_object('action','close','positionId',1)) WHERE action='decision'",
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
