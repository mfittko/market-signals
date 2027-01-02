// Package settings is the typed settings store in the SQLite database. Each key has one schema
// entry, secrets are masked on read, and every change adds a revision. This store owns
// the settings.
package settings

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// sortedKeys ranges a map in a fixed order, so a refusal always names the same entry.
func sortedKeys(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }

// Origin names the writer. The schema accepts some keys only from some origins.
type Origin string

const (
	FromImport   Origin = "import"   // checks a stored value, which may hold file paths; only tests write with it
	FromAPI      Origin = "api"      // the console route; refuses paths and goOnly keys
	FromOperator Origin = "operator" // the operator routes; goOnly keys only
)

// Mask replaces each stored secret on read. A write that sends Mask keeps the stored secret.
const Mask = "•••"

type spec struct {
	check  func(any) error
	secret bool // masked on read
	path   bool // an executable or file path: accepted only from FromImport
	goOnly bool // accepted only from an operator route and left out of the settings answer
}

var providers = []string{"pi", "claude-code", "none", "anthropic", "openai", "openai-compatible"}

const NoTradeGate = "noTradeGateEnabled"

// BotModelCalls allows the paid model calls of the Go bot. An unset key reads as off.
const BotModelCalls = "botModelCalls"

// OandaHidden is the list of the OANDA instruments that the operator hides. See Hidden.
const OandaHidden = "oandaHidden"

// OandaOff switches the prices of OANDA off. See Off and Blocked.
const OandaOff = "oandaOff"

// FilterModel is the own model of the alert filter, an object with provider and model. The provider openai stands for the
// stored API key and base URL. Unset means the model of the chat.
const FilterModel = "filterModel"

// InworldKey is the key of the voice provider.
const InworldKey = "INWORLD_API_KEY"

// The detection of speech in a voice conversation. voiceDetection of the api holds the defaults.
const (
	VoiceSensitivity = "voiceSensitivity" // in percent
	VoiceSilence     = "voiceSilenceMs"   // the shortest silence that ends a question
	VoiceInterrupt   = "voiceInterrupt"   // whether speech ends an answer
)

// Language is the language of the console and push messages: es, de or fr. Unset means English.
const Language = "language"

// The connection of the Alpaca test account. The key route stores all three together after the test system accepted the key.
const (
	AlpacaKeyID   = "ALPACA_PAPER_KEY_ID"
	AlpacaSecret  = "ALPACA_PAPER_SECRET"
	AlpacaAccount = "ALPACA_PAPER_ACCOUNT" // an object with id and number
)

