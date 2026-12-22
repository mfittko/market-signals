package api

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestGatePrompts(t *testing.T) {
	hs, st := setup(t)
	url := hs.URL + "/api/v1/gate-prompts"
	post := func(body string, code int, want string) {
		t.Helper()
		status, got := call(t, "POST", url, "", body, nil)
		var expected map[string]any
		if json.Unmarshal([]byte(want), &expected) != nil || status != code || !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s: %d %v want %d %v", body, status, got, code, expected)
		}
	}
	get := func() map[string]any {
		t.Helper()
		code, got := call(t, "GET", url, "", "", nil)
		if code != 200 || got["ok"] != true {
			t.Fatal(code, got)
		}
		return got["gates"].(map[string]any)
	}
	g := get()
	if len(g) != 4 {
		t.Fatal(g)
	}
	engine, err := os.ReadFile("../../../scripts/supertrend.mjs")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"filter", "recheck"} {
		v := g[name].(map[string]any)
		rules, suffix, ok := strings.Cut(v["prompt"].(string), " Reply JSON:")
		prefix := strings.ToUpper(name)
		if !ok || !strings.Contains(string(engine), prefix+"_RULES = '"+strings.ReplaceAll(rules, "'", "\\'")+"';") ||
			!strings.Contains(string(engine), prefix+"_SCHEMA_SUFFIX = ' Reply JSON:"+suffix+"';") ||
			v["promptVersion"] != "builtin" || len(v["toolset"].([]any)) != 0 || len(v["drafts"].([]any)) != 0 {
			t.Fatal(v)
		}
	}
	var chatTools []any
	for _, def := range (&chat.ToolGateway{}).Defs() {
		chatTools = append(chatTools, def.Name)
	}
	if !slices.Contains(chatTools, any("draft_alert_rule")) {
		t.Fatal(chatTools)
	}
	bot := g["bot"].(map[string]any)
	chatGate := g["chat"].(map[string]any)
	server, err := os.ReadFile("../../../scripts/signal-server.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if len(bot) != 3 || bot["strategyName"] != nil || bot["prompt"] != nil ||
		!reflect.DeepEqual(bot["toolset"], []any{"fxempire_articles", "sentinel_news", "truthsocial_posts", "live_rates", "web_search"}) ||
		!reflect.DeepEqual(chatGate["toolset"], chatTools) ||
		!strings.Contains(string(server), "const CHAT_SYSTEM = `"+strings.ReplaceAll(chatGate["prompt"].(string), "`", "\\`")+"`;") {
		t.Fatal(bot, chatGate)
	}
	if _, err := st.DB.Exec(`INSERT INTO strategies(name,version,prompt,created_by,created_at,active,archived,dedicated)
		VALUES('alpha',2,'rules','manual','2026-01-01T00:00:00.000000Z',1,0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromImport, map[string]any{"predictionEnabled": "1", "TYPESAFE_API_KEY": "\ufeff"}, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(get()["chat"].(map[string]any)["toolset"], chatGate["toolset"]) {
		t.Error("blank key changed the chat toolset")
	}
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromImport, map[string]any{"predictionEnabled": "1", "TYPESAFE_API_KEY": "fixture"}, nil); err != nil {
		t.Fatal(err)
	}
	post(`{"action":"save","gate":"filter","prompt":" x ","active":true,"createdBy":"chat"}`, 200, `{"ok":true,"draft":{"id":1,"gate":"filter","version":1}}`)
	if !reflect.DeepEqual(get()["filter"].(map[string]any)["prompt"], g["filter"].(map[string]any)["prompt"]) {
		t.Fatal("save changed the prompt")
	}
	post(`{"action":"activate","id":"1"}`, 200, `{"ok":true,"id":1,"gate":"filter"}`)
	g = get()
	bot = g["bot"].(map[string]any)
	if bot["strategyName"] != "alpha v2" || bot["prompt"] != "rules" ||
		!reflect.DeepEqual(g["chat"].(map[string]any)["toolset"], append([]any{"market_prediction"}, chatTools...)) {
		t.Fatal(g)
	}
	filter := g["filter"].(map[string]any)
	row := filter["drafts"].([]any)[0].(map[string]any)
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", row["created_at"].(string)); err != nil {
		t.Fatal(err)
	}
	delete(row, "created_at")
	if filter["promptVersion"] != 1.0 || filter["prompt"] != `x Reply JSON: {"alert": boolean, "reason": "<max 90 chars>"}.` ||
		!reflect.DeepEqual(row, map[string]any{"id": 1.0, "gate": "filter", "version": 1.0, "prompt": "x", "active": 1.0, "created_by": "manual"}) {
		t.Fatal(filter)
	}
	// a negative engine_id marks a version the engine deleted; it sorts after the ones the engine holds
	if _, err := st.DB.Exec(`UPDATE strategies SET engine_id=-2 WHERE name='alpha';
		INSERT INTO strategies(name,version,prompt,created_by,created_at,active,archived,dedicated,engine_id)
		VALUES('beta',1,'beta rules','manual','2026-01-01T00:00:00.000000Z',1,0,0,7)`); err != nil {
		t.Fatal(err)
	}
	if bot = get()["bot"].(map[string]any); bot["strategyName"] != "beta v1" || bot["prompt"] != "beta rules" {
		t.Fatal(bot)
	}
	post(`{"action":"deactivate","id":1}`, 200, `{"ok":true,"id":1,"active":false}`)
	const save = `{"action":"save","gate":"filter","prompt":"x"}`
	post("\ufeff\ufeff"+save, 400, `{"ok":false,"error":"invalid JSON"}`)
	post("\ufeff"+save, 200, `{"ok":true,"draft":{"id":2,"gate":"filter","version":2}}`)
	post(`{"action":"save","gate":"filter","prompt":"x","id":1e400}`, 200, `{"ok":true,"draft":{"id":3,"gate":"filter","version":3}}`)
	if get()["filter"].(map[string]any)["promptVersion"] != "builtin" {
		t.Fatal("save activated a draft")
	}
	for _, body := range []string{`[]`, `"abc"`, `1`, `true`} {
		post(body, 400, `{"ok":false,"error":"id required"}`)
	}
	post("null", 400, `{"ok":false,"error":"Cannot read properties of null (reading 'action')"}`)
	for body, msg := range map[string]string{
		`{}{}`:                            "invalid JSON",
		`{} {}`:                           "invalid JSON",
		`{"action":"save","gate":"chat"}`: "gate must be one of: filter, recheck",
		`{"action":"save","gate":"recheck","prompt":1}`: "prompt must be 1-4000 chars",
		`{"action":"activate","id":1.2}`:                "id required",
		`{"action":"activate","id":1e400}`:              "id required",
		`{"action":"deactivate","id":88}`:               "unknown gate prompt",
		`{"action":"bad","id":1}`:                       "unknown action",
	} {
		post(body, 400, `{"ok":false,"error":"`+msg+`"}`)
	}
	post(strings.Repeat("x", 65537), 413, `{"ok":false,"error":"body too large"}`)
}
