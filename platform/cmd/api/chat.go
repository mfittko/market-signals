package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
)

var errChatConfig = errors.New("chat provider unavailable or changed")

type chatSelection struct {
	runtime.ProviderConfig
	claude     bool
	completion int
}

func chatProvider(ctx context.Context, d *sql.DB, path, bin string) (chatSelection, error) {
	var pc chatSelection
	v, err := chat.CurrentSettings(ctx, d, path)
	if err != nil {
		return pc, errChatConfig
	}
	// Match settings import before validating a live file.
	if base, ok := v["OPENAI_BASE_URL"].(string); ok {
		v["OPENAI_BASE_URL"] = strings.TrimSpace(base)
	}
	for _, k := range []string{"provider", "model", "models", "OPENAI_BASE_URL", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "llmDailyCapUsd", "llmModelPrices"} {
		if settings.Check(settings.FromImport, k, v[k]) != nil {
			return pc, errChatConfig
		}
	}
	switch v["provider"] {
	case runtime.ClaudeCodeProvider:
		if override := v["claudeBin"]; bin == "" || (!settings.Cleared("claudeBin", override) && override != bin) {
			return pc, errChatConfig
		}
		pc.claude = true
		models, _ := v["models"].(map[string]any)
		pc.Model, _ = models[runtime.ClaudeCodeProvider].(string)
		if pc.Model == "" {
			pc.Model, _ = v["model"].(string)
		}
		// Local subscription calls are recorded at zero cost.
		return pc, nil
	case "openai", "openai-compatible":
	case nil, "":
		// resolveProvider treats even a single space as an Anthropic key.
		key, _ := v["ANTHROPIC_API_KEY"].(string)
		if provider, explicit := v["provider"]; (explicit && provider == nil) || key != "" {
			return pc, errChatConfig
		}
	default:
		return pc, errChatConfig
	}
	pc.BaseURL, pc.APIKey, pc.Model, pc.Configured = settings.OpenAIProvider(v)
	if !pc.Configured || strings.TrimSpace(pc.Model) == "" || settings.Check(settings.FromImport, "maxCompletionTokens", v["maxCompletionTokens"]) != nil {
		return pc, errChatConfig
	}
	budget, _ := v["maxCompletionTokens"].(float64)
	pc.completion = int(budget)
	prices, capUSD := spend.Config(v)
	if path != "" {
		// RecordSpend prices from the mirror. Don't charge with a stale table.
		snap, err := settings.Load(ctx, d)
		stored, _ := spend.Config(snap.Values)
		if err != nil || !maps.Equal(prices, stored) {
			return pc, errChatConfig
		}
	}
	// Either the console file or the Go settings API may have lowered the cap.
	spent, storedCap, err := spend.Today(ctx, d, time.Now())
	if err != nil || spend.CapReached(spent, min(capUSD, storedCap)) {
		return pc, errChatConfig
	}
	return pc, nil
}

func configureChat(cfg *api.Config, d *sql.DB, bin string, log *slog.Logger) {
	path := cfg.SettingsPath
	record := api.RecordSpend(d)
	claude := runtime.NewClaudeCode(bin, record, log)
	gw := runtime.NewGateway(nil, log)
	gw.Record = record
	gw.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.ChatModel = func(ctx context.Context) (runtime.Chatter, error) {
		selected, err := chatProvider(ctx, d, path, bin)
		if err != nil {
			return nil, err
		}
		pinned := func(ctx context.Context) (runtime.ProviderConfig, error) {
			current, err := chatProvider(ctx, d, path, bin)
			if err != nil || current != selected {
				return runtime.ProviderConfig{}, errChatConfig
			}
			return current.ProviderConfig, nil
		}
		if selected.claude {
			turn := *claude
			turn.Source = pinned
			turn.Model = selected.Model
			return &turn, nil
		}
		turn := *gw
		turn.Source = pinned
		turn.MaxCompletionTokens = selected.completion
		return &turn, nil
	}
	cfg.ChatTools = chatTools(d, path, http.DefaultClient)
}