var schema = func() map[string]spec {
	s := map[string]spec{
		NoTradeGate:                 {check: boolean},
		BotModelCalls:               {check: boolean, goOnly: true},
		Language:                    {check: language},
		"provider":                  {check: oneOf(providers...)},
		"llmFallbackProvider":       {check: oneOf(providers...)},
		"anthropicThinking":         {check: oneOf("adaptive", "disabled")},
		"model":                     {check: text},
		"models":                    {check: models},
		FilterModel:                 {check: filterModel},
		"port":                      {check: integer(1, 65535)},
		"instrument":                {check: text},
		"instruments":               {check: text},
		"granularity":               {check: text},
		OandaHidden:                 {check: symbols},
		OandaOff:                    {check: boolean},
		"watchers":                  {check: text},
		"mutedPairs":                {check: text}, // the pairs without flip and impulse messages, a list like watchers
		"freshBars":                 {check: integer(0, math.MaxInt32)},
		"maxCompletionTokens":       {check: integer(1, math.MaxInt32)},
		"filterMaxCompletionTokens": {check: integer(1, math.MaxInt32)},
		"OPENAI_BASE_URL":           {check: baseURL},
		"sttOpenaiBaseUrl":          {check: baseURL},
		"consoleUrl":                {check: baseURL},
		"bot":                       {check: bot},
		"snapshotContext":           {check: boolean},
		"info":                      {check: boolean},
		"ind":                       {check: pattern(`^[a-z,]{1,40}$`)},
		"keepFresh":                 {check: flag},
		"predictionEnabled":         {check: flag},
		"sentinelSourceFootnotes":   {check: flag},
		"PUSHOVER_ENABLED":          {check: flag},
		"NEWSAPI_AI_MODE":           {check: oneOf("auto", "shadow", "off")},
		"NEWSAPI_AI_INSTRUMENTS":    {check: text},
		"NEWSAPI_AI_REQUEST_BUDGET": {check: count},
		"NEWSAPI_AI_BACKGROUND":     {check: flag},
		"GNEWS_MODE":                {check: oneOf("off", "shadow", "auto")},
		"GNEWS_INSTRUMENTS":         {check: text},
		"GNEWS_REQUEST_BUDGET":      {check: count},
		"GNEWS_BACKGROUND":          {check: flag},
		"sttMode":                   {check: oneOf("local", "openai")},
		"sttModel":                  {check: text},
		VoiceSensitivity:            {check: integer(10, 90)},
		VoiceSilence:                {check: integer(96, 2880)},
		VoiceInterrupt:              {check: boolean},
		"cycleMinutes":              {check: granularityMap(1)},
		"uiRefreshSeconds":          {check: granularityMap(2)},
		"impulseVolMult":            {check: number(1)},
		"impulseVolWindow":          {check: integer(1, math.MaxInt32)},
		"impulseCooldownBars":       {check: integer(0, math.MaxInt32)},
		"llmDailyCapUsd":            {check: dailyCap},
		"llmModelPrices":            {check: modelPrices},
		AlpacaKeyID:                 {check: text, secret: true, goOnly: true},
		AlpacaSecret:                {check: text, secret: true, goOnly: true},
		AlpacaAccount: {secret: true, goOnly: true, check: func(v any) error {
			return object(v, map[string]func(any) error{"id": text, "number": text}, "")
		}},
	}
	for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "NEWSAPI_AI_KEY", "GNEWS_KEY", "PUSHOVER_TOKEN", "PUSHOVER_USER", "sttOpenaiKey", "TYPESAFE_API_KEY", InworldKey} {
		s[k] = spec{check: text, secret: true}
	}
	for _, k := range []string{"notesFile", "piBin", "claudeBin", "notifierBin", "sttBin"} {
		s[k] = spec{check: text, path: true}
	}
	return s
}()

// IsSecret reports whether key is masked on read.
func IsSecret(key string) bool { return schema[key].secret }

// Cleared reports whether a posted value deletes the key: null, "" or a blank secret.
func Cleared(key string, v any) bool {
	s, isStr := v.(string)
	return v == nil || (isStr && strings.TrimSpace(s) == "" && (s == "" || IsSecret(key)))
}

// Check validates one key and value for an origin. A nil error means the write may store it.
func Check(o Origin, key string, v any) error {
	sp, ok := schema[key]
	switch {
	case !ok:
		return fmt.Errorf("%s: unknown settings key", key)
	case sp.goOnly != (o == FromOperator):
		if sp.goOnly {
			return fmt.Errorf("%s: writable only through its operator route", key)
		}
		return fmt.Errorf("%s: no operator route writes this key", key)
	case sp.path && o != FromImport:
		return fmt.Errorf("%s: a file or executable path is not accepted over HTTP", key)
	case Cleared(key, v):
		return nil
	case hasNUL(v):
		return fmt.Errorf("%s: a NUL character is not allowed", key)
	}
	if err := sp.check(v); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	// A secret is an opaque token, never a path, and its value must not reach an error text.
	if o != FromImport && !sp.secret {
		if p := findPath(v); p != "" {
			return fmt.Errorf("%s: a file or executable path is not accepted over HTTP (%q)", key, p)
		}
	}
	return nil
}

// CheckAll validates a whole patch and reports every refused key, sorted.
func CheckAll(o Origin, patch map[string]any) error {
	var errs []string
	for k, v := range patch {
		if err := Check(o, k, v); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) == 0 {
		return nil
	}
	sort.Strings(errs)
	return errors.New(strings.Join(errs, "; "))
}

// hasNUL reports whether a string inside v, map keys included, holds a NUL character. It and findPath skip arrays: only
// OandaHidden accepts one, and symbols refuses both there.
func hasNUL(v any) bool {
	switch t := v.(type) {
	case string:
		return strings.Contains(t, "\x00")
	case map[string]any:
		for k, x := range t {
			if hasNUL(k) || hasNUL(x) {
				return true
			}
		}
	}
	return false
}

