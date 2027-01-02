package research

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/backtest"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// PullbackSpec is the frozen daily index pullback rule.
type PullbackSpec struct {
	Experiment string   `json:"experiment"`
	Symbols    []string `json:"symbols"`
	Feed       struct {
		Granularity string `json:"granularity"`
		BarTime     Note   `json:"barTime"`
		Prices      Note   `json:"prices"`
	} `json:"feed"`
	Strategy struct {
		TrendSMA   int     `json:"trendSma"`
		DownCloses int     `json:"downCloses"`
		ExitSMA    int     `json:"exitSma"`
		MaxBars    int     `json:"maxBars"`
		ATRPeriod  int     `json:"atrPeriod"`
		StopATR    float64 `json:"stopAtr"`
	} `json:"strategy"`
	Costs struct {
		SpreadBps Value `json:"spreadBps"` // round trip, subtracted from the log return
		NightBps  Value `json:"nightBps"`
		Rollover  Note  `json:"rollover"`
	} `json:"costs"`
	Timing struct {
		Entry      Note  `json:"entry"`
		ExpiryDays Value `json:"expiryDays"`
	} `json:"timing"`
	SHA256 string `json:"-"` // of the spec bytes
}

// ParsePullbackSpec decodes the spec and refuses one with an unknown field or an unlabelled value.
func ParsePullbackSpec(b []byte) (PullbackSpec, error) {
	var s PullbackSpec
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, fmt.Errorf("spec: %w", err)
	}
	if err := checkLabels([]labelled{
		{"feed.barTime", s.Feed.BarTime.Label, s.Feed.BarTime.Source},
		{"feed.prices", s.Feed.Prices.Label, s.Feed.Prices.Source},
		{"costs.spreadBps", s.Costs.SpreadBps.Label, s.Costs.SpreadBps.Source},
		{"costs.nightBps", s.Costs.NightBps.Label, s.Costs.NightBps.Source},
		{"costs.rollover", s.Costs.Rollover.Label, s.Costs.Rollover.Source},
		{"timing.entry", s.Timing.Entry.Label, s.Timing.Entry.Source},
		{"timing.expiryDays", s.Timing.ExpiryDays.Label, s.Timing.ExpiryDays.Source},
	}); err != nil {
		return s, err
	}
	if s.Feed.Granularity != "D" {
		return s, fmt.Errorf("spec: feed.granularity %q, want \"D\"", s.Feed.Granularity)
	}
	st := s.Strategy
	if s.Experiment == "" || len(s.Symbols) == 0 || st.TrendSMA < 1 || st.DownCloses < 1 || st.ExitSMA < 1 ||
		st.MaxBars < 1 || st.ATRPeriod < 1 || st.StopATR <= 0 || s.Timing.ExpiryDays.Value <= 0 {
		return s, errors.New("spec: experiment and symbols must be set and every strategy setting and the expiry must be > 0")
	}
	sum := sha256.Sum256(b)
	s.SHA256 = hex.EncodeToString(sum[:])
	return s, nil
}

// sma is the mean close of the n bars that end at bar t.
func sma(c []backtest.Candle, t, n int) float64 {
	var s float64
	for _, b := range c[t-n+1 : t+1] {
		s += b.Close
	}
	return s / float64(n)
}

// setup is true when bar t closes above its trend SMA after downCloses lower closes in a row.
func (s PullbackSpec) setup(c []backtest.Candle, t int) bool {
	st := s.Strategy
	if t < st.TrendSMA-1 || t < st.DownCloses {
		return false
	}
	for k := t - st.DownCloses + 1; k <= t; k++ {
		if c[k].Close >= c[k-1].Close {
			return false
		}
	}
	return c[t].Close > sma(c, t, st.TrendSMA)
}

// trade fills the setup of bar t: long at the open of bar t+1, out at the stop, the first
// close above the exit SMA or the close of bar t+maxBars. The stop wins on a bar where both
// apply, and a bar that opens below the stop exits at its open. ok is false until the exit
// bar has completed. The outcome has no attempt id yet.
func (s PullbackSpec) trade(c []backtest.Candle, atr []float64, t int) (last int, o Outcome, ok bool) {
	st := s.Strategy
	if t+1 >= len(c) {
		return 0, o, false
	}
	entry, dist := c[t+1].Open, st.StopATR*atr[t]
	if !(dist > 0) { // no ATR yet: the net R would not be finite
		return 0, o, false
	}
	stop := entry - dist
	for k := t + 1; k < len(c) && k <= t+st.MaxBars; k++ {
		b := c[k]
		_, closed := session(b.Time)
		price, kind, held := b.Close, "", closed // held ends the night count; a stop fills before the bar's rollover
		switch {
		case b.Open <= stop:
			price, kind, held = b.Open, "stop", b.Time
		case b.Low <= stop:
			price, kind, held = stop, "stop", b.Time
		case b.Close > sma(c, k, st.ExitSMA):
			kind = "sma5" // the frozen exit SMA is 5
		case k == t+st.MaxBars:
			kind = "time"
		}
		if kind != "" {
			cost := (s.Costs.SpreadBps.Value + float64(rollovers(c[t+1].Time, held))*s.Costs.NightBps.Value) / 1e4
			r := (math.Log(price/entry) - cost) / (dist / entry)
			return k, Outcome{LabelVersion: LabelVersion, Matured: closed, NetR: r, Label: Label(Trade{NetR: r}), Exit: kind,
				EntryPrice: entry, ExitPrice: price}, true
		}
	}
	return 0, o, false
}

