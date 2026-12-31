// Package spend is the model spend ledger. It prices each model call from the settings price table or the LiteLLM price list,
// and speech at a fixed price. It is the only writer of the model_spend table. A call with provider ClaudeCode is stored at cost 0 with priced_as
// ClaudeCode, so the daily cap ignores it. The daily cap counts spend in the current UTC calendar day.
package spend

import (
	"context"
	"database/sql"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// Price is one model's USD rate per 1M tokens.
type Price struct{ InputPerMTok, OutputPerMTok float64 }

// carefulPrice is the lowest price of a model that no source knows.
var carefulPrice = Price{InputPerMTok: 1.00, OutputPerMTok: 4.50}

// DefaultCapUSD applies while llmDailyCapUsd is absent.
const DefaultCapUSD = 5.0

// MaxPriced is the priced_as value of a model that no source knows.
const MaxPriced = "*max*"

// ClaudeCode is the provider, and the priced_as value, of calls through the local Claude Code CLI.
const ClaudeCode = "claude-code"

// Speech is the call site, and the priced_as value, of paid transcriptions.
const Speech = "speech"

// speechPrice covers every speech model. It is an estimate and not a setting.
var speechPrice = map[string]Price{Speech: {InputPerMTok: 6, OutputPerMTok: 10}}

// Voice is the call site of a voice conversation.
const Voice = "voice"

// The speech models of a voice conversation. The rows of VoiceSpeaking hold spoken characters as prompt tokens, and the rows
// of VoiceListening hold seconds.
const (
	VoiceSpeaking  = "inworld-tts-2-flash"
	VoiceListening = "inworld/inworld-stt-1"
)

// voicePrice is 15 USD per million characters and 0.10 USD per hour. It is not a setting.
var voicePrice = map[string]Price{VoiceSpeaking: {InputPerMTok: 15}, VoiceListening: {InputPerMTok: 0.10 / 3600 * 1e6}}

// ModelPrice returns the price of a model and its priced_as value. An exact, case-sensitive match in the table comes first,
// then the LiteLLM price list. Any other model gets the careful price, or the highest input and the highest output rate of
// the table when they are higher, so it never passes as free.
func ModelPrice(prices map[string]Price, model string) (p Price, pricedAs string) {
	if p, ok := prices[model]; ok {
		return p, model
	}
	if p, ok := listPrice(model); ok {
		return p, LiteLLM
	}
	p = carefulPrice
	for _, q := range prices {
		p = highest(p, q)
	}
	return p, MaxPriced
}

// Cost prices one call with ModelPrice.
func Cost(prices map[string]Price, model string, prompt, completion int64) (usd float64, pricedAs string) {
	p, pricedAs := ModelPrice(prices, model)
	return float64(prompt)*p.InputPerMTok/1e6 + float64(completion)*p.OutputPerMTok/1e6, pricedAs
}

// Config resolves the price table and the daily cap from the settings values. An absent table is empty, and an absent cap
// uses the code default; settings.Check has already refused an invalid stored value.
func Config(vals map[string]any) (map[string]Price, float64) {
	capUSD := DefaultCapUSD
	if f, ok := vals["llmDailyCapUsd"].(float64); ok {
		capUSD = f
	}
	m, _ := vals["llmModelPrices"].(map[string]any)
	prices := map[string]Price{}
	for name, v := range m {
		e, _ := v.(map[string]any)
		in, _ := e["inputPerMTok"].(float64)
		out, _ := e["outputPerMTok"].(float64)
		prices[name] = Price{InputPerMTok: in, OutputPerMTok: out}
	}
	return prices, capUSD
}

// CapReached reports whether today's spend reached the cap.
func CapReached(spentUSD, capUSD float64) bool { return spentUSD >= capUSD }

// Call is one model call to record. RunID 0, or an id that names no run, is stored as NULL.
type Call struct {
	CallSite, Provider, Model      string
	PromptTokens, CompletionTokens int64
	Estimated                      bool
	RunID                          int64
}

// Record prices the call with the stored price table and ModelPrice, and inserts one row. A call with provider ClaudeCode is
// stored at cost 0 with priced_as ClaudeCode, so the daily cap ignores it. A call with call site Speech,
// and a call of a speech model with call site Voice, has a fixed price.
func Record(ctx context.Context, d *sql.DB, c Call) error {
	snap, err := settings.Load(ctx, d)
	if err != nil {
		return err
	}
	prices, _ := Config(snap.Values)
	// claude-code runs on the operator's own subscription, so its rows cost 0 and the cap sum ignores them
	cost, as := 0.0, ClaudeCode
	if c.CallSite == Speech {
		cost, as = Cost(speechPrice, Speech, c.PromptTokens, c.CompletionTokens)
	} else if _, fixed := voicePrice[c.Model]; fixed && c.CallSite == Voice {
		cost, as = Cost(voicePrice, c.Model, c.PromptTokens, c.CompletionTokens)
	} else if c.Provider != ClaudeCode {
		cost, as = Cost(prices, c.Model, c.PromptTokens, c.CompletionTokens)
	}
	// at keeps the database default
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO model_spend (call_site, provider, model, priced_as, prompt_tokens, completion_tokens, estimated, cost_usd, run_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, (SELECT id FROM runs WHERE id = $9))`,
			c.CallSite, c.Provider, c.Model, as, c.PromptTokens, c.CompletionTokens, c.Estimated, cost, c.RunID)
		return err
	})
}

// Today returns the spend of now's UTC calendar day and the effective daily cap.
func Today(ctx context.Context, d *sql.DB, now time.Time) (spentUSD, capUSD float64, err error) {
	snap, err := settings.Load(ctx, d)
	if err != nil {
		return 0, 0, err
	}
	_, capUSD = Config(snap.Values)
	day := now.UTC().Truncate(24 * time.Hour)
	err = d.QueryRowContext(ctx, `SELECT COALESCE(sum(cost_usd), 0) FROM model_spend WHERE at >= $1 AND at < $2`,
		db.TS(day), db.TS(day.Add(24*time.Hour))).Scan(&spentUSD)
	return spentUSD, capUSD, err
}
