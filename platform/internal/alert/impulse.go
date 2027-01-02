package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const impulseFoldWindow = 10 * time.Minute

// impulseFactBars holds a full UTC day of M1 bars and one earlier bar, which shows that the day is complete.
const impulseFactBars = 1441

// DirectionText translates a signal direction word from the catalogue; an unknown word stays as it is.
func DirectionText(lang, word string) string {
	switch word {
	case "buy":
		return say.Format(lang, "buy")
	case "sell":
		return say.Format(lang, "sell")
	case "BUY":
		return say.Format(lang, "BUY")
	case "SELL":
		return say.Format(lang, "SELL")
	case "UP":
		return say.Format(lang, "UP")
	case "DOWN":
		return say.Format(lang, "DOWN")
	}
	return word
}

// regimeText translates the EMA regime word; an unknown word stays as it is.
func regimeText(lang, regime string) string {
	switch regime {
	case "bull":
		return say.Format(lang, "bull")
	case "bear":
		return say.Format(lang, "bear")
	}
	return regime
}

type impulseSettings struct {
	Mult, Period, CooldownBars float64
}

// Node applies Number to each setting independently before checking its range.
func impulseKnobs(values map[string]any) impulseSettings {
	number := func(key string, fallback, minimum float64, integer bool) float64 {
		raw, present := values[key]
		// JS joins arrays before conversion. Commas and boolean text aren't numeric.
		for {
			items, array := raw.([]any)
			if !array {
				break
			}
			if len(items) == 0 {
				raw = ""
				break
			}
			if len(items) > 1 {
				return fallback
			}
			raw = items[0]
			if _, boolean := raw.(bool); boolean {
				return fallback
			}
		}
		x, ok := raw.(float64)
		switch v := raw.(type) {
		case string:
			// ECMAScript whitespace includes BOM and excludes U+0085.
			s := strings.TrimFunc(v, func(r rune) bool {
				return r == '\ufeff' || r != '\u0085' && unicode.IsSpace(r)
			})
			switch {
			case s == "":
				x, ok = 0, true
			case strings.ContainsAny(s, "_pP"): // Go digit separators and hex floats
				return fallback
			case len(s) >= 2 && s[0] == '0' && strings.ContainsRune("xXoObB", rune(s[1])):
				n, valid := new(big.Int).SetString(s, 0)
				if !valid {
					return fallback
				}
				x, _ = n.Float64()
				ok = true
			default:
				n, err := strconv.ParseFloat(s, 64)
				x, ok = n, err == nil
			}
		case bool:
			ok = true
			if v {
				x = 1
			}
		case nil:
			ok = present
		}
		if ok && x >= minimum && !math.IsInf(x, 0) && (!integer || math.Trunc(x) == x) {
			return x
		}
		return fallback
	}
	return impulseSettings{
		Mult:         number("impulseVolMult", 2, 1, false),
		Period:       number("impulseVolWindow", 20, 1, true),
		CooldownBars: number("impulseCooldownBars", 10, 0, true),
	}
}

// ImpulseCooldownBars is the impulse cooldown in bars that the impulse rule applies for values.
func ImpulseCooldownBars(values map[string]any) float64 { return impulseKnobs(values).CooldownBars }

type impulseInput struct {
	Instrument, Granularity string
	Settings                map[string]any
	History                 []Signal
	Notify, FlipSent        bool
	Location                *time.Location
	longWindowMean          *float64
}

type impulseDecision struct {
	Reason string
	Row    *Signal
	Event  *Event
}

// decideImpulse replays closed candles in ascending order with an explicit local zone.
// Row assumes success when Event is present. Neither result is persisted or sent.
func decideImpulse(in impulseInput, closed []marketdata.Candle) impulseDecision {
	d, _ := decideImpulseHit(in, closed)
	return d
}

