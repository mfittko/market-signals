package alert

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

type nodeImpulseCase struct {
	Name string
	impulseInput
	Baseline []float64
	Pair     []marketdata.Candle
	Knobs    impulseSettings
	Want     impulseDecision
}

// nodeImpulseCases loads the Node fixtures with the WTI M5 pair and the pinned zone set on each input.
func nodeImpulseCases(t *testing.T) []nodeImpulseCase {
	t.Helper()
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/impulse.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []nodeImpulseCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 37 {
		t.Fatalf("got %d Node cases", len(cases))
	}
	for i := range cases {
		cases[i].Instrument, cases[i].Granularity, cases[i].Location = "WTICO/USD", "M5", zone
	}
	return cases
}

// closed returns the baseline bars before the pair, then the pair, all complete.
func (c nodeImpulseCase) closed() []marketdata.Candle {
	var closed []marketdata.Candle
	for i, v := range c.Baseline {
		at := c.Pair[0].Time.Add(time.Duration(i-len(c.Baseline)) * 5 * time.Minute)
		closed = append(closed, marketdata.Candle{Time: at, Volume: v, Complete: true})
	}
	for _, bar := range c.Pair {
		bar.Complete = true
		closed = append(closed, bar)
	}
	return closed
}

func TestImpulseMatchesNode(t *testing.T) {
	for _, c := range nodeImpulseCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			in, closed := c.impulseInput, c.closed()
			if got := impulseKnobs(in.Settings); got != c.Knobs {
				t.Errorf("settings %+v, want %+v", got, c.Knobs)
			}
			got := decideImpulse(in, closed)
			if !reflect.DeepEqual(got, c.Want) {
				actual, _ := json.Marshal(got)
				want, _ := json.Marshal(c.Want)
				t.Fatalf("got %s, want %s", actual, want)
			}
			if got.Row == nil {
				return
			}
			in.History = append(in.History, *got.Row)
			if again := decideImpulse(in, closed); again != (impulseDecision{Reason: "already processed"}) {
				t.Errorf("replay %+v", again)
			}
		})
	}
}

// The bot's impulse event is the Node rule's recorded, unmuted impulse, whatever the notify path did with it.
func TestBotImpulseMatchesNode(t *testing.T) {
	tx, err := testutil.DB(t).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	seen := map[string]int{}
	for _, c := range nodeImpulseCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			closed := c.closed()
			got, err := BotImpulse(t.Context(), tx, c.Settings, c.Instrument, c.Granularity, closed, c.History)
			if err != nil {
				t.Fatal(err)
			}
			r := c.Want.Row
			if r == nil {
				if got != nil {
					t.Fatalf("event without a recorded impulse (%s): %+v", c.Want.Reason, got)
				}
				seen[c.Want.Reason]++
				return
			}
			want := map[string]string{"buy": "up", "sell": "down"}[r.Signal]
			if got == nil || got.Direction != want || got.Price != *r.Price || got.Time != closed[len(closed)-1].Time.Format(marketdata.EngineTime) {
				t.Fatalf("got %+v, want the %s impulse of row %+v", got, want, r)
			}
			seen["event"]++
		})
	}
	if seen["event"] == 0 || seen["impulse cooldown"] == 0 {
		t.Fatalf("cases miss an event or a cooldown: %v", seen)
	}
}