// findPath returns the first string inside v, map keys included, that names a file system location.
func findPath(v any) string {
	switch t := v.(type) {
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~") || strings.HasPrefix(s, "./") ||
			strings.HasPrefix(s, "../") || strings.HasPrefix(s, "file:") || strings.Contains(s, `\`) ||
			s == ".." || strings.Contains(s, "/../") || strings.HasSuffix(s, "/..") {
			return t
		}
	case map[string]any:
		for _, k := range sortedKeys(t) {
			if p := findPath(k); p != "" {
				return p
			}
			if p := findPath(t[k]); p != "" {
				return p
			}
		}
	}
	return ""
}

func text(v any) error {
	if _, ok := v.(string); !ok {
		return errors.New("must be a string")
	}
	return nil
}

// language accepts only es, de or fr. An empty or nil value is cleared before this check.
func language(v any) error {
	s, _ := v.(string)
	if s == "es" || s == "de" || s == "fr" {
		return nil
	}
	return errors.New("must be one of es, de, fr. Choose English, Spanish, German or French.")
}

var symbolRx = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9/_]{0,31}$`)

// symbols is a list of at most 200 instruments of OANDA.
func symbols(v any) error {
	list, ok := v.([]any)
	if !ok {
		return errors.New("must be a list of instrument symbols")
	}
	if len(list) > 200 {
		return errors.New("must hold at most 200 instrument symbols")
	}
	for _, x := range list {
		if s, _ := x.(string); !symbolRx.MatchString(s) || NoSignals(s) {
			return fmt.Errorf("%q must be the symbol of an OANDA instrument", s)
		}
	}
	return nil
}

func boolean(v any) error {
	if _, ok := v.(bool); !ok {
		return errors.New("must be true or false")
	}
	return nil
}

// flag is the engine's on/off shape: a boolean or the strings "0" and "1".
func flag(v any) error {
	if s, ok := v.(string); ok && (s == "0" || s == "1") {
		return nil
	}
	if boolean(v) != nil {
		return errors.New(`must be true, false, "0" or "1"`)
	}
	return nil
}

func oneOf(vals ...string) func(any) error {
	return func(v any) error {
		s, _ := v.(string)
		for _, x := range vals {
			if s == x {
				return nil
			}
		}
		return fmt.Errorf("must be one of %s", strings.Join(vals, ", "))
	}
}

func pattern(re string) func(any) error {
	rx := regexp.MustCompile(re)
	return func(v any) error {
		if s, ok := v.(string); !ok || !rx.MatchString(s) {
			return fmt.Errorf("must match %s", re)
		}
		return nil
	}
}

func number(min float64) func(any) error {
	return func(v any) error {
		f, ok := v.(float64)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f < min {
			return fmt.Errorf("must be a number >= %g", min)
		}
		return nil
	}
}

func integer(min, max float64) func(any) error {
	return func(v any) error {
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) || f < min || f > max {
			return fmt.Errorf("must be an integer from %.0f to %.0f", min, max)
		}
		return nil
	}
}

var digitsRx = regexp.MustCompile(`^\d{1,15}$`)

// count is a non-negative integer. The console number field may also send it as digits.
func count(v any) error {
	if s, ok := v.(string); ok && digitsRx.MatchString(s) {
		return nil
	}
	return integer(0, 1e15)(v)
}

func granularityMap(min float64) func(any) error {
	rx := regexp.MustCompile(`^[MH]\d+$`)
	return func(v any) error {
		m, ok := v.(map[string]any)
		if !ok {
			return errors.New("must be an object keyed by granularity")
		}
		for _, g := range sortedKeys(m) {
			x := m[g]
			if !rx.MatchString(g) {
				return fmt.Errorf("key %q must be a granularity like M5 or H1", g)
			}
			if err := integer(min, math.MaxInt32)(x); err != nil {
				return fmt.Errorf("[%s] %w", g, err)
			}
		}
		return nil
	}
}

func models(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("must be an object keyed by provider")
	}
	for _, p := range sortedKeys(m) {
		x := m[p]
		if p == "none" || oneOf(providers...)(p) != nil {
			return fmt.Errorf("key %q must be a provider", p)
		}
		if x != nil && text(x) != nil {
			return fmt.Errorf("[%s] must be a model id or null", p)
		}
	}
	return nil
}