// decideImpulseHit is decideImpulse that also returns the impulse hit it decided on. The hit stays out of
// impulseDecision because the Node fixture tests compare the decision as a whole.
func decideImpulseHit(in impulseInput, closed []marketdata.Candle) (impulseDecision, indicator.Impulse) {
	const kind = "volume-impulse"
	k := impulseKnobs(in.Settings)
	hit, reason := impulseHit(in, closed)
	if reason != "" {
		return impulseDecision{Reason: reason}, hit
	}
	at := closed[len(closed)-1].Time
	var latest time.Time
	for _, s := range in.History {
		if s.Instrument == in.Instrument && s.Granularity == in.Granularity && s.Kind == kind && s.Time.After(latest) {
			latest = s.Time
		}
	}
	if latest.Equal(at) {
		return impulseDecision{Reason: "already processed"}, hit
	}
	if !latest.IsZero() && float64(at.UnixMilli()-latest.UnixMilli()) <= k.CooldownBars*indicator.GranularityMillis(in.Granularity) {
		return impulseDecision{Reason: "impulse cooldown"}, hit
	}

	row := &Signal{Instrument: in.Instrument, Granularity: in.Granularity, Kind: kind, Time: at, Signal: "buy", Price: &hit.Price}
	if hit.Direction == "down" {
		row.Signal = "sell"
	}
	if reason := marketdata.NoTradeReason(in.Settings, in.Instrument, in.Granularity, at, closed); reason != "" {
		verdict := "muted"
		row.Verdict, row.Reason = &verdict, &reason
		return impulseDecision{Reason: reason, Row: row}, hit
	}
	if in.FlipSent || !in.Notify {
		reason := "recorded (notify off)"
		if in.FlipSent {
			reason = "flip alert already sent"
		}
		row.Reason = &reason
		return impulseDecision{Reason: reason, Row: row}, hit
	}

	// Either timeframe can be processed first, regardless of bar time.
	for _, s := range in.History {
		if s.Kind == kind && s.Notified == 1 && s.Instrument == row.Instrument && s.Signal == row.Signal &&
			s.Granularity != row.Granularity && at.Sub(s.Time).Abs() <= impulseFoldWindow {
			reason := "impulse alert already sent on " + s.Granularity
			row.Reason = &reason
			return impulseDecision{Reason: reason, Row: row}, hit
		}
	}

	verdict, reason := "alert", "volume impulse"
	row.Verdict, row.Reason, row.Notified = &verdict, &reason, 1
	base, _ := in.Settings["consoleUrl"].(string)
	// JSON uses the same decimal and exponent cutoffs as JS for finite numbers.
	decimal := func(n float64) string {
		b, _ := json.Marshal(n)
		return string(b)
	}
	lang := say.Language(in.Settings)
	msg := say.Format(lang, "%s %s volume impulse %s @ %s — 2 bars >=%sx avg volume (last %sx), %s",
		in.Instrument, in.Granularity, DirectionText(lang, strings.ToUpper(hit.Direction)), decimal(hit.Price), decimal(k.Mult),
		decimal(hit.VolRatio), at.In(in.Location).Format("15:04"))
	return impulseDecision{Row: row, Event: &Event{
		Instrument: in.Instrument, Timeframe: in.Granularity, Kind: kind, BarTime: at, Message: msg,
		DeepLink: DeepLink(base, in.Instrument, in.Granularity, at, kind), Language: lang,
	}}, hit
}

// impulseHit is the one impulse candidate on the last closed bar, or the reason there is none.
func impulseHit(in impulseInput, closed []marketdata.Candle) (indicator.Impulse, string) {
	k := impulseKnobs(in.Settings)
	if len(closed) < 3 || (in.longWindowMean == nil && k.Period > float64(len(closed)-2)) {
		return indicator.Impulse{}, "insufficient history"
	}
	// Exactly one candidate. Recorded history, not earlier detections, controls cooldown.
	period := int(k.Period)
	var tail []indicator.Candle
	if in.longWindowMean != nil {
		// Only the mean enters impulse detection. Keep the original bars for ATR.
		period = 1
		tail = marketdata.IndicatorCandles(closed[len(closed)-3:])
		tail[0].Volume = *in.longWindowMean
	} else {
		tail = marketdata.IndicatorCandles(closed[len(closed)-period-2:])
	}
	hits := indicator.Impulses(tail, k.Mult, period, 0)
	if len(hits) == 0 {
		return indicator.Impulse{}, "no impulse"
	}
	return hits[0], ""
}