// The no-trade gate mutes the alert, but the bot still sees the impulse and later bars cool down on it.
func TestBotImpulseIgnoresNoTradeGate(t *testing.T) {
	tx, err := testutil.DB(t).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	at := time.Date(2026, 10, 1, 21, 55, 0, 0, time.UTC) // closes at 22:00, a WTI thin hour
	closed := []marketdata.Candle{
		{Time: at.Add(-10 * time.Minute), Volume: 10, Complete: true},
		{Time: at.Add(-5 * time.Minute), Open: 1, Close: 2, Volume: 20, Complete: true},
		{Time: at, Open: 1, Close: 2, Volume: 20, Complete: true},
	}
	values := map[string]any{"impulseVolWindow": 1.0}
	in := impulseInput{Instrument: "WTICO/USD", Granularity: "M5", Settings: values}
	if got := decideImpulse(in, closed); got.Reason != "thin hour" {
		t.Fatalf("alert rule should mute the thin hour: %+v", got)
	}
	got, err := BotImpulse(t.Context(), tx, values, "WTICO/USD", "M5", closed, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Direction != "up" || got.Time != at.Format(marketdata.EngineTime) {
		t.Fatalf("gated impulse is no bot event: %+v", got)
	}
	if values[settings.NoTradeGate] != nil {
		t.Fatalf("BotImpulse changed the caller's settings: %v", values)
	}
	next := make([]marketdata.Candle, len(closed))
	for i, c := range closed {
		c.Time = c.Time.Add(10 * time.Minute)
		next[i] = c
	}
	if fresh, err := BotImpulse(t.Context(), tx, values, "WTICO/USD", "M5", next, nil); err != nil || fresh == nil {
		t.Fatalf("later bar has no impulse to cool down: %+v %v", fresh, err)
	}
	history := []Signal{{Instrument: "WTICO/USD", Granularity: "M5", Kind: "volume-impulse", Time: at}}
	if again, err := BotImpulse(t.Context(), tx, values, "WTICO/USD", "M5", next, history); err != nil || again != nil {
		t.Fatalf("gated impulse set no cooldown: %+v %v", again, err)
	}
}

func TestImpulseCooldownTimeframe(t *testing.T) {
	for _, c := range []struct {
		granularity string
		elapsed     time.Duration
		cooldown    bool
	}{
		{"H01", time.Hour, true},
		{"M120", time.Hour, true},
		{"M01", 11 * time.Minute, false},
		{"X1", 50 * time.Minute, true},
		{"X1", 51 * time.Minute, false},
		{"H9223372036854775807", time.Hour, true},
	} {
		t.Run(c.granularity, func(t *testing.T) {
			at := time.Unix(3600, 0).UTC()
			in := impulseInput{Instrument: "WTICO/USD", Granularity: c.granularity, Notify: true, Location: time.UTC,
				Settings: map[string]any{"impulseVolWindow": 1.0}}
			in.History = []Signal{{Instrument: in.Instrument, Granularity: in.Granularity, Kind: "volume-impulse", Time: at.Add(-c.elapsed)}}
			closed := []marketdata.Candle{
				{Time: at.Add(-2 * time.Minute), Volume: 10, Complete: true},
				{Time: at.Add(-time.Minute), Open: 1, Close: 2, Volume: 20, Complete: true},
				{Time: at, Open: 1, Close: 2, Volume: 20, Complete: true},
			}
			got := decideImpulse(in, closed)
			if c.cooldown {
				if got != (impulseDecision{Reason: "impulse cooldown"}) {
					t.Fatalf("expected cooldown, got %+v", got)
				}
			} else if got.Event == nil || got.Row == nil {
				t.Fatalf("expected impulse, got %+v", got)
			}
		})
	}
}

func TestImpulseCrossTimeframe(t *testing.T) {
	type spike struct {
		instrument, frame, side string
		at                      time.Time
	}
	const wti = "WTICO/USD"
	at := time.Date(2026, 10, 1, 7, 1, 0, 0, time.UTC)
	m1 := spike{wti, "M1", "buy", at}
	m5 := spike{wti, "M5", "buy", at.Add(4 * time.Minute)}
	outside := spike{wti, "M1", "buy", m5.at.Add(-11 * time.Minute)}
	for _, c := range []struct {
		name          string
		first, second spike
		fold          bool
	}{
		{"WTI", m1, m5, true},
		{"WTI reverse", m5, m1, true},
		{"sell", spike{wti, "M1", "sell", at}, spike{wti, "M5", "sell", m5.at}, true},
		{"same instant", spike{wti, "M1", "buy", m5.at}, m5, true},
		{"ten minutes", spike{wti, "M1", "buy", m5.at.Add(-10 * time.Minute)}, m5, true},
		{"outside", outside, m5, false},
		{"outside reverse", m5, outside, false},
		{"other instrument", m1, spike{"EUR/USD", "M5", "buy", m5.at}, false},
		{"other side", m1, spike{wti, "M5", "sell", m5.at}, false},
		{"same frame", m1, spike{wti, "M1", "buy", m5.at}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := impulseInput{Notify: true, Location: time.UTC,
				Settings: map[string]any{"impulseVolWindow": 1.0, "impulseCooldownBars": 0.0}}
			for i, s := range []spike{c.first, c.second} {
				in.Instrument, in.Granularity = s.instrument, s.frame
				step := time.Minute
				if s.frame == "M5" {
					step = 5 * time.Minute
				}
				open := 93.0
				if s.side == "sell" {
					open = 94
				}
				closed := []marketdata.Candle{
					{Time: s.at.Add(-2 * step), Volume: 10, Complete: true},
					{Time: s.at.Add(-step), Open: open, Close: 93.554, Volume: 20, Complete: true},
					{Time: s.at, Open: open, Close: 93.554, Volume: 20, Complete: true},
				}
				got := decideImpulse(in, closed)
				row := got.Row
				if row == nil || row.Instrument != s.instrument || row.Granularity != s.frame || !row.Time.Equal(s.at) ||
					row.Kind != "volume-impulse" || row.Signal != s.side || row.Price == nil || *row.Price != 93.554 {
					t.Fatalf("wrong row for %+v: %+v", s, row)
				}
				if i == 1 && c.fold {
					want := "impulse alert already sent on " + c.first.frame
					if got.Event != nil || row.Notified != 0 || row.Verdict != nil || got.Reason != want || row.Reason == nil || *row.Reason != want {
						t.Fatalf("want %q, got %+v, row %+v", want, got, row)
					}
				} else if got.Event == nil || row.Notified != 1 {
					t.Fatalf("expected event for %+v, got %+v", s, got)
				}
				in.History = append(in.History, *row)
				if again := decideImpulse(in, closed); again != (impulseDecision{Reason: "already processed"}) {
					t.Fatalf("replay %+v", again)
				}
			}
		})
	}
}

