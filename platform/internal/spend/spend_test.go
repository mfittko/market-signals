package spend_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestCost(t *testing.T) {
	prices := map[string]spend.Price{
		"cheap": {InputPerMTok: 0.5, OutputPerMTok: 4},
		"dear":  {InputPerMTok: 2, OutputPerMTok: 3},
	}
	for _, c := range []struct {
		name, model, as    string
		prompt, completion int64
		want               float64
	}{
		{"known model", "cheap", "cheap", 1_000_000, 1_000_000, 4.5},
		{"other known model", "dear", "dear", 500_000, 0, 1},
		{"no tokens", "cheap", "cheap", 0, 0, 0},
		// the highest input rate of the table and the careful output rate, taken separately
		{"unknown model", "new-model", spend.MaxPriced, 1_000_000, 1_000_000, 6.5},
		{"match is case-sensitive", "Cheap", spend.MaxPriced, 0, 1_000_000, 4.5},
	} {
		got, as := spend.Cost(prices, c.model, c.prompt, c.completion)
		if math.Abs(got-c.want) > 1e-9 || as != c.as {
			t.Errorf("%s: got %v %q, want %v %q", c.name, got, as, c.want, c.as)
		}
	}
}

func TestConfigDefaultsAndStoredValues(t *testing.T) {
	prices, capUSD := spend.Config(map[string]any{})
	if capUSD != 5 || len(prices) != 0 {
		t.Fatalf("absent keys must resolve to no own price and the default cap: %v %v", prices, capUSD)
	}
	prices, capUSD = spend.Config(map[string]any{
		"llmDailyCapUsd": float64(12.5),
		"llmModelPrices": map[string]any{"m": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(2)}},
	})
	if capUSD != 12.5 || len(prices) != 1 || prices["m"] != (spend.Price{InputPerMTok: 1, OutputPerMTok: 2}) {
		t.Fatalf("stored keys win: %v %v", prices, capUSD)
	}
}

func TestCapReached(t *testing.T) {
	if spend.CapReached(4.99, 5) || !spend.CapReached(5, 5) || !spend.CapReached(6, 5) {
		t.Fatal("the cap is reached at spent >= cap")
	}
}

