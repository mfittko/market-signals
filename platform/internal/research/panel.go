package research

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/backtest"
)

// PanelExport is one owner export; its sha256 is null until the export exists.
type PanelExport struct {
	Path   string  `json:"path"`
	SHA256 *string `json:"sha256"`
}

// PanelSpec is the frozen contract of the prediction panel study.
type PanelSpec struct {
	ID          string      `json:"id"`
	Questions   []string    `json:"questions"`
	Predictions PanelExport `json:"predictions"`
	Candles     PanelExport `json:"candles"`
	Population  struct {
		Runs          Note `json:"runs"`
		Success       Note `json:"success"`
		CandleSeconds struct {
			Seconds map[string]int `json:"seconds"`
			Label   string         `json:"label"`
			Source  string         `json:"source"`
		} `json:"candleSeconds"`
		Exclusions    Note  `json:"exclusions"`
		WindowGap     Note  `json:"windowGap"`
		MinGapSeconds Value `json:"minGapSeconds"`
		Tables        Note  `json:"tables"`
	} `json:"population"`
	Measures struct {
		Window           Note  `json:"window"`
		Move             Note  `json:"move"`
		Rounding         Note  `json:"rounding"`
		Terciles         Note  `json:"terciles"`
		AbsMove          Note  `json:"absMove"`
		Excursion        Note  `json:"excursion"`
		ExcursionSpreads Value `json:"excursionSpreads"`
		HitRate          Note  `json:"hitRate"`
		BaseRate         Note  `json:"baseRate"`
		Brier            Note  `json:"brier"`
		Days             Note  `json:"days"`
		BlockDays        Value `json:"blockDays"`
		BootstrapReps    Value `json:"bootstrapReps"`
		Seed             Value `json:"seed"`
		CI               Note  `json:"ci"`
	} `json:"measures"`
	Decisions struct {
		Question1   Note  `json:"question1"`
		Question2   Note  `json:"question2"`
		SmallGroups Note  `json:"smallGroups"`
		MinRuns     Value `json:"minRuns"`
		MinDays     Value `json:"minDays"`
	} `json:"decisions"`
}

// declared lists every labelled spec entry with its printed value, for the check and the report.
func (s PanelSpec) declared() []struct{ name, value, label, source string } {
	type entry = struct{ name, value, label, source string }
	rule := func(name string, n Note) entry { return entry{name, "rule", n.Label, n.Source} }
	num := func(name string, v Value) entry { return entry{name, fmt.Sprint(v.Value), v.Label, v.Source} }
	p, m, d := s.Population, s.Measures, s.Decisions
	return []entry{
		rule("runs", p.Runs), rule("success", p.Success),
		{"candleSeconds", strings.TrimPrefix(fmt.Sprint(p.CandleSeconds.Seconds), "map"), p.CandleSeconds.Label, p.CandleSeconds.Source},
		rule("exclusions", p.Exclusions), rule("windowGap", p.WindowGap), num("minGapSeconds", p.MinGapSeconds), rule("tables", p.Tables),
		rule("window", m.Window), rule("move", m.Move), rule("rounding", m.Rounding), rule("terciles", m.Terciles),
		rule("absMove", m.AbsMove), rule("excursion", m.Excursion), num("excursionSpreads", m.ExcursionSpreads),
		rule("hitRate", m.HitRate), rule("baseRate", m.BaseRate), rule("brier", m.Brier), rule("days", m.Days),
		num("blockDays", m.BlockDays), num("bootstrapReps", m.BootstrapReps), num("seed", m.Seed), rule("ci", m.CI),
		rule("question1", d.Question1), rule("question2", d.Question2), rule("smallGroups", d.SmallGroups),
		num("minRuns", d.MinRuns), num("minDays", d.MinDays),
	}
}

