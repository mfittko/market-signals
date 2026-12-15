package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

type impulseStep struct {
	frame, side string
	at          time.Time
	flipSent    bool
}

// input builds the impulse candidate of one step: a two-bar spike on WTI that closes at s.at.
func (s impulseStep) input() (impulseInput, []marketdata.Candle) {
	in := impulseInput{Instrument: "WTICO/USD", Granularity: s.frame, Notify: true, FlipSent: s.flipSent, Location: time.UTC,
		Settings: map[string]any{"impulseVolWindow": 1.0}}
	bar := time.Minute
	if s.frame == "M5" {
		bar = 5 * time.Minute
	}
	open := 93.0
	if s.side == "sell" {
		open = 94
	}
	return in, []marketdata.Candle{
		{Time: s.at.Add(-2 * bar), Volume: 10, Complete: true},
		{Time: s.at.Add(-bar), Open: open, Close: 93.554, Volume: 20, Complete: true},
		{Time: s.at, Open: open, Close: 93.554, Volume: 20, Complete: true},
	}
}

func runStoredImpulse(t *testing.T, d *sql.DB, in impulseInput, closed []marketdata.Candle) impulseDecision {
	t.Helper()
	var got impulseDecision
	if err := db.Write(context.Background(), d, func(tx *sql.Tx) error {
		var err error
		got, err = storeImpulse(context.Background(), tx, in, closed)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

// restartStore closes d and opens the same file again, as a process restart does.
func restartStore(t *testing.T, d *sql.DB) *sql.DB {
	t.Helper()
	var path string
	if err := d.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := db.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	return again
}

func impulseRow(s Signal) string {
	str := func(p *string) string {
		if p == nil {
			return "null"
		}
		return *p
	}
	price := "null"
	if s.Price != nil {
		price = fmt.Sprint(*s.Price)
	}
	return fmt.Sprintf("%s %s %s %s %s %s %d", s.Granularity, s.Time.UTC().Format("15:04"), s.Signal, price, str(s.Verdict), str(s.Reason), s.Notified)
}

func storedImpulses(t *testing.T, d *sql.DB) []string {
	t.Helper()
	var out []string
	for _, gran := range []string{"M1", "M5"} {
		rows, err := RecentSignals(context.Background(), d, "WTICO/USD", gran, 100)
		if err != nil {
			t.Fatal(err)
		}
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].Kind != "volume-impulse" {
				t.Fatalf("unexpected row kind %q", rows[i].Kind)
			}
			out = append(out, impulseRow(rows[i]))
		}
	}
	return out
}

// Each step runs in the store and in the pure replay, then again after a restart. The store must give the
// replay's decision both times and end with the replay's rows.
func TestStoredImpulseHistoryMatchesReplay(t *testing.T) {
	at := time.Date(2026, 10, 1, 7, 1, 0, 0, time.UTC)
	m5 := at.Add(4 * time.Minute)
	for _, c := range []struct {
		name   string
		steps  []impulseStep
		rows   []string
		events int
	}{
		{"repeat bar", []impulseStep{{frame: "M1", side: "buy", at: at}},
			[]string{"M1 07:01 buy 93.554 alert volume impulse 1"}, 1},
		{"cooldown boundary", []impulseStep{
			{frame: "M1", side: "buy", at: at},
			{frame: "M1", side: "buy", at: at.Add(10 * time.Minute)}, // ten bars: inside the inclusive cooldown
			{frame: "M1", side: "sell", at: at.Add(11 * time.Minute)},
		}, []string{"M1 07:01 buy 93.554 alert volume impulse 1", "M1 07:12 sell 93.554 alert volume impulse 1"}, 2},
		{"sent flip", []impulseStep{
			{frame: "M1", side: "buy", at: at, flipSent: true},
			{frame: "M1", side: "buy", at: at.Add(10 * time.Minute)}, // the suppressed row still starts the cooldown
			{frame: "M5", side: "buy", at: m5},                       // and folds nothing, because it was not sent
		}, []string{"M1 07:01 buy 93.554 null flip alert already sent 0", "M5 07:05 buy 93.554 alert volume impulse 1"}, 1},
		{"M1 then M5", []impulseStep{{frame: "M1", side: "buy", at: at}, {frame: "M5", side: "buy", at: m5}},
			[]string{"M1 07:01 buy 93.554 alert volume impulse 1", "M5 07:05 buy 93.554 null impulse alert already sent on M1 0"}, 1},
		{"M5 then M1", []impulseStep{{frame: "M5", side: "buy", at: m5}, {frame: "M1", side: "buy", at: at}},
			[]string{"M1 07:01 buy 93.554 null impulse alert already sent on M5 0", "M5 07:05 buy 93.554 alert volume impulse 1"}, 1},
		{"beyond the fold window", []impulseStep{
			{frame: "M1", side: "buy", at: m5.Add(-11 * time.Minute)},
			{frame: "M5", side: "buy", at: m5},
		}, []string{"M1 06:54 buy 93.554 alert volume impulse 1", "M5 07:05 buy 93.554 alert volume impulse 1"}, 2},
		{"fold window lower bound", []impulseStep{
			{frame: "M1", side: "buy", at: m5.Add(-10 * time.Minute)},
			{frame: "M5", side: "buy", at: m5},
		}, []string{"M1 06:55 buy 93.554 alert volume impulse 1", "M5 07:05 buy 93.554 null impulse alert already sent on M1 0"}, 1},
		{"fold window upper bound", []impulseStep{
			{frame: "M5", side: "buy", at: m5},
			{frame: "M1", side: "buy", at: m5.Add(-10 * time.Minute)}, // the sent M5 row sits at the inclusive upper bind
		}, []string{"M1 06:55 buy 93.554 null impulse alert already sent on M5 0", "M5 07:05 buy 93.554 alert volume impulse 1"}, 1},
		{"M5 then M1 beyond the fold window", []impulseStep{
			{frame: "M5", side: "buy", at: m5},
			{frame: "M1", side: "buy", at: m5.Add(-11 * time.Minute)},
		}, []string{"M1 06:54 buy 93.554 alert volume impulse 1", "M5 07:05 buy 93.554 alert volume impulse 1"}, 2},
		{"opposite directions", []impulseStep{{frame: "M1", side: "buy", at: at}, {frame: "M5", side: "sell", at: m5}},
			[]string{"M1 07:01 buy 93.554 alert volume impulse 1", "M5 07:05 sell 93.554 alert volume impulse 1"}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := testutil.DB(t)
			var history []Signal
			events := 0
			for _, s := range c.steps {
				in, closed := s.input()
				for pass := range 2 {
					in.History = history
					want := decideImpulse(in, closed)
					in.History = nil // the store reads its own history
					got := runStoredImpulse(t, d, in, closed)
					if !reflect.DeepEqual(got, want) {
						actual, _ := json.Marshal(got)
						expected, _ := json.Marshal(want)
						t.Fatalf("%+v pass %d: store %s, replay %s", s, pass, actual, expected)
					}
					if pass == 1 && got.Row != nil {
						t.Fatalf("%+v: a replay after restart wrote a second row %+v", s, got.Row)
					}
					if got.Row != nil {
						history = append(history, *got.Row)
					}
					if got.Event != nil {
						events++
					}
					d = restartStore(t, d)
				}
			}
			var replayed []string
			for _, gran := range []string{"M1", "M5"} {
				for _, r := range history {
					if r.Granularity == gran {
						replayed = append(replayed, impulseRow(r))
					}
				}
			}
			stored := storedImpulses(t, d)
			if !reflect.DeepEqual(stored, c.rows) || !reflect.DeepEqual(replayed, c.rows) {
				t.Fatalf("stored rows\n%q\nreplay rows\n%q\nwant\n%q", stored, replayed, c.rows)
			}
			if events != c.events {
				t.Fatalf("%d would-send events, want %d", events, c.events)
			}
		})
	}
}