// messageWindow is how long after a setup or a close the first tick that sees it still sends a message.
const messageWindow = 24 * time.Hour

// pendingMessage is one alert of the tick, with its text built in the enqueue transaction from the stored language.
type pendingMessage struct {
	symbol, kind string
	bar          time.Time
	render       func(lang string) string
}

// newMessage keys the alert by symbol, bar and kind, so a repeated tick queues no second row. The timeframe
// is H24, because the dispatcher fails a row with the timeframe D. A bar opens 24 hours before its close, so
// a message inside messageWindow stays under the dispatcher's age limit of 3 bars.
func newMessage(sym, kind string, bar time.Time, render func(lang string) string) pendingMessage {
	return pendingMessage{symbol: sym, kind: kind, bar: bar, render: render}
}

// nominalEntry is the nominal open of the daily bar after a setup, which is Sunday after a Friday setup.
// shortcut: it knows no exchange holidays, when the entry is a later bar; add a calendar if that misleads.
func nominalEntry(decision time.Time) time.Time {
	decision = decision.In(newYork) // a time read from the journal has a fixed offset, which misses a clock change
	if decision.Weekday() == time.Friday {
		return decision.AddDate(0, 0, 2)
	}
	return decision
}

func setupMessage(sym string, decision time.Time, dist float64, zone *time.Location, lang ...string) string {
	l := ""
	if len(lang) > 0 {
		l = lang[0]
	}
	layout := "Mon 2 Jan 15:04 MST"
	if l == "es" || l == "de" || l == "fr" {
		layout = "2006-01-02 15:04 MST"
	}
	return say.Format(l, "%s swing setup: LONG\nEntry: open of the next daily bar, %s\nExit: first close above the 5-day average, else the close of the 10th bar\nCatastrophe stop: %.1f points below the entry",
		sym, nominalEntry(decision).In(zone).Format(layout), dist)
}

// exitReason translates the exit word of a close message; an unknown exit stays empty, as before.
func exitReason(lang, exit string) string {
	switch exit {
	case "sma5":
		return say.Format(lang, "first close above the 5-day average")
	case "time":
		return say.Format(lang, "close of the 10th bar")
	case "stop":
		return say.Format(lang, "catastrophe stop")
	}
	return ""
}

// closeMessage derives the result after costs from the net R, so both use the same cost. dist is the stop distance.
func closeMessage(sym string, days int, dist float64, o Outcome, lang ...string) string {
	l := ""
	if len(lang) > 0 {
		l = lang[0]
	}
	reason := exitReason(l, o.Exit)
	return say.Format(l, "%s swing closed: %s\nTrading days held: %d\nResult: %+.2f%% before costs, %+.2f%% after costs",
		sym, reason, days, 100*(o.ExitPrice/o.EntryPrice-1), 100*math.Expm1(o.NetR*dist/o.EntryPrice))
}

