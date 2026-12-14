package alert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const impulseFoldWindow = 10 * time.Minute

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
	const kind = "volume-impulse"
	k := impulseKnobs(in.Settings)
	if len(closed) < 3 || (in.longWindowMean == nil && k.Period > float64(len(closed)-2)) {
		return impulseDecision{Reason: "insufficient history"}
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
		return impulseDecision{Reason: "no impulse"}
	}
	hit := hits[0]
	at := closed[len(closed)-1].Time
	var latest time.Time
	for _, s := range in.History {
		if s.Instrument == in.Instrument && s.Granularity == in.Granularity && s.Kind == kind && s.Time.After(latest) {
			latest = s.Time
		}
	}
	if latest.Equal(at) {
		return impulseDecision{Reason: "already processed"}
	}
	if !latest.IsZero() && float64(at.UnixMilli()-latest.UnixMilli()) <= k.CooldownBars*indicator.GranularityMillis(in.Granularity) {
		return impulseDecision{Reason: "impulse cooldown"}
	}

	row := &Signal{Instrument: in.Instrument, Granularity: in.Granularity, Kind: kind, Time: at, Signal: "buy", Price: &hit.Price}
	if hit.Direction == "down" {
		row.Signal = "sell"
	}
	if reason := marketdata.NoTradeReason(in.Settings, in.Instrument, in.Granularity, at, closed); reason != "" {
		verdict := "muted"
		row.Verdict, row.Reason = &verdict, &reason
		return impulseDecision{Reason: reason, Row: row}
	}
	if in.FlipSent || !in.Notify {
		reason := "recorded (notify off)"
		if in.FlipSent {
			reason = "flip alert already sent"
		}
		row.Reason = &reason
		return impulseDecision{Reason: reason, Row: row}
	}

	// Either timeframe can be processed first, regardless of bar time.
	for _, s := range in.History {
		if s.Kind == kind && s.Notified == 1 && s.Instrument == row.Instrument && s.Signal == row.Signal &&
			s.Granularity != row.Granularity && at.Sub(s.Time).Abs() <= impulseFoldWindow {
			reason := "impulse alert already sent on " + s.Granularity
			row.Reason = &reason
			return impulseDecision{Reason: reason, Row: row}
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
	msg := fmt.Sprintf("%s %s volume impulse %s @ %s — 2 bars >=%sx avg volume (last %sx), %s",
		in.Instrument, in.Granularity, strings.ToUpper(hit.Direction), decimal(hit.Price), decimal(k.Mult),
		decimal(hit.VolRatio), at.In(in.Location).Format("15:04"))
	return impulseDecision{Row: row, Event: &Event{
		Instrument: in.Instrument, Timeframe: in.Granularity, Kind: kind, BarTime: at, Message: msg,
		DeepLink: DeepLink(base, in.Instrument, in.Granularity, at, kind),
	}}
}

// The notify-off hook stores only newly muted impulses. Other candidates retain their replay-only behavior.
func recordMutedImpulse(ctx context.Context, tx *sql.Tx, inst, gran string, values map[string]any, cs []marketdata.Candle) error {
	if values[settings.NoTradeGate] == false {
		return nil
	}
	in := impulseInput{Instrument: inst, Granularity: gran, Settings: values}
	// A configured period can exceed the flip window. Aggregate only the preceding
	// volumes in SQLite instead of allocating up to MaxInt32 bars.
	if period := impulseKnobs(values).Period; len(cs) == marketdata.SignalWindow && period > float64(len(cs)-2) {
		err := tx.QueryRowContext(ctx, `SELECT avg(coalesce(volume,0)) FROM (
			SELECT volume FROM candles WHERE instrument=? AND granularity=? AND time<?
			ORDER BY time DESC LIMIT ?) HAVING count(*)=?`,
			inst, gran, db.TS(cs[len(cs)-2].Time), int64(period), int64(period)).Scan(&in.longWindowMean)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	last := Signal{Instrument: inst, Granularity: gran, Kind: "volume-impulse"}
	err := tx.QueryRowContext(ctx, `SELECT time FROM signals WHERE instrument=? AND granularity=? AND kind=?
		ORDER BY time DESC LIMIT 1`, inst, gran, last.Kind).Scan(&last.Time)
	if err == nil {
		in.History = []Signal{last}
	} else if !errors.Is(err, sql.ErrNoRows) {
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
