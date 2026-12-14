package indicator

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"time"
)

// STBar is one Supertrend bar. Valid is false in the warm-up before index period.
// Value is the lower band in an up trend and the upper band in a down trend.
type STBar struct {
	Valid bool
	Trend string
	Value float64
	ATR   float64
}

// Supertrend uses Wilder's ATR and starts with trend up and open bands.
// A band moves only when the new basic band tightens it or the previous close crossed it;
// the trend changes only when the close is strictly beyond a band.
func Supertrend(candles []Candle, period int, mult float64) ([]STBar, error) {
	n := len(candles)
	if n < period+2 {
		return nil, fmt.Errorf("need at least %d candles, got %d", period+2, n)
	}
	atr := ATR(candles, period)
	out := make([]STBar, n)
	upper, lower, trend := math.Inf(1), math.Inf(-1), "up"
	for i := period; i < n; i++ {
		c, prevClose := candles[i], candles[i-1].Close
		mid := (c.High + c.Low) / 2
		// float64() keeps arm64 from fusing the multiply-add; the trend decision compares bands exactly.
		basicUpper := mid + float64(mult*atr[i])
		basicLower := mid - float64(mult*atr[i])
		if basicUpper < upper || prevClose > upper {
			upper = basicUpper
		}
		if basicLower > lower || prevClose < lower {
			lower = basicLower
		}
		if c.Close > upper {
			trend = "up"
		} else if c.Close < lower {
			trend = "down"
		}
		value := lower
		if trend == "down" {
			value = upper
		}
		out[i] = STBar{true, trend, value, atr[i]}
	}
	return out, nil
}

type Flip struct {
	Index  int     `json:"index"`
	Time   string  `json:"time"`
	Signal string  `json:"signal"`
	Price  float64 `json:"price"`
}

// Flips lists each bar whose trend differs from a valid previous bar: buy on up, sell on down.
func Flips(candles []Candle, bars []STBar) []Flip {
	flips := []Flip{}
	for i := 1; i < len(bars); i++ {
		if !bars[i].Valid || !bars[i-1].Valid || bars[i].Trend == bars[i-1].Trend {
			continue
		}
		signal := "sell"
		if bars[i].Trend == "up" {
			signal = "buy"
		}
		flips = append(flips, Flip{i, candles[i].Time, signal, candles[i].Close})
	}
	return flips
}

// ADX is Wilder's ADX. Every slot is empty with 2*period bars or fewer; otherwise the slots before 2*period are.
// The seed is the mean of the set dx slots in [period, 2*period]; an empty dx slot counts as 0 afterwards.
func ADX(candles []Candle, period int) []float64 {
	n := len(candles)
	out := empty(n)
	if n <= 2*period {
		return out
	}
	p := float64(period)
	dx := empty(n)
	var trS, plusS, minusS float64
	for i := 1; i < n; i++ {
		c, prev := candles[i], candles[i-1]
		up, down := c.High-prev.High, prev.Low-c.Low
		var plus, minus float64
		if up > down && up > 0 {
			plus = up
		}
		if down > up && down > 0 {
			minus = down
		}
		tr := math.Max(c.High-c.Low, math.Max(math.Abs(c.High-prev.Close), math.Abs(c.Low-prev.Close)))
		if i <= period {
			trS += tr
			plusS += plus
			minusS += minus
		} else {
			trS = trS - trS/p + tr
			plusS = plusS - plusS/p + plus
			minusS = minusS - minusS/p + minus
		}
		if i >= period && trS > 0 {
			pdi, mdi := float64(plusS/trS*100), float64(minusS/trS*100)
			dx[i] = 0
			if pdi+mdi > 0 {
				dx[i] = math.Abs(pdi-mdi) / (pdi + mdi) * 100
			}
		}
	}
	var sum, count float64
	for _, x := range dx[period : 2*period+1] {
		if !math.IsNaN(x) {
			sum += x
			count++
		}
	}
	adx := sum / count // no set dx gives NaN, which stays NaN
	out[2*period] = adx
	for i := 2*period + 1; i < n; i++ {
		d := dx[i]
		if math.IsNaN(d) {
			d = 0
		}
		adx = (float64(adx*(p-1)) + d) / p
		out[i] = adx
	}
	return out
}