// Each Node case runs against its history stored as rows, flips and other instruments included. The store must
// give the fixture's decision, and after a restart it must skip a bar it recorded.
func TestStoredImpulseMatchesNode(t *testing.T) {
	for _, c := range nodeImpulseCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			d := testutil.DB(t)
			for _, s := range c.History {
				if _, err := d.Exec(`INSERT INTO signals (instrument, granularity, time, kind, signal, notified) VALUES (?, ?, ?, ?, ?, ?)`,
					s.Instrument, s.Granularity, db.TS(s.Time), s.Kind, s.Signal, s.Notified); err != nil {
					t.Fatal(err)
				}
			}
			in, closed := c.impulseInput, c.closed()
			in.History = nil // the store reads its own history
			got := runStoredImpulse(t, d, in, closed)
			if !reflect.DeepEqual(got, c.Want) {
				actual, _ := json.Marshal(got)
				want, _ := json.Marshal(c.Want)
				t.Fatalf("got %s, want %s", actual, want)
			}
			if got.Row == nil {
				return
			}
			d = restartStore(t, d)
			if again := runStoredImpulse(t, d, in, closed); !reflect.DeepEqual(again, impulseDecision{Reason: "already processed"}) {
				t.Errorf("replay after restart %+v", again)
			}
		})
	}
}

// A failed insert rolls back the decision, so the next run makes it again instead of skipping it.
func TestStoredImpulseRetriesAfterAFailedInsert(t *testing.T) {
	d := testutil.DB(t)
	in, closed := impulseStep{frame: "M1", side: "buy", at: time.Date(2026, 10, 1, 7, 1, 0, 0, time.UTC)}.input()
	if _, err := d.Exec(`CREATE TRIGGER fail_impulse BEFORE INSERT ON signals BEGIN SELECT RAISE(ABORT, 'insert failed'); END`); err != nil {
		t.Fatal(err)
	}
	err := db.Write(context.Background(), d, func(tx *sql.Tx) error {
		_, err := storeImpulse(context.Background(), tx, in, closed)
		return err
	})
	if err == nil || len(storedImpulses(t, d)) != 0 {
		t.Fatalf("failed insert: err %v, rows %q", err, storedImpulses(t, d))
	}
	if _, err := d.Exec("DROP TRIGGER fail_impulse"); err != nil {
		t.Fatal(err)
	}
	d = restartStore(t, d)
	if got := runStoredImpulse(t, d, in, closed); got.Event == nil {
		t.Fatalf("retry after rollback: %+v", got)
	}
}

func TestStoredImpulseReturnsHistoryReadErrors(t *testing.T) {
	d := testutil.DB(t)
	if _, err := d.Exec(`DROP TABLE signals`); err != nil {
		t.Fatal(err)
	}
	in, closed := impulseStep{frame: "M1", side: "buy", at: time.Date(2026, 10, 1, 7, 1, 0, 0, time.UTC)}.input()
	err := db.Write(context.Background(), d, func(tx *sql.Tx) error {
		_, err := storeImpulse(context.Background(), tx, in, closed)
		return err
	})
	if err == nil {
		t.Fatal("history read failure reported as a decision")
	}
}