// evaluate replays the rule on one symbol's completed bars. It returns the records the
// journal lacks, and the messages of those that happened within messageWindow before now.
// A setup whose decision is after now gets no message, and neither does its close.
// Bars that close at or before start only warm up. status maps the journal's attempt ids to
// their status, so a recorded decision always stands; matured maps the attempt ids with an
// outcome to its Matured time, so a recorded exit always stands too.
// shortcut: a forecast older than the feed window is never resolved; fine while the loop
// runs hourly, revisit if the api stays down for weeks.
func (s PullbackSpec) evaluate(sym string, c []backtest.Candle, start, now time.Time, zone *time.Location, status map[string]string, matured map[string]time.Time) ([]Attempt, []Outcome, []pendingMessage) {
	var attempts []Attempt
	var outcomes []Outcome
	var messages []pendingMessage
	_, atr := backtest.Supertrend(c, s.Strategy.ATRPeriod, 1) // only its Wilder ATR
	busy := -1                                                // the last bar of the open trade
	for t := range c {
		date, decision := session(c[t].Time)
		if !decision.After(start) {
			continue
		}
		id := s.Experiment + "/" + sym + "/" + date
		st, seen := status[id]
		// a recorded forecast stands even when a revised bar no longer makes its bar a setup
		if st != "forecast" && !s.setup(c, t) {
			continue
		}
		a := Attempt{ID: id, Mode: "prospective", Experiment: s.Experiment,
			SpecSHA256: s.SHA256, Decision: decision, Expiry: decision.AddDate(0, 0, int(s.Timing.ExpiryDays.Value)),
			Received: now, Status: "forecast", Dir: 1}
		dist := s.Strategy.StopATR * atr[t]
		if st == "hold" || (!seen && t <= busy) {
			a.Status, a.Dir, a.Reason = "hold", 0, "busy"
		} else if m, ok := matured[a.ID]; ok {
			// the trade ends at the last bar that closes by its recorded exit, never at one recomputed from the feed
			busy = t
			for k := t + 1; k < len(c); k++ {
				if _, cl := session(c[k].Time); cl.After(m) {
					break
				}
				busy = k
			}
		} else {
			busy = len(c) // open until its exit bar completes
			if last, o, ok := s.trade(c, atr, t); ok {
				busy = last
				o.Attempt = a.ID
				outcomes = append(outcomes, o)
				if !now.Before(decision) && now.Sub(o.Matured) <= messageWindow {
					outcome, days, bar := o, last-t, c[last].Time
					messages = append(messages, newMessage(sym, "pullback-close", bar, func(lang string) string {
						return closeMessage(sym, days, dist, outcome, lang)
					}))
				}
			}
		}
		if !seen {
			attempts = append(attempts, a)
			if a.Status == "forecast" && !now.Before(decision) && now.Sub(decision) <= messageWindow {
				decisionAt, bar := decision, c[t].Time
				messages = append(messages, newMessage(sym, "pullback-setup", bar, func(lang string) string {
					return setupMessage(sym, decisionAt, dist, zone, lang)
				}))
			}
		}
	}
	return attempts, outcomes, messages
}

// Pullback journals the rule prospectively and queues one message per new trade and per close.
// The journal is its only record of the trades, so a restart repeats no attempt and no outcome.
type Pullback struct {
	Spec    PullbackSpec
	Feed    DailyFeed
	Journal string         // path
	Start   time.Time      // go-live; bars that close at or before it write nothing
	DB      *sql.DB        // holds the alert queue
	Zone    *time.Location // of the times in the messages
	Log     *slog.Logger
	Open    *OpenTrades // receives the open trades after each tick; may be nil
}

