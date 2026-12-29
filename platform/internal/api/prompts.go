package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/prediction"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// gatesInfo in scripts/signal-server.mjs exposes the base chat prompt.
const chatSystem = "You are the trading copilot embedded in the market-signals local dashboard of a leveraged CFD trader. Each question carries a JSON context block: the currently viewed instrument/granularity, its quote, recent candles, the latest signal with verdict and realized outcomes, recent signal history, the trader's notes, and (once the bot has traded) a botPerformance summary per strategy — use it to answer \"why is the bot up/down\" questions; an axisGate block groups indicator evidence into five independent axes (trend-strength ADX, direction/regime, impulse, VWAP location, RSI exhaustion) — cite axis verdicts rather than re-deriving indicators; when the trader has saved any, a traderMemories block lists their standing rules/preferences — advisory context to weigh, never a substitute for the fail-safe clamps; a gatePrompts block carries the alert filter's current effective rules text (its note explains the bot/chat prompts) — use it if the trader wants to discuss or draft a revision (save_gate_prompt saves a draft; activation is a human act in settings); prior thread messages may precede the question. All timestamps in the context are ALREADY in the trader's local timezone (view.traderTimezone), matching the chart axis — quote them as-is, never convert, never mention UTC. Be brief: default to 2-5 sentences or a few tight bullets with concrete levels — no headers, no recap of the question, no closing offers unless something genuinely warrants a follow-up. Expand only when explicitly asked. You provide analysis, never order execution. When tools are available, use them to expand context before speculating: fxempire_articles for recent market news, sentinel_news for breaking geopolitical/macro news with an escalation flag, truthsocial_posts for market-moving Trump posts, live_rates for current cross-instrument rates, and web search for anything else time-sensitive. Prefer the provided context; fetch only what is missing. When you cite a headline from any news tool, link it: write [headline](url) using that item's own `url` field, so the trader can open the source. Omit the link only when the item carries no url. When the context contains a newsAlreadyFetched block, news for this thread was ALREADY fetched at the time it names and its headlines are in the thread above — reuse them and do NOT call a news tool again, unless the trader is asking for news now or explicitly wants something newer. End EVERY reply with a final line of exactly: <!--title: <max 48 chars summarizing this whole thread>--> — it is stripped before display and keeps the thread list meaningful."

func (s *Server) gatePrompts(w http.ResponseWriter, r *http.Request) {
	ctx, d := r.Context(), s.st.DB
	gates, err := prompt.List(ctx, d)
	if err != nil {
		s.fail500(w, err)
		return
	}
	cfg, err := settings.Load(ctx, d)
	if err != nil {
		s.fail500(w, err)
		return
	}
	var chatTools []string
	key, _ := cfg.Values["TYPESAFE_API_KEY"].(string)
	if prediction.Active(key, cfg.Values["predictionEnabled"]) {
		chatTools = append(chatTools, "market_prediction")
	}
	// Without a database and a chat turn the gateway lists every tool except market_prediction, open_page, run_action and fill_form.
	for _, def := range (&chat.ToolGateway{}).Defs() {
		chatTools = append(chatTools, def.Name)
	}
	bot := map[string]any{"toolset": []string{"fxempire_articles", "sentinel_news", "truthsocial_posts", "live_rates", "web_search"}, "strategyName": nil, "prompt": nil}
	var name, text string
	var version int
	err = d.QueryRowContext(ctx, `SELECT name,version,prompt FROM strategies WHERE active
		ORDER BY CASE WHEN engine_id>0 THEN engine_id END NULLS LAST, name, version LIMIT 1`).Scan(&name, &version, &text)
	if err == nil {
		bot["strategyName"] = fmt.Sprintf("%s v%d", name, version)
		bot["prompt"] = text
	} else if !errors.Is(err, sql.ErrNoRows) {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "gates": map[string]any{
		"filter": gates["filter"], "recheck": gates["recheck"],
		"bot": bot, "chat": map[string]any{"toolset": chatTools, "prompt": chatSystem},
	}})
}

func (s *Server) writePrompt(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, msg string) {
		writeJSON(w, status, map[string]any{"ok": false, "error": msg})
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		refuse(http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\ufeff"))))
	dec.UseNumber()
	var value any
	if err != nil || dec.Decode(&value) != nil || dec.Decode(new(any)) != io.EOF {
		refuse(http.StatusBadRequest, "invalid JSON")
		return
	}
	if value == nil {
		refuse(http.StatusBadRequest, "Cannot read properties of null (reading 'action')")
		return
	}
	body, _ := value.(map[string]any)
	ctx, d := r.Context(), s.st.DB
	action, _ := body["action"].(string)
	id := memoryNumber(body["id"])
	if action != "save" && id == 0 {
		refuse(http.StatusBadRequest, "id required")
		return
	}
	result := map[string]any{"ok": true}
	switch action {
	case "save":
		gate, _ := body["gate"].(string)
		text, _ := body["prompt"].(string)
		result["draft"], err = prompt.Save(ctx, d, gate, text, "manual")
	case "activate":
		result["id"] = id
		result["gate"], err = prompt.SetActive(ctx, d, id, true)
	case "deactivate":
		result["id"], result["active"] = id, false
		_, err = prompt.SetActive(ctx, d, id, false)
	default:
		refuse(http.StatusBadRequest, "unknown action")
		return
	}
	switch err {
	case nil:
		writeJSON(w, http.StatusOK, result)
	case prompt.ErrUnknown, prompt.ErrGate, prompt.ErrPrompt:
		refuse(http.StatusBadRequest, err.Error())
	default:
		s.fail500(w, err)
	}
}