// BotImpulse applies the impulse rule with notify off and the no-trade gate off to the last bar of closed, the
// pair's signal window through that bar. Node's processImpulseAlert has no no-trade mute, so a thin-hour or
// wide-spread impulse is a bot event and starts the cooldown; the paper gate still refuses the open. history
// replaces the stored signals as the cooldown source. It returns the impulse when the rule records it, else nil.
// tx reads the long-window mean when the configured period exceeds the window.
func BotImpulse(ctx context.Context, tx *sql.Tx, values map[string]any, inst, gran string, closed []marketdata.Candle, history []Signal) (*indicator.Impulse, error) {
	if settings.NoSignals(inst) {
		return nil, nil // as in recordPass, each opening would be an impulse
	}
	ungated := map[string]any{}
	maps.Copy(ungated, values)
	ungated[settings.NoTradeGate] = false
	in := impulseInput{Instrument: inst, Granularity: gran, Settings: ungated, History: history}
	if ok, err := impulseMean(ctx, tx, &in, closed); err != nil || !ok {
		return nil, err
	}
	d, hit := decideImpulseHit(in, closed)
	if d.Row == nil {
		return nil, nil
	}
	return &hit, nil
}

// The notify-off hook stores only newly muted impulses. Other candidates retain their replay-only behavior.
func recordMutedImpulse(ctx context.Context, tx *sql.Tx, inst, gran string, values map[string]any, cs []marketdata.Candle) error {
	if values[settings.NoTradeGate] == false {
		return nil
	}
	in := impulseInput{Instrument: inst, Granularity: gran, Settings: values}
	ok, err := impulseMean(ctx, tx, &in, cs)
	if err != nil || !ok {
		return err
	}
	if in.History, err = impulseHistory(ctx, tx, inst, gran, cs); err != nil {
		return err
	}
	r := decideImpulse(in, cs).Row
	if r == nil || r.Verdict == nil || *r.Verdict != "muted" {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, verdict, reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, inst, gran, db.TS(r.Time), r.Kind, r.Signal, r.Price, r.Verdict, r.Reason)
	return err
}

// sendImpulse records the pair's impulse and enqueues its event in tx, unless the pair is muted. flipSent marks a flip
// event enqueued in the same transaction, which takes the cycle's one notification.
func sendImpulse(ctx context.Context, tx *sql.Tx, n *Notify, inst, gran string, values map[string]any, cs []marketdata.Candle, flipSent bool) error {
	in := impulseInput{Instrument: inst, Granularity: gran, Settings: values, Notify: !pairMuted(values, inst, gran), FlipSent: flipSent, Location: n.Location}
	ok, err := impulseMean(ctx, tx, &in, cs)
	if err != nil || !ok {
		return err
	}
	dec, err := storeImpulse(ctx, tx, in, cs)
	if err != nil || dec.Event == nil {
		return err
	}
	history, err := marketdata.Through(ctx, tx, inst, gran, dec.Event.BarTime, impulseFactBars)
	if err != nil {
		return err
	}
	if facts := impulseFacts(dec.Row, cs, history, dec.Event.Language); facts != "" {
		dec.Event.Message += "\n" + facts
	}
	return Enqueue(ctx, tx, *dec.Event)
}

// impulseFacts is the second line of the sent impulse text, "" when no fact has a value. window is the signal
// window of the impulse bar and gives the invalidation. history holds the newest impulseFactBars stored bars
// through the same bar and gives the other facts.
func impulseFacts(r *Signal, window, history []marketdata.Candle, lang ...string) string {
	l := ""
	if len(lang) > 0 {
		l = lang[0]
	}
	var facts []string
	add := func(text string) { facts = append(facts, text) }
	up, bars := r.Signal == "buy", marketdata.IndicatorCandles(history)
	// Without a bar before the UTC day, the start of the day can be missing from the store.
	wholeDay := history[0].Time.Before(r.Time.Truncate(24 * time.Hour))
	if s := indicator.AxisSnapshot(bars, r.Instrument, r.Granularity, ""); s != nil {
		if v := s.Axes.Direction.EMARegime; v != nil {
			add(say.Format(l, "%s regime", regimeText(l, *v)))
		}
		if v := s.Axes.TrendStrength.ADX; v != nil {
			add(say.Format(l, "ADX %.1f", *v))
		}
		if v := s.Axes.Location.VWAPDistATR; v != nil && wholeDay {
			add(say.Format(l, "VWAP %+.2f ATR", *v))
		}
		if v := s.Axes.Exhaustion.RSI; v != nil {
			add(say.Format(l, "RSI %.1f", *v))
		}
	}
	if s := indicator.Summary(bars); s != nil && wholeDay {
		// The summary rounds its ATR to four decimals, too coarse for an FX pair on M1.
		atr := indicator.ATR(bars, 14)[len(bars)-1]
		switch {
		case !(atr > 0):
		case up:
			add(say.Format(l, "%.2f ATR below day high", (s.Extremes.DayHigh-s.Close)/atr))
		default:
			add(say.Format(l, "%.2f ATR above day low", (s.Close-s.Extremes.DayLow)/atr))
		}
	}
	// An error means fewer bars than the supertrend needs. The printed line has the trend of the impulse and is never on
	// the winning side of the close. The trend alone does not ensure this: a long wick on a flip bar can lift the lower
	// band above the close.
	if st, err := indicator.Supertrend(marketdata.IndicatorCandles(window), 10, 3); err == nil {
		last, price := st[len(st)-1], window[len(window)-1].Close
		line := indicator.ToFixed(last.Value, 5)
		if (last.Trend == "up") == up && (line == price || (line < price) == up) {
			add(say.Format(l, "invalidation %s", strconv.FormatFloat(line, 'f', -1, 64)))
		}
	}
	return strings.Join(facts, ", ")
}