// Tick reads the journal, fetches every symbol, queues the messages and then appends the new
// attempts and outcomes. In this order a failed append is repeated by the next tick, and the
// alert id stops a second message. A failed queue write loses its messages and no journal row.
// It reads clock after each symbol's fetch, so Received never precedes the bars it saw.
// Every return stores the open trades, or the failure of the journal, in Open.
func (p *Pullback) Tick(ctx context.Context, clock func() time.Time) error {
	var open []OpenTrade
	failed := true
	defer func() { p.Open.Store(open, failed) }()
	b, err := os.ReadFile(p.Journal)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	j, err := ReadJournal(bytes.NewReader(b))
	if err != nil {
		return err
	}
	status, matured := map[string]string{}, map[string]time.Time{}
	for _, a := range j.Attempts {
		status[a.ID] = a.Status
	}
	for _, o := range j.Outcomes {
		matured[o.Attempt] = o.Matured
	}
	var attempts []Attempt
	var outcomes []Outcome
	var messages []pendingMessage
	var errs []error
	bars := map[string][]DailyCandle{} // of the symbols this tick read
	for _, sym := range p.Spec.Symbols {
		raw, err := p.Feed.Daily(ctx, sym)
		if err != nil {
			errs = append(errs, fmt.Errorf("pullback %s: %w", sym, err))
			continue
		}
		now := clock()
		c := completedDays(raw)
		// a short window makes no bar a setup, so the symbol would drop out of the journal silently
		if len(c) < p.Spec.Strategy.TrendSMA {
			errs = append(errs, fmt.Errorf("pullback %s: %d completed daily bars, need %d", sym, len(c), p.Spec.Strategy.TrendSMA))
			continue
		}
		bars[sym] = raw
		a, o, m := p.Spec.evaluate(sym, c, p.Start, now, p.Zone, status, matured)
		// a clock behind the feed would make Append refuse the whole batch, so only this
		// symbol's early attempts and their outcomes wait for a later tick
		early := map[string]bool{}
		a = slices.DeleteFunc(a, func(x Attempt) bool {
			early[x.ID] = x.Received.Before(x.Decision)
			return early[x.ID]
		})
		if n := len(early) - len(a); n > 0 {
			errs = append(errs, fmt.Errorf("pullback %s: %d attempts received before their decision; the clock is behind the feed", sym, n))
			o = slices.DeleteFunc(o, func(x Outcome) bool { return early[x.Attempt] })
		}
		attempts, outcomes, messages = append(attempts, a...), append(outcomes, o...), append(messages, m...)
	}
	if len(messages) > 0 {
		// the append below ignores a shutdown, so the queue write must too, or the message is lost
		qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := db.Write(qctx, p.DB, func(tx *sql.Tx) error {
			lang := ""
			if snap, err := settings.Load(qctx, tx); err == nil {
				lang = say.Language(snap.Values)
			}
			for _, m := range messages {
				ev := alert.Event{Kind: m.kind, Instrument: m.symbol, Timeframe: "H24", BarTime: m.bar, Message: m.render(lang), Language: lang}
				if err := alert.Enqueue(qctx, tx, ev); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			errs = append(errs, fmt.Errorf("pullback messages: %w", err))
		}
	}
	// without a record to append, the end of the journal and its folder are still checked
	if len(attempts)+len(outcomes) > 0 {
		err = Append(p.Journal, attempts, outcomes)
	} else if err = checkLineEnd(p.Journal, b); err == nil {
		_, err = os.Stat(filepath.Dir(p.Journal))
	}
	if failed = err != nil; !failed {
		j.Attempts, j.Outcomes = append(j.Attempts, attempts...), append(j.Outcomes, outcomes...)
		open = p.Spec.openTrades(j, bars, clock())
	}
	return errors.Join(append(errs, err)...)
}

// OpenTrade is a journaled forecast that has no outcome yet. Its prices are nil when the last tick could not
// read the index or the entry bar.
type OpenTrade struct {
	Instrument string    `json:"instrument"`
	EntryTime  time.Time `json:"entryTime"`
	EntryPrice *float64  `json:"entryPrice"`
	Price      *float64  `json:"price"` // the newest one the tick saw
}

// OpenTrades holds what the recorder's last finished tick left open. The recorder stores it and the swing
// route loads it. A nil or empty OpenTrades has no trade.
type OpenTrades struct{ p atomic.Pointer[openState] }

type openState struct {
	trades []OpenTrade
	failed bool
}

// Store replaces the state; failed means that the journal could not be read or written.
func (o *OpenTrades) Store(trades []OpenTrade, failed bool) {
	if o != nil {
		o.p.Store(&openState{trades, failed})
	}
}

func (o *OpenTrades) Load() (trades []OpenTrade, failed bool) {
	if o == nil {
		return nil, false
	}
	if s := o.p.Load(); s != nil {
		return s.trades, s.failed
	}
	return nil, false
}

// openTrades lists the forecasts of j without an outcome in the order of the spec's symbols. bars holds the
// raw bars of each index the tick read, with the forming bar. A trade is left out until its entry bar opens.
func (s PullbackSpec) openTrades(j Journal, bars map[string][]DailyCandle, now time.Time) []OpenTrade {
	done := map[string]bool{}
	for _, o := range j.Outcomes {
		done[o.Attempt] = true
	}
	var out []OpenTrade
	for _, sym := range s.Symbols {
		raw, read := bars[sym]
		raw = slices.DeleteFunc(slices.Clone(raw), func(b DailyCandle) bool { return weekendStub(b.Time) })
		for _, a := range j.Attempts {
			if a.Status != "forecast" || done[a.ID] || !strings.HasPrefix(a.ID, s.Experiment+"/"+sym+"/") {
				continue
			}
			t := OpenTrade{Instrument: sym, EntryTime: nominalEntry(a.Decision)}
			k := slices.IndexFunc(raw, func(b DailyCandle) bool { return !b.Time.Before(a.Decision) })
			if k > 0 {
				t.EntryTime, t.EntryPrice, t.Price = raw[k].Time, &raw[k].Open, &raw[len(raw)-1].Close
			} else if (read && k < 0) || now.Before(t.EntryTime) {
				continue // k is 0 when the window starts after the setup, so its first bar is not the entry bar
			}
			out = append(out, t)
		}
	}
	return out
}

// Run ticks at once and then every interval until ctx ends.
func (p *Pullback) Run(ctx context.Context, every time.Duration) {
	for {
		if err := p.Tick(ctx, func() time.Time { return time.Now().UTC() }); err != nil {
			p.Log.Error("pullback journal", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