// ParsePanelSpec decodes the spec and refuses an unknown field, an unlabelled value, a
// count that is not a whole number >= 1, a candle duration or an excursion threshold that
// is not above 0 and a negative or fractional seed.
func ParsePanelSpec(b []byte) (PanelSpec, error) {
	var s PanelSpec
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, fmt.Errorf("panel spec: %w", err)
	}
	var ls []labelled
	for _, v := range s.declared() {
		ls = append(ls, labelled{v.name, v.label, v.source})
	}
	if err := checkLabels(ls); err != nil {
		return s, fmt.Errorf("panel %w", err)
	}
	m := s.Measures
	for _, v := range []float64{s.Population.MinGapSeconds.Value, m.BlockDays.Value, m.BootstrapReps.Value, s.Decisions.MinRuns.Value, s.Decisions.MinDays.Value} {
		if v < 1 || v != math.Trunc(v) {
			return s, errors.New("panel spec: minGapSeconds, blockDays, bootstrapReps, minRuns and minDays must be whole numbers >= 1")
		}
	}
	secs := slices.Collect(maps.Values(s.Population.CandleSeconds.Seconds))
	switch {
	case len(secs) == 0 || slices.Min(secs) < 1:
		return s, errors.New("panel spec: candleSeconds needs a duration above 0 for each granularity")
	case m.ExcursionSpreads.Value <= 0:
		return s, errors.New("panel spec: excursionSpreads must be > 0")
	case m.Seed.Value < 0 || m.Seed.Value != math.Trunc(m.Seed.Value):
		return s, errors.New("panel spec: seed must be a whole number >= 0")
	}
	return s, nil
}

const (
	panelNewStudy = "a new export is a new study"
	panelFix      = "restore the original export or change the spec in a reviewed commit; " + panelNewStudy
)

var panelHeader = []string{"instrument", "granularity", "candle_time", "forming", "price", "horizon_bars", "asked_at", "action", "probabilities"}

// panelRun is one stored run of the prediction panel.
type panelRun struct {
	Instrument, Granularity string
	Forming, Priced         bool
	Horizon                 int64
	Asked                   time.Time
	Action                  string // long | short | no_trade
	Probs                   struct {
		Long    *float64 `json:"long"`
		Short   *float64 `json:"short"`
		NoTrade *float64 `json:"no_trade"`
	}
}

// loadPanelRuns reads the prediction export and refuses a malformed row by its line.
func loadPanelRuns(b []byte) ([]panelRun, error) {
	cr := csv.NewReader(bytes.NewReader(b))
	rec, err := cr.Read()
	if err != nil || !slices.Equal(rec, panelHeader) {
		return nil, fmt.Errorf("predictions: header %v (%v), want %v; %s", rec, err, panelHeader, panelFix)
	}
	var out []panelRun
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("predictions: %w; %s", err, panelFix)
		}
		line, _ := cr.FieldPos(0)
		r := panelRun{Instrument: rec[0], Granularity: rec[1], Forming: rec[3] == "1", Priced: rec[4] != "", Action: rec[7]}
		_, candleErr := time.Parse(time.RFC3339Nano, rec[2])
		price, priceErr := strconv.ParseFloat(cmp.Or(rec[4], "0"), 64)
		var horizonErr, askedErr error
		r.Horizon, horizonErr = strconv.ParseInt(rec[5], 10, 16) // 16 bits keep the window inside time.Duration
		r.Asked, askedErr = time.Parse(time.RFC3339Nano, rec[6])
		probsErr := json.Unmarshal([]byte(rec[8]), &r.Probs)
		for k, ok := range []bool{
			// both names land raw in a markdown table cell
			!strings.ContainsAny(rec[0], "|\r\n<"), !strings.ContainsAny(rec[1], "|\r\n<"),
			candleErr == nil, rec[3] == "0" || rec[3] == "1",
			priceErr == nil && !math.IsNaN(price) && !math.IsInf(price, 0),
			horizonErr == nil && r.Horizon > 0, askedErr == nil,
			slices.Contains([]string{"long", "short", "no_trade"}, rec[7]), probsErr == nil,
		} {
			if !ok {
				return nil, fmt.Errorf("predictions line %d: malformed %s %q; %s", line, panelHeader[k], rec[k], panelFix)
			}
		}
		out = append(out, r)
	}
}

// panelBars are the M1 bid and ask bars of one instrument, on the same times.
type panelBars struct{ bid, ask []backtest.Candle }