func filterModel(v any) error {
	if err := object(v, map[string]func(any) error{"provider": oneOf("openai", "claude-code"), "model": text}, ""); err != nil {
		return err
	}
	m := v.(map[string]any)
	// object accepts a null and a missing field
	if model, _ := m["model"].(string); m["provider"] == nil || strings.TrimSpace(model) == "" {
		return errors.New("needs a provider and a model name")
	}
	return nil
}

func baseURL(v any) error {
	s, _ := v.(string)
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http(s) URL")
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return errors.New("must not carry a query, a fragment or credentials")
	}
	return nil
}

// StrategyName is the rule of the strategy route and of the strategyName of a bot. A name starts with a letter or digit
// and does not end with a space, so "Trend" and "Trend " cannot become two strategies.
var StrategyName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9 _.\-]{0,62}[A-Za-z0-9_.\-])?$`)

var (
	comboRx     = regexp.MustCompile(`^[A-Za-z0-9/ ]{3,20}\|\s*[MH]\d{1,2}$`)
	leverageRx  = regexp.MustCompile(`^[A-Za-z0-9/]{3,20}$`)
	positive    = number(math.SmallestNonzeroFloat64)
	drawdownPct = func(v any) error {
		if f, ok := v.(float64); !ok || !(f > 0 && f < 100) {
			return errors.New("must be a number above 0 and below 100")
		}
		return nil
	}
	botFieldSpec = map[string]func(any) error{
		"enabled": boolean, "riskPct": positive, "reviewTriggerPct": positive, "killSwitchDrawdownPct": drawdownPct,
		"maxPositions": integer(1, math.MaxInt32), "watchers": text, "leverage": leverage, "bots": bots,
	}
	perBotSpec = map[string]func(any) error{
		"enabled": boolean, "strategyId": integer(-(1 << 53), 1<<53), "strategyName": pattern(StrategyName.String()),
		"riskPct": positive, "killSwitchDrawdownPct": drawdownPct, "allocationPct": func(v any) error {
			if f, ok := v.(float64); !ok || f <= 0 || f > 100 {
				return errors.New("must be in (0,100]")
			}
			return nil
		},
	}
)

// bot is the engine's bot block. Fields may be null; the engine then uses its default.
func bot(v any) error { return object(v, botFieldSpec, "bot.") }

func object(v any, fields map[string]func(any) error, prefix string) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("must be an object")
	}
	for _, k := range sortedKeys(m) {
		x := m[k]
		check, ok := fields[k]
		if !ok {
			return fmt.Errorf("unknown key %s%s", prefix, k)
		}
		if x == nil {
			continue
		}
		if err := check(x); err != nil {
			return fmt.Errorf("%s%s %w", prefix, k, err)
		}
	}
	return nil
}

func dailyCap(v any) error {
	if f, ok := v.(float64); !ok || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 1000 {
		return errors.New("must be a number above 0 and at most 1000")
	}
	return nil
}

var priceFields = map[string]func(any) error{"inputPerMTok": number(0), "outputPerMTok": number(0)}

// modelPrices maps a model name to its USD rates per 1M tokens. Each entry holds exactly the two rates.
func modelPrices(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("must be an object keyed by model name")
	}
	if len(m) == 0 {
		return errors.New("must not be empty")
	}
	for _, name := range sortedKeys(m) {
		if strings.TrimSpace(name) == "" || len(name) > 200 {
			return fmt.Errorf("key %q must be a non-blank model name of at most 200 characters", name)
		}
		if err := object(m[name], priceFields, ""); err != nil {
			return fmt.Errorf("[%s] %w", name, err)
		}
		e := m[name].(map[string]any)
		if e["inputPerMTok"] == nil || e["outputPerMTok"] == nil {
			return fmt.Errorf("[%s] needs inputPerMTok and outputPerMTok", name)
		}
	}
	return nil
}

func leverage(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("must be an object keyed by instrument")
	}
	for _, inst := range sortedKeys(m) {
		x := m[inst]
		if !leverageRx.MatchString(inst) {
			return fmt.Errorf("key %q must be an instrument symbol", inst)
		}
		if x != nil && positive(x) != nil {
			return fmt.Errorf("[%s] must be a positive number", inst)
		}
	}
	return nil
}

func bots(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New(`must be an object keyed by "INSTRUMENT|GRANULARITY"`)
	}
	for _, combo := range sortedKeys(m) {
		if !comboRx.MatchString(combo) {
			return fmt.Errorf(`key %q must be "INSTRUMENT|GRANULARITY"`, combo)
		}
		// null is the engine's merge-delete marker; Write replaces the whole value and would store it.
		if err := object(m[combo], perBotSpec, ""); err != nil {
			return fmt.Errorf("[%s] %w", combo, err)
		}
	}
	return nil
}

// NormPair reads a watcher entry the way the engine does: parts are trimmed, case is kept,
// and the timeframe defaults to M5 only when the entry has no separator.
func NormPair(p string) string {
	a, b, hasTF := strings.Cut(p, "|")
	if !hasTF {
		b = "M5"
	}
	return strings.TrimSpace(a) + "|" + strings.TrimSpace(b)
}

// PairSet parses a comma-separated watcher list.
func PairSet(csv string) map[string]bool {
	out := map[string]bool{}
	for _, p := range strings.Split(csv, ",") {
		if strings.TrimSpace(p) != "" {
			out[NormPair(p)] = true
		}
	}
	return out
}

// listedPairs is the entries of the watcher list with an instrument, cut after the timeframe.
func listedPairs(vals map[string]any) map[string]bool {
	w, _ := vals["watchers"].(string)
	listed := map[string]bool{}
	for p := range PairSet(w) {
		if parts := strings.Split(p, "|"); parts[0] != "" {
			listed[NormPair(parts[0]+"|"+parts[1])] = true
		}
	}
	return listed
}

// WatchedPairs is the pairs that the scheduler watches: listedPairs, or the default pair when it is empty, as Node
// parseWatchers.
func WatchedPairs(vals map[string]any) map[string]bool {
	watched := listedPairs(vals)
	if len(watched) == 0 {
		// The default pair is instrument|granularity, BCO/USD|M5 when they are unset.
		inst, gran := "BCO/USD", "M5"
		if s, ok := vals["instrument"].(string); ok {
			inst = s
		}
		if s, ok := vals["granularity"].(string); ok {
			gran = s
		}
		watched[NormPair(inst+"|"+gran)] = true
	}
	return watched
}

// RemovedPairs lists the pairs that before watches and after does not, sorted.
func RemovedPairs(before, after map[string]any) []string {
	removed, kept := WatchedPairs(before), WatchedPairs(after)
	maps.DeleteFunc(removed, func(p string, _ bool) bool { return kept[p] })
	return slices.Sorted(maps.Keys(removed))
}

// flatBotPairs lists the pairs of removed that an enabled flat bot (bot.enabled without a bots map) trades, by the
// match of strategy.ResolveBotFor: bot.watchers names the pairs, each with its timeframe, and a blank list means every pair.
func flatBotPairs(vals map[string]any, removed []string) []string {
	b, _ := vals["bot"].(map[string]any)
	if b["enabled"] != true || b["bots"] != nil {
		return nil
	}
	csv, _ := b["watchers"].(string)
	if strings.TrimSpace(csv) == "" {
		return removed
	}
	named := map[string]bool{}
	for _, c := range strings.Split(csv, ",") {
		// NormPair would default the timeframe to M5, but ResolveBotFor matches no pair for such an entry.
		if strings.Contains(c, "|") {
			named[NormPair(c)] = true
		}
	}
	return slices.DeleteFunc(removed, func(p string) bool { return !named[p] })
}

// botsWithoutPair lists each enabled per-combo bot whose pair is not in the watcher list.
// The bot runs only for watched pairs, so such a bot would never trade or close.
// A flat bot has no entry here; flatBotPairs checks it, and only when a write stops watching a pair.
func botsWithoutPair(vals map[string]any) []string {
	watched := WatchedPairs(vals)
	b, _ := vals["bot"].(map[string]any)
	bm, _ := b["bots"].(map[string]any)
	var missing []string
	for combo, x := range bm {
		e, _ := x.(map[string]any)
		if on, _ := e["enabled"].(bool); on && !watched[NormPair(combo)] {
			missing = append(missing, NormPair(combo))
		}
	}
	sort.Strings(missing)
	return missing
}
