package indicator

// WinRate is the engine's backtestFlips win rate: each flip enters at its price and exits at the next flip's
// price; the last trade stays open and does not count, so no candle is read. A closed trade wins when its return
// in percent, rounded to 3 decimals, is above 0. The rate is wins over closed trades in percent, rounded to 1
// decimal, nil without a closed trade.
func WinRate(flips []Flip) *float64 {
	if len(flips) < 2 {
		return nil
	}
	wins := 0
	for i, f := range flips[:len(flips)-1] {
		dir := 1.0
		if f.Signal != "buy" {
			dir = -1
		}
		if ToFixed(dir*(flips[i+1].Price-f.Price)/f.Price*100, 3) > 0 {
			wins++
		}
	}
	r := ToFixed(float64(wins)/float64(len(flips)-1)*100, 1)
	return &r
}