// loadPanelBars splits the candle export by instrument and gives each part to loadHashed.
func loadPanelBars(b []byte) (map[string]panelBars, error) {
	cr := csv.NewReader(bytes.NewReader(b))
	rec, err := cr.Read()
	if err != nil || !slices.Equal(rec, header) {
		return nil, fmt.Errorf("candles: header %v (%v), want %v; %s", rec, err, header, panelFix)
	}
	type part struct {
		buf bytes.Buffer
		w   *csv.Writer
	}
	parts := map[string]*part{}
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("candles: %w; %s", err, panelFix)
		}
		p := parts[rec[0]]
		if p == nil {
			p = &part{}
			p.w = csv.NewWriter(&p.buf)
			p.w.Write(header) // a bytes.Buffer never fails
			parts[rec[0]] = p
		}
		p.w.Write(rec)
	}
	out := map[string]panelBars{}
	for _, inst := range slices.Sorted(maps.Keys(parts)) {
		p := parts[inst]
		p.w.Flush()
		var s Spec
		s.Instrument.Name, s.Feed.Granularity = inst, "M1"
		bid, ask, _, err := loadHashed(s, &p.buf)
		if err != nil {
			// loadHashed counts the lines of the part
			return nil, fmt.Errorf("candles, header and %s rows only: %w; %s", inst, err, panelNewStudy)
		}
		out[inst] = panelBars{bid, ask}
	}
	return out, nil
}

// nano rounds to 9 decimals, the preregistered guard against binary float error.
func nano(x float64) float64 { return math.Round(x*1e9) / 1e9 }

// panelReasons are the exclusion reasons, in the order they are checked.
var panelReasons = []string{"no_price", "invalid_probabilities", "unsupported_granularity", "no_candles", "censored", "window_gap", "no_spread"}

// panelScored is a run with its outcome.
type panelScored struct {
	panelRun
	NoTrade   float64
	Move      float64 // in price units, signed
	AbsMove   float64 // in spreads
	Excursion bool    // the excursion reaches the spec's number of spreads
}

// scorePanelRun measures the run on its instrument's bars, or returns the first exclusion
// reason that applies.
func scorePanelRun(s PanelSpec, r panelRun, b panelBars) (panelScored, string) {
	valid := func(p *float64) bool { return p != nil && *p >= 0 && *p <= 1 }
	sec, supported := s.Population.CandleSeconds.Seconds[r.Granularity]
	switch {
	case !r.Priced:
		return panelScored{}, "no_price"
	case !valid(r.Probs.Long) || !valid(r.Probs.Short) || !valid(r.Probs.NoTrade):
		return panelScored{}, "invalid_probabilities"
	case !supported:
		return panelScored{}, "unsupported_granularity"
	case len(b.bid) == 0:
		return panelScored{}, "no_candles"
	}
	candle := time.Duration(sec) * time.Second
	end := r.Asked.Add(time.Duration(r.Horizon) * candle)
	if end.After(b.bid[len(b.bid)-1].Time.Add(time.Minute)) {
		return panelScored{}, "censored"
	}
	limit := max(candle, time.Duration(s.Population.MinGapSeconds.Value)*time.Second)
	first, _ := slices.BinarySearchFunc(b.bid, r.Asked, func(c backtest.Candle, t time.Time) int { return c.Time.Compare(t) })
	n, covered, gap := first, r.Asked, false
	for ; n < len(b.bid) && !b.bid[n].Time.Add(time.Minute).After(end); n++ {
		gap = gap || b.bid[n].Time.Sub(covered) > limit
		covered = b.bid[n].Time.Add(time.Minute)
	}
	if n == first || gap || end.Sub(covered) > limit {
		return panelScored{}, "window_gap"
	}
	spread := nano(b.ask[first].Open - b.bid[first].Open)
	if spread <= 0 {
		return panelScored{}, "no_spread"
	}
	open := (b.bid[first].Open + b.ask[first].Open) / 2
	excursion := 0.0
	for i := first; i < n; i++ {
		excursion = max(excursion, (b.bid[i].High+b.ask[i].High)/2-open, open-(b.bid[i].Low+b.ask[i].Low)/2)
	}
	move := nano((b.bid[n-1].Close+b.ask[n-1].Close)/2 - open)
	return panelScored{panelRun: r, NoTrade: nano(*r.Probs.NoTrade), Move: move, AbsMove: math.Abs(move) / spread,
		Excursion: nano(excursion) >= nano(s.Measures.ExcursionSpreads.Value*spread)}, ""
}

