package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
)

const (
	// The engine reads 20 rows, and the flip it judges is one of them. The hook stores that flip after the verdict.
	filterHistory = 19
	filterNotes   = 1500 // UTF-16 units
)

// FlipJudge judges fresh flips with the ported LLM filter from the Go store. All fields are required.
type FlipJudge struct {
	DB      *sql.DB
	Gateway *runtime.Gateway    // the gateway of the filter; each OpenAI provider uses a copy with its own Source
	Claude  *runtime.ClaudeCode // Bin is "" when the host has no claude binary
	Root    string              // where a relative notesFile starts: the repository root
	Zone    *time.Location      // a named IANA zone, because the payload reports its name
	Log     *slog.Logger
	Now     func() time.Time // ends the news window

	alpaca bool // the calls are for a flip of Alpaca; Decide sets it
}

// alpacaShare is the part of the daily model budget that the flips and the bots of Alpaca may use. The rest stays
// for oanda and the copilot.
const alpacaShare = 0.8

// kindNote is the sentence about the instrument that ends the instructions of the filter and the recheck. An instrument of
// oanda has none.
func kindNote(ctx context.Context, d *sql.DB, inst string) (string, error) {
	in, err := marketdata.LookupInstrument(ctx, d, inst)
	name := map[string]string{"etf": "fund", "stock": "stock"}[in.Kind]
	if name == "" {
		return "", err
	}
	return " The instrument is a US " + name + " and no CFD. It trades from 9:30 to 16:00 New York time. Its volume comes from one exchange only, so ignore the volume.", err
}

// Decide is the alert.FlipJudge of the api. A failed read of the settings, memories, prompt or history returns its
// error, so a later cycle judges the flip. Missing notes and a failed news read only leave their part out.
func (j *FlipJudge) Decide(ctx context.Context, inst, gran string, closed []marketdata.Candle) (alert.FlipDecision, error) {
	snap, err := settings.Load(ctx, j.DB)
	if err != nil {
		return alert.FlipDecision{}, err
	}
	own := *j
	own.alpaca = settings.NoSignals(inst)
	in := runtime.FlipInput{Instrument: inst, Granularity: gran, Candles: closed, Settings: snap.Values, Location: j.Zone,
		Notes: j.notes(snap.Values), Providers: own.providers(snap.Values)}
	if in.Memories, err = memory.Context(ctx, j.DB); err != nil {
		return alert.FlipDecision{}, err
	}
	gates, err := prompt.List(ctx, j.DB)
	if err != nil {
		return alert.FlipDecision{}, err
	}
	note, err := kindNote(ctx, j.DB, inst)
	if err != nil {
		return alert.FlipDecision{}, err
	}
	in.System, in.PromptVersion = gates["filter"].Prompt+note, gates["filter"].PromptVersion
	if in.History, err = alert.RecentFlips(ctx, j.DB, inst, gran, filterHistory); err != nil {
		return alert.FlipDecision{}, err
	}
	if err := alert.WithOutcomes(ctx, j.DB, in.History); err != nil {
		return alert.FlipDecision{}, err
	}
	now := j.Now()
	items, err := readNews(ctx, j.DB, inst, now.Add(-24*time.Hour), now, 5)
	if err == nil && len(items) > 0 {
		in.Sentinel, err = domain.EncodeSnapshot(newSentinelBlock(items, snap.Values))
	}
	if err != nil {
		j.Log.Warn("flip filter omits the news", "instrument", inst, "err", err)
	}
	return runtime.DecideFlip(ctx, in)
}

// notes returns the end of the notes file, or "" when it does not read.
func (j *FlipJudge) notes(values map[string]any) string {
	path, _ := values["notesFile"].(string)
	if path == "" {
		path = "data/notes.md"
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(j.Root, path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	u := utf16.Encode([]rune(string(b)))
	return string(utf16.Decode(u[max(0, len(u)-filterNotes):]))
}

// providers is the engine's provider resolution: the primary, then the fallback unless it is unset, none or the
// primary. The stored choice for the filter replaces the primary and its model. It is empty when the filter is off.
func (j *FlipJudge) providers(values map[string]any) []runtime.FilterProvider {
	str := func(k string) string { s, _ := values[k].(string); return strings.TrimSpace(s) }
	primary := str("provider")
	own, chosen := values[settings.FilterModel].(map[string]any)
	if chosen {
		primary, _ = own["provider"].(string)
	}
	if primary == "" {
		switch {
		case str("ANTHROPIC_API_KEY") != "":
			primary = "anthropic"
		case str("OPENAI_API_KEY") != "":
			primary = "openai"
		}
	}
	if primary == "" || primary == "none" {
		return nil
	}
	if primary == "openai" && str("OPENAI_BASE_URL") != "" {
		primary = "openai-compatible"
	}
	first := values
	if chosen {
		// copies, because the caller and the fallback keep the stored values
		models := map[string]any{}
		stored, _ := values["models"].(map[string]any)
		maps.Copy(models, stored)
		models[primary] = own["model"]
		first = maps.Clone(values)
		first["provider"], first["models"] = primary, models
	}
	out := []runtime.FilterProvider{{Name: primary, Chat: j.backend(primary, first)}}
	if fallback := str("llmFallbackProvider"); fallback != "" && fallback != "none" && fallback != primary {
		v := maps.Clone(values)
		v["provider"] = fallback
		delete(v, "model") // the flat model belongs to the primary
		if fallback == "openai" {
			delete(v, "OPENAI_BASE_URL") // the base URL belongs to openai-compatible
		}
		out = append(out, runtime.FilterProvider{Name: fallback, Chat: j.backend(fallback, v)})
	}
	return out
}

// claudeUsable reports whether found, the claude program of the api start, can run. As in the chat, a claudeBin that names
// another program is refused.
func claudeUsable(found string, values map[string]any) bool {
	bin, _ := values["claudeBin"].(string)
	return found != "" && (bin == "" || bin == found)
}

// backend returns the model of the provider name, which values select as the active provider. A provider that cannot
// run here fails each call as not configured, and the gateway logs why.
func (j *FlipJudge) backend(name string, values map[string]any) runtime.Chatter {
	var unavailable error
	switch name {
	case runtime.ClaudeCodeProvider:
		if claudeUsable(j.Claude.Bin, values) {
			c := *j.Claude
			models, _ := values["models"].(map[string]any)
			if c.Model, _ = models[name].(string); c.Model == "" {
				c.Model, _ = values["model"].(string)
			}
			return &c
		}
		unavailable = errors.New("claude-code has no usable claude binary")
	case "openai", "openai-compatible":
	default:
		unavailable = fmt.Errorf("provider %s has no Go backend", name)
	}
	gw := *j.Gateway
	gw.Source = func(ctx context.Context) (runtime.ProviderConfig, error) {
		if unavailable != nil {
			return runtime.ProviderConfig{}, unavailable
		}
		spent, capUSD, err := spendToday(ctx, j.DB, time.Now())
		if err != nil {
			return runtime.ProviderConfig{}, err
		}
		if j.alpaca {
			capUSD *= alpacaShare
		}
		base, key, model, ok := settings.OpenAIProvider(values)
		return runtime.ProviderConfig{Configured: ok, BaseURL: base, APIKey: key, Model: model, CapReached: spend.CapReached(spent, capUSD)}, nil
	}
	return &gw
}