// impulseMean sets in.longWindowMean when the configured period exceeds the flip window. It aggregates only the
// preceding volumes in SQLite instead of allocating up to MaxInt32 bars. It reports false when the store holds
// fewer bars than the period, so no impulse can be decided.
func impulseMean(ctx context.Context, tx *sql.Tx, in *impulseInput, cs []marketdata.Candle) (bool, error) {
	period := impulseKnobs(in.Settings).Period
	if len(cs) != marketdata.SignalWindow || period <= float64(len(cs)-2) {
		return true, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT avg(coalesce(volume,0)) FROM (
		SELECT volume FROM candles WHERE instrument=? AND granularity=? AND time<?
		ORDER BY time DESC LIMIT ?) HAVING count(*)=?`,
		in.Instrument, in.Granularity, db.TS(cs[len(cs)-2].Time), int64(period), int64(period)).Scan(&in.longWindowMean)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// impulseHistory reads the stored rows decideImpulse uses for the candidate on the last closed bar: the newest
// impulse of the pair, whatever its outcome, and the sent impulses of the instrument on other timeframes inside
// the fold window. All rows come oldest first, ties by timeframe name. decideImpulse folds on the first match,
// so the fold reason names the oldest matching timeframe.
func impulseHistory(ctx context.Context, tx *sql.Tx, inst, gran string, closed []marketdata.Candle) ([]Signal, error) {
	var at time.Time
	if len(closed) > 0 {
		at = closed[len(closed)-1].Time
	}
	rows, err := tx.QueryContext(ctx, `SELECT * FROM (SELECT granularity, time, signal, notified FROM signals
			WHERE instrument=? AND granularity=? AND kind='volume-impulse' ORDER BY time DESC LIMIT 1)
		UNION ALL SELECT granularity, time, signal, notified FROM signals WHERE instrument=? AND granularity!=?
			AND kind='volume-impulse' AND notified=1 AND time BETWEEN ? AND ?
		ORDER BY time, granularity`,
		inst, gran, inst, gran, db.TS(at.Add(-impulseFoldWindow)), db.TS(at.Add(impulseFoldWindow)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Signal
	for rows.Next() {
		s := Signal{Instrument: inst, Kind: "volume-impulse"}
		if err := rows.Scan(&s.Granularity, &s.Time, &s.Signal, &s.Notified); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// storeImpulse decides the candidate from the stored impulse history and records its proposed row in tx, so a
// restart keeps the cooldown, the sent-flip suppression and the cross-timeframe fold. in.History is replaced.
// A present Event is the would-send result; storeImpulse never enqueues or sends it.
// With an Event, the stored row already carries notified=1 at decision time, and later decisions fold on it.
// A caller must therefore commit tx together with the outbox enqueue of that Event.
func storeImpulse(ctx context.Context, tx *sql.Tx, in impulseInput, closed []marketdata.Candle) (impulseDecision, error) {
	var err error
	if in.History, err = impulseHistory(ctx, tx, in.Instrument, in.Granularity, closed); err != nil {
		return impulseDecision{}, err
	}
	dec := decideImpulse(in, closed)
	if r := dec.Row; r != nil {
		// No ON CONFLICT: decideImpulse skips every bar at or before a stored impulse of the pair.
		_, err = tx.ExecContext(ctx, `INSERT INTO signals (instrument, granularity, time, kind, signal, price, verdict, reason, notified)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.Instrument, r.Granularity, db.TS(r.Time), r.Kind, r.Signal, r.Price, r.Verdict, r.Reason, r.Notified)
	}
	return dec, err
}
