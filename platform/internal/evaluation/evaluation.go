// Package evaluation computes the read-only paper performance report.
package evaluation

import (
	"math"
	"sort"
	"time"

	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
)

type Strategy struct {
	ID        *int64  `json:"strategyId"`
	Name      *string `json:"strategyName"`
	DBVersion *int    `json:"strategyDbVersion"`
	Version   *string `json:"strategyVersion"`
}

type trade struct {
	Strategy
	entry, close string
	realized     float64
}

type Metrics struct {
	Trades         int       `json:"trades"`
	Wins           int       `json:"wins"`
	Losses         int       `json:"losses"`
	WinRatePct     *float64  `json:"winRatePct"`
	AvgWin         *float64  `json:"avgWin"`
	AvgLoss        *float64  `json:"avgLoss"`
	ProfitFactor   any       `json:"profitFactor"` // number, null or "inf"
	TotalRealized  float64   `json:"totalRealized"`
	MaxDrawdownPct float64   `json:"maxDrawdownPct"`
	EquityCurve    []float64 `json:"equityCurve"`
}

type Score struct {
	Strategy
	Metrics
	FirstTrade string `json:"firstTrade"`
	LastTrade  string `json:"lastTrade"`
}

func tradeMetrics(series []float64, equity float64) Metrics {
	m := Metrics{Trades: len(series), EquityCurve: []float64{equity}}
	peak := equity
	var gains, losses, drawdown float64
	for _, v := range series {
		if v > 0 {
			m.Wins++
			gains += v
		}
		if v < 0 {
			m.Losses++
			losses -= v
		}
		equity += v
		m.EquityCurve = append(m.EquityCurve, equity)
		peak = max(peak, equity)
		if peak > 0 {
			drawdown = max(drawdown, (peak-equity)/peak)
		}
	}
	m.MaxDrawdownPct = math.Round(drawdown*1000) / 10
	m.TotalRealized = gains - losses
	if m.Trades > 0 {
		m.WinRatePct = new(math.Round(float64(m.Wins)/float64(m.Trades)*1000) / 10)
	}
	if m.Wins > 0 {
		m.AvgWin = new(gains / float64(m.Wins))
		m.ProfitFactor = "inf"
	}
	if m.Losses > 0 {
		m.AvgLoss = new(-losses / float64(m.Losses))
		m.ProfitFactor = gains / losses
	}
	return m
}

func strategyScoreboard(trades []trade, balance float64) []Score {
	type key struct {
		id      int64
		version int
		hash    string
	}
	index := map[key]int{}
	out := []Score{}
	var realized [][]float64
	for _, t := range trades {
		var k key
		if t.ID != nil {
			k.id = *t.ID
			if t.DBVersion != nil {
				k.version = *t.DBVersion
			}
		} else if t.Version != nil {
			k.hash = *t.Version
		}
		i, ok := index[k]
		if !ok {
			i = len(out)
			index[k] = i
			out = append(out, Score{Strategy: t.Strategy, FirstTrade: t.entry, LastTrade: t.close})
			realized = append(realized, nil)
		}
		out[i].FirstTrade = min(out[i].FirstTrade, t.entry)
		out[i].LastTrade = max(out[i].LastTrade, t.close)
		realized[i] = append(realized[i], t.realized)
	}
	for i := range out {
		out[i].Metrics = tradeMetrics(realized[i], balance)
	}
	return out
}

// Math.round rounds negative ties towards positive infinity.
func jsRound(v float64) float64 {
	f := math.Floor(v)
	if v-f >= 0.5 {
		return f + 1
	}
	return f
}

// Node serializes non-finite percentages as null.
func finitePct(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func baselines(bars []indicator.Candle, gran string, from time.Time) (map[string]any, error) {
	if len(bars) < 20 {
		return nil, nil
	}
	if !from.IsZero() {
		stamp := from.UTC().Format(marketdata.EngineTime)
		i := sort.Search(len(bars), func(i int) bool { return bars[i].Time >= stamp })
		if i == len(bars) {
			last, err := time.Parse(time.RFC3339Nano, bars[i-1].Time)
			if err != nil {
				return nil, err
			}
			if from.After(last.Add(time.Duration(indicator.GranularityMillis(gran)) * time.Millisecond)) {
				return nil, nil
			}
			i--
		} else if i > 0 && bars[i].Time > stamp {
			i--
		}
		// Include the containing bar and twenty bars of warm-up in both returns.
		bars = bars[max(0, i-20):]
	}
	st, err := indicator.Supertrend(bars, 10, 3)
	if err != nil {
		return nil, err
	}
	flips := indicator.Flips(bars, st)
	var total float64
	for i := 1; i < len(flips); i++ {
		f := flips[i-1]
		dir := 1.0
		if f.Signal != "buy" {
			dir = -1
		}
		total += indicator.ToFixed(dir*(flips[i].Price-f.Price)/f.Price*100, 3)
	}
	first, last := bars[0], bars[len(bars)-1]
	following := finitePct(indicator.ToFixed(total, 3))
	var hold *float64
	if first.Close != 0 {
		hold = finitePct(jsRound((last.Close-first.Close)/first.Close*10000) / 100)
	}
	return map[string]any{
		"window":        map[string]any{"from": first.Time, "to": last.Time, "candles": len(bars)},
		"flipFollowing": map[string]any{"winRatePct": indicator.WinRate(flips), "totalReturnPct": following, "trades": len(flips)},
		"buyAndHold":    map[string]any{"totalReturnPct": hold},
	}, nil
}