// PanelTercile is one tercile of the "No trade" probability.
type PanelTercile struct {
	Name       string
	Runs, Days int
	AbsMove    Interval // mean absolute move in spreads
	Excursion  Interval // share of runs that reach the excursion threshold
}

// PanelTable holds the measures of one set of scored runs. A descriptive table has empty
// decisions; a table with equal tercile edges has no terciles.
type PanelTable struct {
	Name                         string
	Runs, Days                   int
	LowerEdge, UpperEdge         float64
	Terciles                     []PanelTercile
	BottomMinusTop               Interval
	Decision1                    string
	Directional, DirectionalDays int
	HitRate, HitMinusHalf        Interval
	BaseRate, HitMinusBase       Interval
	Decision2                    string
	Brier, Climatology           Interval
}

// analyzePanel measures all scored runs, the forming-candle runs and the closed-candle
// runs. One PCG stream seeded by the spec draws the day blocks that every table uses.
func analyzePanel(s PanelSpec, sc []panelScored) (tables []PanelTable, days int) {
	m := s.Measures
	dates := map[string]bool{}
	for _, x := range sc {
		dates[x.Asked.UTC().Format(time.DateOnly)] = true
	}
	order := slices.Sorted(maps.Keys(dates))
	// one value per run: its day index and its measures
	day := make([]int, len(sc))
	col := func(f func(panelScored) float64) []float64 {
		out := make([]float64, len(sc))
		for x := range sc {
			out[x] = f(sc[x])
		}
		return out
	}
	is := func(f func(panelScored) bool) []float64 {
		return col(func(x panelScored) float64 {
			if f(x) {
				return 1
			}
			return 0
		})
	}
	for x := range sc {
		day[x], _ = slices.BinarySearch(order, sc[x].Asked.UTC().Format(time.DateOnly))
	}
	up, down := is(func(x panelScored) bool { return x.Move > 0 }), is(func(x panelScored) bool { return x.Move < 0 })
	long := is(func(x panelScored) bool { return x.Action == "long" })
	hit := is(func(x panelScored) bool {
		return x.Action == "long" && x.Move > 0 || x.Action == "short" && x.Move < 0
	})
	excursion := is(func(x panelScored) bool { return x.Excursion })
	absMove := col(func(x panelScored) float64 { return x.AbsMove })
	brier := make([]float64, len(sc))
	for x := range sc {
		l, sh := *sc[x].Probs.Long-up[x], *sc[x].Probs.Short-down[x]
		brier[x] = l*l + sh*sh
	}

	rng := rand.New(rand.NewPCG(uint64(m.Seed.Value), uint64(m.Seed.Value)))
	ones := slices.Repeat([]float64{1}, len(order))
	var weights [][]float64
	for _, r := range DayBlocks(rng, len(order), int(m.BlockDays.Value), int(m.BootstrapReps.Value)) {
		w := make([]float64, len(order))
		for _, d := range r {
			w[d]++
		}
		weights = append(weights, w)
	}
	// a stat is a metric under day weights; ok is false when it is undefined
	type stat = func(w []float64) (float64, bool)
	interval := func(f stat) Interval {
		est, ok := f(ones)
		if !ok {
			return Interval{}
		}
		var rs []float64
		for _, w := range weights {
			if v, ok := f(w); ok {
				rs = append(rs, v)
			}
		}
		return PercentileInterval(est, rs, 95)
	}
	mean := func(vals []float64, sel func(int) bool) stat {
		return func(w []float64) (float64, bool) { return weightedMean(vals, day, w, sel) }
	}
	minus := func(a, b stat) stat {
		return func(w []float64) (float64, bool) {
			x, ok1 := a(w)
			y, ok2 := b(w)
			return nano(x - y), ok1 && ok2
		}
	}
	count := func(sel func(int) bool) (runs, days int) {
		seen := map[int]bool{}
		for x := range sc {
			if sel(x) {
				runs++
				seen[day[x]] = true
			}
		}
		return runs, len(seen)
	}
	enough := func(sel func(int) bool) bool {
		runs, days := count(sel)
		return runs >= int(s.Decisions.MinRuns.Value) && days >= int(s.Decisions.MinDays.Value)
	}

	for _, g := range []struct {
		name string
		in   func(int) bool
	}{
		{"All scored runs", func(int) bool { return true }},
		{"Forming-candle runs", func(x int) bool { return sc[x].Forming }},
		{"Closed-candle runs", func(x int) bool { return !sc[x].Forming }},
	} {
		t := PanelTable{Name: g.name}
		t.Runs, t.Days = count(g.in)
		var noTrade []float64
		for x := range sc {
			if g.in(x) {
				noTrade = append(noTrade, sc[x].NoTrade)
			}
		}
		if t.Runs > 0 {
			t.LowerEdge, t.UpperEdge = nano(percentile(noTrade, 100./3)), nano(percentile(noTrade, 200./3))
		}
		bottom := func(x int) bool { return g.in(x) && sc[x].NoTrade <= t.LowerEdge }
		top := func(x int) bool { return g.in(x) && sc[x].NoTrade >= t.UpperEdge }
		if t.LowerEdge < t.UpperEdge {
			middle := func(x int) bool { return g.in(x) && !bottom(x) && !top(x) }
			for _, c := range []struct {
				name string
				sel  func(int) bool
			}{{"bottom", bottom}, {"middle", middle}, {"top", top}} {
				tc := PanelTercile{Name: c.name, AbsMove: interval(mean(absMove, c.sel)), Excursion: interval(mean(excursion, c.sel))}
				tc.Runs, tc.Days = count(c.sel)
				t.Terciles = append(t.Terciles, tc)
			}
			t.BottomMinusTop = interval(minus(mean(absMove, bottom), mean(absMove, top)))
		}

		directional := func(x int) bool { return g.in(x) && sc[x].Action != "no_trade" }
		t.Directional, t.DirectionalDays = count(directional)
		upShare, downShare, longShare := mean(up, g.in), mean(down, g.in), mean(long, directional)
		base := func(w []float64) (float64, bool) {
			u, _ := upShare(w) // defined whenever the long share is, because its runs include the directional runs
			d, _ := downShare(w)
			l, ok := longShare(w)
			return l*u + (1-l)*d, ok
		}
		hitRate := mean(hit, directional)
		t.HitRate, t.BaseRate, t.HitMinusBase = interval(hitRate), interval(base), interval(minus(hitRate, base))
		t.HitMinusHalf = interval(minus(hitRate, func([]float64) (float64, bool) { return 0.5, true }))
		t.Brier = interval(mean(brier, g.in))
		t.Climatology = interval(func(w []float64) (float64, bool) {
			// the mean squared distance of a 0 or 1 column from its own share p is p(1-p)
			u, ok := upShare(w)
			d, _ := downShare(w)
			return u*(1-u) + d*(1-d), ok
		})

		if len(tables) == 0 { // only the table of all scored runs decides
			t.Decision1, t.Decision2 = "insufficient evidence", "insufficient evidence"
			if enough(bottom) && enough(top) {
				t.Decision1 = decide(t.BottomMinusTop, "useful filter", "inverted")
			}
			if enough(directional) {
				t.Decision2 = decide(t.HitMinusBase, "beats chance", "worse than chance")
			}
		}
		tables = append(tables, t)
	}
	return tables, len(order)
}