var granularityRe = regexp.MustCompile(`^([MH])(\d+)$`)

func granularityParts(g string) (string, int64) {
	m := granularityRe.FindStringSubmatch(g)
	if m == nil {
		return "5", 60000
	}
	if m[1] == "H" {
		return m[2], 3600000
	}
	return m[2], 60000
}

// GranularityMillis mirrors Node's granularityMs, including its five-minute fallback.
func GranularityMillis(g string) float64 {
	digits, unit := granularityParts(g)
	n, _ := strconv.ParseFloat(digits, 64) // Digits only. Overflow gives +Inf as in JS.
	return n * float64(unit)
}

// Resampling needs exact integer milliseconds and rejects overflow.
func granularityMs(g string) int64 {
	digits, unit := granularityParts(g)
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n > math.MaxInt64/unit {
		return 0
	}
	return n * unit
}

// Resample buckets completed bars by the target duration from the Unix epoch.
// Forming bars and bars with an unparseable time never enter a bucket. The last bucket
// is forming when it ends after the end of the last completed source bar.
// It returns nil when either duration is zero or does not fit in an int64.
func Resample(candles []Candle, from, to string) []Candle {
	toMs, fromMs := granularityMs(to), granularityMs(from)
	if toMs <= 0 || fromMs <= 0 {
		return nil // deliberate divergence: Node throws only on a zero target duration
	}
	buckets := map[int64]*Candle{}
	var keys []int64
	var lastSrc int64
	for _, c := range candles {
		if c.Forming {
			continue
		}
		t, err := time.Parse(time.RFC3339, c.Time)
		if err != nil {
			continue
		}
		ms := t.UnixMilli()
		lastSrc = ms + fromMs
		key := ms - ((ms%toMs)+toMs)%toMs
		b, ok := buckets[key]
		if !ok {
			buckets[key] = &Candle{Time: time.UnixMilli(key).UTC().Format("2006-01-02T15:04:05.000Z"),
				Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume}
			keys = append(keys, key)
			continue
		}
		b.High, b.Low, b.Close = math.Max(b.High, c.High), math.Min(b.Low, c.Low), c.Close
		b.Volume += c.Volume
	}
	slices.Sort(keys)
	out := make([]Candle, len(keys))
	for i, k := range keys {
		out[i] = *buckets[k]
	}
	if len(keys) > 0 && keys[len(keys)-1]+toMs > lastSrc {
		out[len(out)-1].Forming = true
	}
	return out
}

type HTFResult struct {
	Trend   string  `json:"trend"`
	Value   float64 `json:"value"`
	Candles int     `json:"candles"`
}

// HTF is the Supertrend of the last completed resampled bar, nil with fewer than period+2 completed buckets.
func HTF(candles []Candle, from, to string, period int, mult float64) *HTFResult {
	var coarse []Candle
	for _, c := range Resample(candles, from, to) {
		if !c.Forming {
			coarse = append(coarse, c)
		}
	}
	bars, err := Supertrend(coarse, period, mult)
	if err != nil {
		return nil
	}
	last := bars[len(bars)-1]
	return &HTFResult{last.Trend, ToFixed(last.Value, 4), len(coarse)}
}

// ToFixed rounds like JavaScript Number(v.toFixed(d)): to d decimals on the exact binary value,
// an exact tie away from zero. NaN and infinities return unchanged, as in JavaScript.
func ToFixed(v float64, d int) float64 {
	if v == 0 {
		return 0 // JavaScript (-0).toFixed(d) has no minus sign
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v // big.Rat.SetFloat64 gives nil for these
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(d)), nil)
	r := new(big.Rat).SetFloat64(math.Abs(v))
	r.Add(r.Mul(r, new(big.Rat).SetInt(scale)), big.NewRat(1, 2))
	n := new(big.Int).Quo(r.Num(), r.Denom())
	f, _ := new(big.Rat).SetFrac(n, scale).Float64()
	return math.Copysign(f, v)
}