func TestMigrationChecks(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, err := pool.ExecContext(ctx, `INSERT INTO model_spend (call_site, provider, model, priced_as, prompt_tokens, completion_tokens, cost_usd)
		VALUES ('agent', 'p', 'm', 'm', 1, 2, 0.1)`); err != nil {
		t.Fatalf("a valid row must insert: %v", err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO model_spend (call_site, provider, model, priced_as, prompt_tokens, completion_tokens, cost_usd)
		VALUES ('agent', 'p', 'm', 'm', -1, 2, 0.1)`); err == nil {
		t.Fatal("a negative token count must be refused")
	}
}

func TestRecordPricesAndStoresOneRow(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{
		"llmModelPrices": map[string]any{"m": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(10)}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// run id 99 names no run, so it is stored as NULL
	for _, c := range []spend.Call{
		{CallSite: "coach", Provider: "http://p/v1/chat/completions", Model: "m", PromptTokens: 1_000_000, CompletionTokens: 100_000},
		{CallSite: "agent", Provider: "p", Model: "other", CompletionTokens: 1_000_000, Estimated: true, RunID: 99},
	} {
		if err := spend.Record(ctx, pool, c); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := pool.QueryContext(ctx, `SELECT call_site, model, priced_as, cost_usd, estimated, run_id IS NULL FROM model_spend ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		site, model, as string
		cost            float64
		est, noRun      bool
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.site, &r.model, &r.as, &r.cost, &r.est, &r.noRun); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := []row{{"coach", "m", "m", 2, false, true}, {"agent", "other", spend.MaxPriced, 10, true, true}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestRecordTakesTheFirstSourceThatKnowsTheModel(t *testing.T) {
	spend.UseLists(t, spend.Rates{"p/own": {9, 9}, "p/both": {1, 2}, "p/copy": {3, 4}},
		spend.Rates{"p/own": {9, 9}, "p/both": {2, 3}, "p/public": {5, 6}})
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{
		"llmModelPrices": map[string]any{"own": map[string]any{"inputPerMTok": 0.5, "outputPerMTok": 0.25}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	reading := spend.HeldRead(t) // a call does not wait for a read
	for _, c := range []struct {
		model, as string
		want      float64
	}{
		{"own", "own", 0.75},
		{"both", spend.LiteLLM, 5},
		{"public", spend.LiteLLM, 11},
		{"copy", spend.LiteLLM, 7},
		{"unknown", spend.MaxPriced, 5.5},
	} {
		if err := spend.Record(ctx, pool, spend.Call{CallSite: "agent", Provider: "p", Model: c.model, PromptTokens: 1_000_000, CompletionTokens: 1_000_000}); err != nil {
			t.Fatal(err)
		}
		var as string
		var cost float64
		if err := pool.QueryRowContext(ctx, `SELECT priced_as, cost_usd FROM model_spend ORDER BY id DESC LIMIT 1`).Scan(&as, &cost); err != nil {
			t.Fatal(err)
		}
		if as != c.as || math.Abs(cost-c.want) > 1e-9 {
			t.Errorf("%s: got %v %q, want %v %q", c.model, cost, as, c.want, c.as)
		}
	}
	select {
	case <-reading:
		t.Error("the read ended before the calls")
	default:
	}
}

func TestTheStoredTableChangesEveryPriceButSpeech(t *testing.T) {
	spend.UseLists(t, spend.Rates{"gpt-5.4-mini": {0.75, 4.5}, spend.VoiceSpeaking: {50, 50}, spend.VoiceListening: {50, 50}}, nil)
	pool := testutil.DB(t)
	ctx := context.Background()
	stored := map[string]any{"inputPerMTok": float64(100), "outputPerMTok": float64(100)}
	for _, c := range []struct {
		name  string
		table map[string]any
		agent float64
		as    string
	}{
		{"without a stored table", nil, 5.25, spend.LiteLLM},
		{"with a stored table", map[string]any{"gpt-5.4-mini": stored, "gpt-4o-mini-transcribe": stored, spend.Speech: stored,
			spend.VoiceSpeaking: stored, spend.VoiceListening: stored}, 200, "gpt-5.4-mini"},
	} {
		if c.table != nil {
			if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"llmModelPrices": c.table}, nil); err != nil {
				t.Fatal(err)
			}
		}
		for _, call := range []struct {
			site, model, as string
			want            float64
		}{
			{spend.Speech, "gpt-4o-mini-transcribe", spend.Speech, 16},
			{"agent", "gpt-5.4-mini", c.as, c.agent},
			{spend.Voice, "gpt-5.4-mini", c.as, c.agent},
			{spend.Voice, spend.VoiceSpeaking, spend.VoiceSpeaking, 15},
			{spend.Voice, spend.VoiceListening, spend.VoiceListening, 1000.0 / 36},
		} {
			if err := spend.Record(ctx, pool, spend.Call{CallSite: call.site, Provider: "p", Model: call.model, PromptTokens: 1_000_000, CompletionTokens: 1_000_000}); err != nil {
				t.Fatal(err)
			}
			var as string
			var cost float64
			if err := pool.QueryRowContext(ctx, `SELECT priced_as, cost_usd FROM model_spend ORDER BY id DESC LIMIT 1`).Scan(&as, &cost); err != nil {
				t.Fatal(err)
			}
			if as != call.as || math.Abs(cost-call.want) > 1e-9 {
				t.Errorf("%s, %s: got %v %q, want %v %q", c.name, call.site, cost, as, call.want, call.as)
			}
		}
	}
	if spent, _, err := spend.Today(ctx, pool, time.Now()); err != nil || math.Abs(spent-(237.25+205.25+30+2000.0/36)) > 1e-9 {
		t.Fatalf("speech must count in the spend of the day: %v %v", spent, err)
	}
}

func TestClaudeCodeRowsCostNothingAndStayOutsideTheCap(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	// the model has a price, so only the provider makes the row free
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{
		"llmModelPrices": map[string]any{"m": map[string]any{"inputPerMTok": float64(1), "outputPerMTok": float64(10)}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := spend.Record(ctx, pool, spend.Call{CallSite: "agent", Provider: spend.ClaudeCode, Model: "m", PromptTokens: 1_000_000, CompletionTokens: 1_000_000}); err != nil {
		t.Fatal(err)
	}
	var provider, as string
	var cost float64
	if err := pool.QueryRowContext(ctx, `SELECT provider, priced_as, cost_usd FROM model_spend`).Scan(&provider, &as, &cost); err != nil {
		t.Fatal(err)
	}
	if provider != "claude-code" || as != "claude-code" || cost != 0 {
		t.Fatalf("got %q %q %v", provider, as, cost)
	}
	spent, capUSD, err := spend.Today(ctx, pool, time.Now())
	if err != nil || spent != 0 || spend.CapReached(spent, capUSD) {
		t.Fatalf("claude-code rows must not count toward the cap: %v of %v, %v", spent, capUSD, err)
	}
}

func TestTodaySumsOnlyTheCurrentUTCDay(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	for _, r := range []struct {
		at   string
		cost float64
	}{{"2026-11-26T23:59:59Z", 100}, {"2026-11-27T00:00:00Z", 1.25}, {"2026-11-27T23:59:59Z", 2}, {"2026-11-28T00:00:00Z", 50}} {
		at, _ := time.Parse(time.RFC3339, r.at)
		if _, err := pool.ExecContext(ctx, `INSERT INTO model_spend (at, call_site, provider, model, priced_as, prompt_tokens, completion_tokens, cost_usd)
			VALUES ($1, 'agent', 'p', 'm', 'm', 0, 0, $2)`, db.TS(at), r.cost); err != nil {
			t.Fatal(err)
		}
	}
	// a New York evening is already the next UTC day; the window follows UTC
	ny, _ := time.LoadLocation("America/New_York")
	now := time.Date(2026, 11, 27, 20, 0, 0, 0, ny)
	spent, capUSD, err := spend.Today(ctx, pool, now)
	if err != nil || spent != 50 || capUSD != 5 {
		t.Fatalf("at %v: got %v of %v, %v", now, spent, capUSD, err)
	}
	spent, _, err = spend.Today(ctx, pool, time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC))
	if err != nil || spent != 3.25 {
		t.Fatalf("got %v %v, want 3.25", spent, err)
	}
	// the cap comes from the stored settings
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"llmDailyCapUsd": float64(12.5)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, capUSD, err = spend.Today(ctx, pool, now); err != nil || capUSD != 12.5 {
		t.Fatalf("stored cap: got %v %v, want 12.5", capUSD, err)
	}
}