// PanelGroup counts the runs of one instrument, granularity and forming flag.
type PanelGroup struct {
	Instrument, Granularity string
	Forming                 bool
	Stored, Scored          int
}

// PanelArtifact is the deterministic result of one run; the report prints its sha256.
type PanelArtifact struct {
	Experiment string         `json:"experiment"`
	SpecSHA256 string         `json:"specSha256"`
	Stored     int            `json:"stored"`
	Scored     int            `json:"scored"`
	Days       int            `json:"days"`
	Excluded   map[string]int `json:"excluded"`
	Groups     []PanelGroup   `json:"groups"`
	Tables     []PanelTable   `json:"tables"`
}

// PanelInputs are the spec, a reader of the exports by spec path, and the Go version and
// platform the report records.
type PanelInputs struct {
	SpecJSON []byte
	Read     func(path string) ([]byte, error)
	Platform string
}

// RunPanel refuses an export whose sha256 is null or different, scores every stored run
// and returns the markdown report and the artifact JSON.
func RunPanel(in PanelInputs) (report, artifact []byte, err error) {
	s, err := ParsePanelSpec(in.SpecJSON)
	if err != nil {
		return nil, nil, err
	}
	var data [2][]byte
	for k, e := range []PanelExport{s.Predictions, s.Candles} {
		if e.SHA256 == nil {
			return nil, nil, fmt.Errorf("%s: the spec holds no sha256; pin the export's sha256 in a reviewed commit before the first run", e.Path)
		}
		if data[k], err = in.Read(e.Path); err != nil {
			return nil, nil, err
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(data[k])); got != *e.SHA256 {
			return nil, nil, fmt.Errorf("%s: sha256 %s, spec %s; %s", e.Path, got, *e.SHA256, panelFix)
		}
	}
	runs, err := loadPanelRuns(data[0])
	if err != nil {
		return nil, nil, err
	}
	bars, err := loadPanelBars(data[1])
	if err != nil {
		return nil, nil, err
	}
	art := PanelArtifact{Experiment: s.ID, SpecSHA256: fmt.Sprintf("%x", sha256.Sum256(in.SpecJSON)), Stored: len(runs), Excluded: map[string]int{}}
	groups := map[PanelGroup][2]int{} // stored and scored runs
	var sc []panelScored
	for _, r := range runs {
		key := PanelGroup{Instrument: r.Instrument, Granularity: r.Granularity, Forming: r.Forming}
		n := groups[key]
		n[0]++
		if x, reason := scorePanelRun(s, r, bars[r.Instrument]); reason != "" {
			art.Excluded[reason]++
		} else {
			sc = append(sc, x)
			n[1]++
		}
		groups[key] = n
	}
	for g, n := range groups {
		g.Stored, g.Scored = n[0], n[1]
		art.Groups = append(art.Groups, g)
	}
	slices.SortFunc(art.Groups, func(a, b PanelGroup) int {
		return cmp.Or(cmp.Compare(a.Instrument, b.Instrument), cmp.Compare(a.Granularity, b.Granularity), cmp.Compare(candleState(a.Forming), candleState(b.Forming)))
	})
	art.Scored = len(sc)
	art.Tables, art.Days = analyzePanel(s, sc)
	artifact, err = json.MarshalIndent(art, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	artifact = append(artifact, '\n')
	return renderPanel(s, art, artifact, in.Platform), artifact, nil
}

func candleState(forming bool) string {
	if forming {
		return "forming"
	}
	return "closed"
}

func renderPanel(s PanelSpec, art PanelArtifact, artifact []byte, platform string) []byte {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	est := func(runs int, d Interval) string {
		if runs == 0 {
			return "n/a"
		}
		return ci(d)
	}
	p("# %s: the console prediction panel against the bid and ask bars\n\n", s.ID)
	p("This report claims no edge and no profitable strategy. Its only conclusions are the two preregistered decisions below. It is generated by `platform/cmd/research-panel` from the frozen spec and the two exports that the spec pins by sha256.\n\n")
	p("Questions:\n\n")
	for k, q := range s.Questions {
		p("%d. %s\n", k+1, q)
	}
	all := art.Tables[0]
	p("\n## Decisions\n\n- Question 1, not-trade filter: %s.\n- Question 2, entry check: %s.\n", all.Decision1, all.Decision2)

	p("\n## Inputs\n\n| Item | Value |\n|---|---|\n")
	p("| Spec | `docs/research/experiments/panel/spec.json`, sha256 `%s` |\n", art.SpecSHA256)
	p("| Prediction export | `%s`, sha256 `%s` |\n", s.Predictions.Path, *s.Predictions.SHA256)
	p("| Candle export | `%s`, sha256 `%s` |\n", s.Candles.Path, *s.Candles.SHA256)
	p("| Artifact sha256 | `%x` |\n", sha256.Sum256(artifact))
	p("| Go version and platform | `%s` |\n\n", platform)
	p("The artifact is the JSON of every result below at full precision. Its sha256 reproduces on that Go version and platform; another GOARCH can change it, because the Go compiler may fuse a multiply and an add on arm64. The exports are one-time owner exports and are not committed. The [README](README.md) holds the export commands.\n\n")

	p("## Declared values\n\nEvery value of the study is labelled in the [spec](spec.json). A rule's text is in the spec.\n\n| Name | Value | Label | Source |\n|---|---|---|---|\n")
	for _, v := range s.declared() {
		p("| %s | %s | %s | %s |\n", v.name, v.value, v.label, v.source)
	}

	p("\n## Population\n\nScored: %d of %d stored runs, over %d UTC days. Each excluded run counts under the first reason that applies.\n\n| Reason | Runs |\n|---|---|\n", art.Scored, art.Stored, art.Days)
	for _, r := range panelReasons {
		p("| %s | %d |\n", r, art.Excluded[r])
	}
	p("\n| Instrument | Granularity | Candle | Stored | Scored |\n|---|---|---|---|---|\n")
	for _, g := range art.Groups {
		p("| %s | %s | %s | %d | %d |\n", g.Instrument, g.Granularity, candleState(g.Forming), g.Stored, g.Scored)
	}

	for _, t := range art.Tables {
		note := ""
		if t.Decision1 == "" {
			note = " This table is descriptive and gets no decision."
		}
		p("\n## %s\n\n%d runs on %d UTC days. Brackets hold the 95%% block-bootstrap interval.%s\n\n", t.Name, t.Runs, t.Days, note)
		p("### Question 1: terciles of the \"No trade\" probability\n\n")
		if t.Terciles == nil {
			p("The tercile edges are equal or no run is scored, so there are no tercile metrics.\n")
		} else {
			p("Bottom is at or below %.4f and top is at or above %.4f.\n\n", t.LowerEdge, t.UpperEdge)
			p("| Tercile | Runs | Days | Mean absolute move in spreads | Share with an excursion of %g spreads or more |\n|---|---|---|---|---|\n", s.Measures.ExcursionSpreads.Value)
			for _, c := range t.Terciles {
				p("| %s | %d | %d | %s | %s |\n", c.Name, c.Runs, c.Days, est(c.Runs, c.AbsMove), est(c.Runs, c.Excursion))
			}
			p("\nBottom minus top mean absolute move in spreads: %s.\n", ci(t.BottomMinusTop))
		}
		p("\n### Question 2: long and short leans\n\n%d long and short runs on %d UTC days. The Brier scores use all %d runs of the table.\n\n| Measure | Value |\n|---|---|\n", t.Directional, t.DirectionalDays, t.Runs)
		p("| Hit rate | %s |\n| Base rate | %s |\n| Hit rate minus base rate | %s |\n| Hit rate minus 50%% | %s |\n", est(t.Directional, t.HitRate), est(t.Directional, t.BaseRate), est(t.Directional, t.HitMinusBase), est(t.Directional, t.HitMinusHalf))
		p("| Brier score | %s |\n| Climatology Brier score | %s |\n", est(t.Runs, t.Brier), est(t.Runs, t.Climatology))
	}

	p("\n## Limits\n\n")
	p("- The terciles mix instruments and granularities without a correction. A tercile difference can come from that mix.\n")
	p("- Overlapping runs share bars and all count with equal weight. Only the day blocks of the bootstrap carry their dependence.\n")
	p("- The long and the short probability usually add up to less than 1, because the panel also gives a \"No trade\" probability. The Brier score reads them as chances of an up and a down move.\n")
	p("- There is no multiple-comparison correction across the two decisions, the tables and the metrics.\n")
	p("- \"Insufficient evidence\" is no finding of absence.\n")
	p("\n## Run\n\nFrom `platform/`:\n\n```\ngo run ./cmd/research-panel --spec ../docs/research/experiments/panel/spec.json --out <existing output directory>\n```\n\nPublication: build the command, run it twice with the network denied, and check that both runs give the same artifact sha256 and identical report bytes. The first completed run is published whatever it shows.\n")
	return []byte(b.String())
}