func TestImpulseFoldHistory(t *testing.T) {
	at := time.Unix(3600, 0).UTC()
	closed := []marketdata.Candle{
		{Time: at.Add(-2 * time.Minute), Volume: 10, Complete: true},
		{Time: at.Add(-time.Minute), Open: 1, Close: 2, Volume: 20, Complete: true},
		{Time: at, Open: 1, Close: 2, Volume: 20, Complete: true},
	}
	sent := Signal{Instrument: "WTICO/USD", Granularity: "M5", Kind: "volume-impulse", Signal: "buy", Time: at, Notified: 1}
	unsent, flip := sent, sent
	unsent.Notified, flip.Kind = 0, "supertrend-flip"
	in := impulseInput{Instrument: sent.Instrument, Granularity: "M1", Notify: true, Location: time.UTC,
		Settings: map[string]any{"impulseVolWindow": 1.0}, History: []Signal{unsent, flip}}
	if got := decideImpulse(in, closed); got.Event == nil {
		t.Fatalf("unsent impulse and sent flip should not fold: %+v", got)
	}
	in.History = append(in.History, sent)
	if got := decideImpulse(in, closed); got.Reason != "impulse alert already sent on M5" {
		t.Fatalf("missed sent impulse: %+v", got)
	}
	in.Notify = false
	if got := decideImpulse(in, closed); got.Reason != "recorded (notify off)" {
		t.Fatalf("notify off lost precedence: %+v", got)
	}
	in.Notify, in.FlipSent = true, true
	if got := decideImpulse(in, closed); got.Reason != "flip alert already sent" {
		t.Fatalf("flip lost precedence: %+v", got)
	}
}

// An M5 impulse and an M1 impulse of the same direction close one minute apart. Only a sent one holds back the other.
func TestMutedImpulseIsStoredWithoutAMessageAndHoldsBackNoOtherTimeframe(t *testing.T) {
	const inst, sent = "WTICO/USD", "2 alert volume impulse 1"
	m5At := time.Date(2026, 1, 5, 14, 0, 0, 0, time.UTC)
	const m5ID, m1ID = inst + "|M5|2026-01-05T14:00:00Z|volume-impulse", inst + "|M1|2026-01-05T14:05:00Z|volume-impulse"
	for _, c := range []struct {
		name           string
		value          string // the stored JSON of mutedPairs, "" when it is absent
		m5, m1, outbox []string
	}{
		{"M5 muted", `"WTICO/USD|M5"`, []string{"2 null recorded (notify off) 0"}, []string{sent}, []string{m1ID}},
		{"M1 muted", `"WTICO/USD|M1"`, []string{sent}, []string{"2 null recorded (notify off) 0"}, []string{m5ID}},
		{"absent", "", []string{sent}, []string{"2 null impulse alert already sent on M5 0"}, []string{m5ID}},
		{"unreadable", `5`, []string{sent}, []string{"2 null impulse alert already sent on M5 0"}, []string{m5ID}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := testutil.DB(t)
			setFlipSettings(t, d, map[string]any{settings.JobOwnerKey("alerts"): "go", "watchers": inst + "|M1," + inst + "|M5",
				"impulseVolWindow": 1.0, settings.NoTradeGate: false})
			enablePushover(t, d, true)
			if c.value != "" {
				mustExec(t, d, `INSERT INTO settings (key, value, revision) SELECT 'mutedPairs', ?, max(revision) FROM settings_revisions`, c.value)
			}
			for _, s := range []struct {
				gran string
				at   time.Time
				bar  time.Duration
			}{{"M5", m5At, 5 * time.Minute}, {"M1", m5At.Add(5 * time.Minute), time.Minute}} {
				var cs []marketdata.Candle
				for i, volume := range []float64{10, 20, 20} {
					cs = append(cs, marketdata.Candle{Time: s.at.Add(time.Duration(i-2) * s.bar), Open: 1, High: 2, Low: 1, Close: 2, Volume: volume, Complete: true})
				}
				if _, err := marketdata.Upsert(t.Context(), d, inst, s.gran, cs); err != nil {
					t.Fatal(err)
				}
				start := s.at.Add(s.bar)
				if err := notifyHook(d, discard, &notifyJudge{}).Run(t.Context(), scheduler.Cycle{Granularity: s.gran, Start: start, End: start.Add(s.bar)}); err != nil {
					t.Fatal(err)
				}
			}
			rows := func(gran string) []string {
				return query(t, d, `SELECT price, coalesce(verdict, 'null'), reason, notified FROM signals WHERE kind = 'volume-impulse' AND granularity = '`+gran+`'`)
			}
			wantRows(t, rows("M5"), c.m5...)
			wantRows(t, rows("M1"), c.m1...)
			wantRows(t, query(t, d, `SELECT alert_id FROM alert_deliveries ORDER BY alert_id`), c.outbox...)
		})
	}
}

func TestImpulseDefaultConsole(t *testing.T) {
	in := impulseInput{Instrument: "WTICO/USD", Granularity: "M1", Notify: true, Location: time.UTC,
		Settings: map[string]any{"impulseVolWindow": 1.0}}
	var closed []marketdata.Candle
	for i, volume := range []float64{10, 20, 20} {
		closed = append(closed, marketdata.Candle{Time: time.Unix(int64(i)*60, 0).UTC(), Open: 1, Close: 2, Volume: volume, Complete: true})
	}
	got := decideImpulse(in, closed)
	if got.Event == nil || !strings.HasPrefix(got.Event.DeepLink, DefaultConsole+"/instruments/") {
		t.Fatalf("default console event %+v", got.Event)
	}
}
