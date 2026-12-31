package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

const chatBody = `{"message":" x ","page":"instrument","instrument":"EUR/USD","granularity":"M5","tz":"Europe/Berlin"}`
const chatAnswer = `{"role":"assistant","content":"ok"}`
const chatTool = `{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"fxempire_articles","arguments":"{}"}}]}`

func chatServer(t *testing.T, reply func(*http.Request) string) *Server {
	model := runtime.NewGateway(func(context.Context) (runtime.ProviderConfig, error) {
		return runtime.ProviderConfig{Configured: true, BaseURL: "https://model.invalid", Model: "test"}, nil
	}, nil)
	model.Record = func(context.Context, runtime.SpendCall) error { return nil }
	model.HTTP.Transport = speechStub(func(r *http.Request) *http.Response {
		body := `{"choices":[{"message":` + reply(r) + `}]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
	})
	return New(Config{ChatModel: func(context.Context) (runtime.Chatter, error) { return model, nil }, ChatTools: &chat.ToolGateway{}}, queue.NewDB(testutil.DB(t)), slog.Default())
}

// pageBody is a question from a page without a chart, with the fields of the page.
func pageBody(fields string) string { return `{"message":"x","tz":"Europe/Berlin"` + fields + `}` }

func chatPost(s *Server, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat", strings.NewReader(body)))
	return w
}

func TestChatMarketContext(t *testing.T) {
	var input string
	s := chatServer(t, func(r *http.Request) string {
		var req struct{ Messages []chatMsg }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		input = req.Messages[1].Content
		return chatAnswer
	})
	d := s.st.DB
	start := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	for i := range 40 {
		at := db.TS(start.Add(time.Duration(i) * 5 * time.Minute))
		if _, err := d.Exec(`INSERT INTO candles VALUES ('EUR/USD','M5',?,10,60,8,?,25)`, at, 10+i); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`INSERT INTO signals (instrument,granularity,time,kind,signal,price,reason)
			VALUES ('EUR/USD','M5',?,'supertrend-flip','sell',10,'private')`, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO candles VALUES ('EUR/USD','M1',?,1,9999,1,9999,1), ('GBP/USD','M5',?,1,9999,1,9999,1)`, db.TS(start), db.TS(start)); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Save(t.Context(), d, "Wait for close", nil, nil); err != nil {
		t.Fatal(err)
	}
	seedExec(t, s, `INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI','commodities'), ('EUR/USD','Euro','currencies')`)
	chatPost(s, chatBody)
	var m struct {
		Instruments    string
		Quote          struct{ Last float64 }
		Candles        []liveCandle
		Signals        []liveSignal
		AxisGate       struct{ Instrument, At string }
		TraderMemories string
	}
	if json.Unmarshal([]byte(input), &m) != nil || m.Instruments != "EUR/USD, WTICO/USD" || len(m.Candles) != 24 || m.Quote.Last != 49 ||
		len(m.Signals) != 10 || m.Signals[0].Signal != "sell" || m.AxisGate.Instrument != "EUR/USD" ||
		m.AxisGate.At != "2026-10-25T04:15:00+01:00" || m.Signals[0].Time != m.AxisGate.At ||
		!strings.Contains(m.TraderMemories, "Wait for close") || strings.Contains(input, "private") || strings.Contains(input, "9999") {
		t.Fatal(input)
	}
	chatPost(s, strings.Replace(chatBody, "EUR/USD", "GBP/USD", 1))
	if !strings.Contains(input, `"last":9999`) || !strings.Contains(input, `"time":"2026-10-25T02:00:00+02:00"`) || strings.Contains(input, "sell") {
		t.Fatal(input)
	}
	chatPost(s, strings.Replace(chatBody, "M5", "H1", 1))
	for _, missing := range []string{`"quote":null`, `"candles":[]`, `"signals":[]`, `"axisGate":null`} {
		if !strings.Contains(input, missing) {
			t.Fatal(input)
		}
	}
}

func TestChatQuoteElapsedDay(t *testing.T) {
	s := chatServer(t, func(*http.Request) string { return chatAnswer })
	end := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		gran string
		ages []int
		want bool
	}{
		{"H25", []int{25, 0}, false},
		{"H12", []int{72, 12, 0}, false},
		{"H6", []int{48, 24, 6, 0}, true},
	} {
		for _, age := range tc.ages {
			at := db.TS(end.Add(-time.Duration(age) * time.Hour))
			if _, err := s.st.DB.Exec(`INSERT INTO candles VALUES ('EUR/USD',?,?,24,100,1,?,25)`, tc.gran, at, 48-age/2); err != nil {
				t.Fatal(err)
			}
		}
		market, err := s.chatMarket(t.Context(), "EUR/USD", tc.gran, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		change := market["quote"].(*indicator.QuoteResult).Change24hPct
		if (change != nil) != tc.want || change != nil && *change != 33.33 {
			t.Errorf("%s unexpected 24h change %v", tc.gran, change)
		}
	}
}

// An old console tab can still call the paths of the removed engine proxy.
func TestEnginePathsAreGone(t *testing.T) {
	h := New(Config{}, queue.NewDB(testutil.DB(t)), slog.Default()).Handler()
	for _, route := range []string{"chat", "threads", "messages", "settings", "strategies", "strategies/activate", "memories", "portfolio", "signals", "health", "predict", "predictions", "alert-rules"} {
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, "http://localhost/api/v1/engine/"+route, strings.NewReader("{}")))
			if w.Code != 404 {
				t.Errorf("%s %s: got %d, want 404", method, route, w.Code)
			}
		}
	}
}

func TestChatGuards(t *testing.T) {
	if w := chatPost(New(Config{}, nil, slog.Default()), chatBody); w.Code != 404 {
		t.Fatal(w.Code)
	}

	s := chatServer(t, func(*http.Request) string { t.Fatal("unexpected model call"); return "" })
	r := httptest.NewRequest("POST", "http://localhost/api/v1/chat", strings.NewReader(chatBody))
	r.Header.Set("Origin", "https://other.invalid")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	d := s.st.DB
	id, err := chat.CreateThread(t.Context(), d, "existing", "EUR/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	resume := chatBody[:len(chatBody)-1] + `,"threadId":"` + id + `"}`
	for body, code := range map[string]int{
		"{": 400, chatBody + "{}": 400, chatBody + strings.Repeat(" ", 65536): 400,
		`{"history":[],` + chatBody[1:]: 400, `{"system":"evil",` + chatBody[1:]: 400,
		`{"threadId":42,` + chatBody[1:]: 400, `{"threadId":"unknown",` + chatBody[1:]: 404,
		strings.Replace(chatBody, " x ", "\ufeff", 1):                           400,
		strings.Replace(chatBody, " x ", strings.Repeat("😀", 2000)+"\u0085", 1): 400,
		strings.Replace(chatBody, " x ", "  ", 1):                               400,
		strings.Replace(chatBody, " x ", strings.Repeat("😀", 2000)+"x", 1):      400,
		strings.Replace(chatBody, "EUR/USD", "!", 1):                            400,
		strings.Replace(chatBody, "M5", "bad", 1):                               400,
		strings.Replace(chatBody, "Europe/Berlin", "bad zone", 1):               400,
		strings.Replace(chatBody, "EUR/USD", "", 1):                             400,
		strings.Replace(chatBody, "M5", "", 1):                                  400,
		strings.Replace(chatBody, `"instrument"`, `"portfolio"`, 1):             400, // a chart on another page
		pageBody(``):                                   400,
		pageBody(`,"page":""`):                         400,
		pageBody(`,"page":"unknown"`):                  400,
		pageBody(`,"page":"/runs"`):                    400,
		pageBody(`,"page":"desk","id":"1"`):            400,
		pageBody(`,"page":"instrument","id":"1"`):      400,
		pageBody(`,"page":"run"`):                      400,
		pageBody(`,"page":"run","id":7`):               400,
		pageBody(`,"page":"run","id":"0"`):             400,
		pageBody(`,"page":"run","id":"-1"`):            400,
		pageBody(`,"page":"run","id":"07"`):            400,
		pageBody(`,"page":"run","id":"1 OR 1"`):        400,
		pageBody(`,"page":"strategies","id":"../run"`): 400,
		pageBody(`,"page":"runs","pageData":"text"`):   400,
	} {
		w := chatPost(s, body)
		var out map[string]string
		if w.Code != code || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["error"] == "" {
			t.Fatalf("want %d got %d %s", code, w.Code, w.Body)
		}
	}
	var threads, messages int
	if err := d.QueryRow("SELECT (SELECT count(*) FROM chat_threads), count(*) FROM chat_messages").Scan(&threads, &messages); err != nil || threads != 1 || messages != 0 {
		t.Fatal(threads, messages, err)
	}
	// Fail the history read and user insert, then thread lookup and creation.
	for _, stmt := range []string{"DROP TABLE chat_messages", "DROP TABLE chat_threads"} {
		if _, err := d.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		for _, body := range []string{resume, chatBody} {
			if w := chatPost(s, body); w.Code != 500 || w.Body.String() != "{\"error\":\"internal error\"}\n" {
				t.Fatal(w.Code, w.Body)
			}
		}
		if stmt == "DROP TABLE chat_messages" {
			if err := d.QueryRow("SELECT count(*) FROM chat_threads").Scan(&threads); err != nil || threads != 1 {
				t.Fatal("abandoned thread", threads, err)
			}
		}
	}
}

func chatFrames(t *testing.T, w *httptest.ResponseRecorder) []map[string]string {
	t.Helper()
	if w.Header().Get("Content-Type") != "text/event-stream" || !w.Flushed || !strings.HasSuffix(w.Body.String(), "\n\n") {
		t.Fatal(w.Header(), w.Body)
	}
	var frames []map[string]string
	for _, line := range strings.Split(strings.TrimSuffix(w.Body.String(), "\n\n"), "\n\n") {
		var event map[string]any
		if !strings.HasPrefix(line, "data: ") || json.Unmarshal([]byte(line[6:]), &event) != nil {
			t.Fatal(line)
		}
		texts := map[string]string{}
		for key, value := range event {
			if text, ok := value.(string); ok { // a card also has other values
				texts[key] = text
			}
		}
		frames = append(frames, texts)
	}
	return frames
}

func TestChatTurn(t *testing.T) {
	var calls [][]chatMsg
	s := chatServer(t, func(r *http.Request) string {
		var req struct{ Messages []chatMsg }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		calls = append(calls, req.Messages)
		if len(calls) == 1 {
			return chatTool
		}
		return chatAnswer
	})
	s.cfg.ChatTools.Articles = func(context.Context, int, int) (string, error) { return "fixture", nil }
	ctx, d := t.Context(), s.st.DB
	frames := chatFrames(t, chatPost(s, `{"threadId":null,`+chatBody[1:]))
	id := frames[0]["id"]
	thread, err := chat.GetThread(ctx, d, id)
	if err != nil || *thread.Instrument != "EUR/USD" || *thread.Granularity != "M5" || thread.Title == "" ||
		!reflect.DeepEqual(frames[0], map[string]string{"type": "thread", "id": id, "title": thread.Title}) {
		t.Fatal(thread, frames, err)
	}
	check := func(events []map[string]string, question string, n int) {
		t.Helper()
		rows, err := chat.Messages(ctx, d, id)
		if err != nil || len(rows) != n || rows[n-2].Content != question || rows[n-2].Role != "user" ||
			rows[n-1].Role != "assistant" || rows[n-1].Content != "ok" || !reflect.DeepEqual(events, []map[string]string{
			{"type": "turn", "id": rows[n-2].Key}, {"type": "delta", "text": "ok"}, {"type": "done", "reply": "ok"},
		}) {
			t.Fatal(rows, events, err)
		}
	}
	if !reflect.DeepEqual(frames[2:4], []map[string]string{
		{"type": "tool", "name": "fxempire_articles", "state": "running"},
		{"type": "tool", "name": "fxempire_articles", "state": "done"},
	}) {
		t.Fatal(frames)
	}
	check(append(frames[1:2:2], frames[4:]...), "x", 2)
	if len(calls) != 2 || calls[1][3].Role != "tool" || !strings.Contains(calls[1][3].Content, "fixture") {
		t.Fatal(calls)
	}
	check(chatFrames(t, chatPost(s, `{"threadId":"`+id+`",`+strings.Replace(chatBody[1:], " x ", "\u0085", 1))), "\u0085", 4)
	if _, err := d.Exec("INSERT INTO chat_threads (source_key,title,created_at) VALUES ('thread:1','old','2026-01-01T00:00:00.000000Z')"); err != nil {
		t.Fatal(err)
	}
	id = "thread:1"
	var history []chatMsg
	for i := range 14 {
		msg := chatMsg{[]string{"user", "assistant"}[i%2], fmt.Sprintf("prior %d", i)}
		history = append(history, msg)
		if _, err := chat.AppendMessage(ctx, d, id, msg.Role, msg.Content, nil); err != nil {
			t.Fatal(err)
		}
	}
	question := strings.Repeat("😀", 2000)
	check(chatFrames(t, chatPost(s, `{"threadId":"thread:1",`+strings.Replace(chatBody[1:], " x ", "\ufeff"+question, 1))), question, 16)
	m := calls[3]
	var input struct {
		View     struct{ Instrument, Granularity, TraderTimezone string }
		History  []chatMsg
		Question string
	}
	if m[0].Role != "system" || m[0].Content != calls[0][0].Content || m[1].Role != "user" ||
		json.Unmarshal([]byte(m[1].Content), &input) != nil || input.View.Instrument != "EUR/USD" ||
		input.View.Granularity != "M5" || input.View.TraderTimezone != "Europe/Berlin" ||
		!reflect.DeepEqual(input.History, history[2:]) || input.Question != question {
		t.Fatal(m)
	}
}

const allSources = "Request all the data sources that you need in one reply, with at most 4 tool calls."

func TestChatWithoutInstrument(t *testing.T) {
	var calls [][]chatMsg
	s := chatServer(t, func(r *http.Request) string {
		var req struct{ Messages []chatMsg }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if calls = append(calls, req.Messages); len(calls) == 1 {
			return strings.Replace(chatTool, "fxempire_articles", "sentinel_news", 1)
		}
		return chatAnswer
	})
	s.cfg.ChatTools.Sentinel = func(context.Context, string, int, int) ([]byte, error) { t.Error("read the news"); return nil, nil }
	if _, err := memory.Save(t.Context(), s.st.DB, "Wait for close", nil, nil); err != nil {
		t.Fatal(err)
	}
	seedExec(t, s, `INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI','commodities'), ('EUR/USD','Euro','currencies')`)
	id := chatFrames(t, chatPost(s, pageBody(`,"page":"catalogue"`)))[0]["id"]
	var nulls bool
	if err := s.st.DB.QueryRow("SELECT instrument IS NULL AND granularity IS NULL FROM chat_threads WHERE source_key=?", id).Scan(&nulls); err != nil || !nulls {
		t.Fatal("the conversation has an instrument", err)
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(calls[0][1].Content), &input); err != nil {
		t.Fatal(err)
	}
	now, _ := input["now"].(string)
	if _, err := time.Parse(time.RFC3339, now); err != nil {
		t.Error(err)
	}
	delete(input, "now")
	if want := map[string]any{"view": map[string]any{"page": "catalogue", "traderTimezone": "Europe/Berlin"},
		"instruments": "EUR/USD, WTICO/USD", "pageData": map[string]any{"note": "This page has no data."}, "traderMemories": "- [w3] Wait for close", "history": nil, "question": "x"}; !reflect.DeepEqual(input, want) {
		t.Errorf("got %v, want %v", input, want)
	}
	if len(calls) != 2 || !strings.Contains(calls[1][3].Content, "name an instrument") {
		t.Errorf("the model did not get the refusal: %v", calls)
	}
	const rule = "instruments lists every instrument of the console. Match a common name such as WTI or gold with it, and ask which one is meant only when several fit or none fits."
	if system := calls[0][0].Content; !strings.Contains(system, rule) || !strings.Contains(system, allSources) {
		t.Errorf("the system text is %q", system)
	}
}

func TestChatInstrumentsReadFails(t *testing.T) {
	s := chatServer(t, func(*http.Request) string { t.Error("unexpected model call"); return chatAnswer })
	seedExec(t, s, "DROP TABLE instruments")
	frames := chatFrames(t, chatPost(s, chatBody))
	if !reflect.DeepEqual(frames[len(frames)-1], map[string]string{"type": "error", "error": "chat failed"}) {
		t.Fatal(frames)
	}
}

func TestChatThreads(t *testing.T) {
	var views []map[string]string
	s := chatServer(t, func(r *http.Request) string {
		var req struct{ Messages []chatMsg }
		var in struct{ View map[string]string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || json.Unmarshal([]byte(req.Messages[1].Content), &in) != nil {
			t.Fatal("invalid model request")
		}
		views = append(views, in.View)
		return chatAnswer
	})
	get := func(path string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/chat/threads"+path, nil))
		if w.Code != want {
			t.Fatal(path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	get("/missing/messages", 404)
	if got := get("", 200); !strings.Contains(got, `"threads":[]`) {
		t.Fatal(got)
	}
	noChart := pageBody(`,"page":"portfolio"`)
	first := chatFrames(t, chatPost(s, chatBody))
	id := first[0]["id"]
	next := chatFrames(t, chatPost(s, `{"threadId":"`+id+`",`+strings.NewReplacer("EUR/USD", "GBP/USD", "M5", "H1").Replace(chatBody[1:])))
	chatFrames(t, chatPost(s, `{"threadId":"`+id+`",`+noChart[1:]))
	plain := chatFrames(t, chatPost(s, noChart))[0]["id"]
	if got, want := fmt.Sprint(views), "[map[granularity:M5 instrument:EUR/USD page:instrument traderTimezone:Europe/Berlin] map[granularity:H1 instrument:GBP/USD page:instrument traderTimezone:Europe/Berlin] map[page:portfolio traderTimezone:Europe/Berlin] map[page:portfolio traderTimezone:Europe/Berlin]]"; got != want {
		t.Fatalf("got the views %s, want %s", got, want)
	}
	_, err := s.st.DB.Exec(`INSERT INTO chat_threads (source_key,title,instrument,granularity,created_at) VALUES
		('thread:7','full','EUR/USD','M5','2018-01-01T00:00:00.000000Z'), ('thread:8','partial','EUR/USD',NULL,'2019-01-01T00:00:00.000000Z'),
		('thread:9','old',NULL,NULL,'2020-01-01T00:00:00.000000Z');
		INSERT INTO chat_messages (source_key,thread_key,role,content,context,created_at) VALUES
		('message:10','thread:9','assistant','answer','"private"','2020-01-01T00:00:00.000000Z'),
		('message:2','thread:9','user','ask',NULL,'2020-01-01T00:00:00.000000Z')`)
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Threads []map[string]any }
	if err := json.Unmarshal([]byte(get("", 200)), &list); err != nil {
		t.Fatal(err)
	}
	for _, thread := range list.Threads {
		delete(thread, "created_at")
	}
	// the newest first, each with the instrument and timeframe of its first question
	row := func(id, title string, instrument, granularity any, messages float64, deletable bool) map[string]any {
		return map[string]any{"id": id, "title": title, "instrument": instrument, "granularity": granularity, "messages": messages, "deletable": deletable}
	}
	if want := []map[string]any{row(plain, "x", nil, nil, 2, true), row(id, "x", "EUR/USD", "M5", 6, true), row("thread:9", "old", nil, nil, 2, false),
		row("thread:8", "partial", "EUR/USD", nil, 0, false), row("thread:7", "full", "EUR/USD", "M5", 0, true)}; !reflect.DeepEqual(list.Threads, want) {
		t.Fatalf("got %v, want %v", list.Threads, want)
	}
	var history struct {
		Messages []struct{ ID, Role, Content string }
	}
	got := get("/"+id+"/messages", 200)
	if json.Unmarshal([]byte(got), &history) != nil || len(history.Messages) != 6 ||
		history.Messages[0].ID != first[1]["id"] || history.Messages[2].ID != next[0]["id"] ||
		history.Messages[3].Content != "ok" || history.Messages[3].Role != "assistant" {
		t.Fatal(got)
	}
	got = get("/thread:9/messages", 200)
	if json.Unmarshal([]byte(got), &history) != nil || len(history.Messages) != 2 || strings.Contains(got, "private") ||
		history.Messages[0].ID != "message:2" || history.Messages[1].ID != "message:10" {
		t.Fatal(got)
	}
	for _, stmt := range []string{"DROP TABLE chat_messages", "DROP TABLE chat_threads"} {
		if _, err := s.st.DB.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		get("", 500)
		get("/"+id+"/messages", 500)
	}
}

const propose = `{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"save_memory","arguments":"{\"content\":\"wait\",\"weight\":4}"}}]}`

func TestChatDelete(t *testing.T) {
	calls := 0
	s := chatServer(t, func(*http.Request) string {
		calls++
		if calls == 1 {
			return propose
		}
		return chatAnswer
	})
	d := s.st.DB
	const imported = `INSERT INTO chat_threads VALUES ('thread:1','import','EUR/USD','M5','2020-01-01T00:00:00.000000Z')`
	if _, err := d.Exec(imported + `;
		INSERT INTO chat_threads VALUES ('thread:2','old',NULL,NULL,'2020-01-01T00:00:00.000000Z')`); err != nil {
		t.Fatal(err)
	}
	frames := chatFrames(t, chatPost(s, `{"threadId":"thread:1",`+chatBody[1:]))
	if len(frames) != 6 || frames[4]["type"] != "card" || frames[4]["id"] == "" || frames[5]["type"] != "done" {
		t.Fatal(frames)
	}
	other := chatFrames(t, chatPost(s, chatBody))[0]["id"]
	plain := chatFrames(t, chatPost(s, pageBody(`,"page":"catalogue"`)))[0]["id"]
	remove := func(path, origin string, want int) {
		t.Helper()
		r := httptest.NewRequest("DELETE", "http://localhost/api/v1/chat/threads/"+path, nil)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(path, w.Code, w.Body)
		}
	}
	remove("thread:1", "https://other.invalid", 403)
	remove("missing", "", 404)
	remove("thread:2", "", 404) // imported without an instrument
	remove(plain, "", 200)
	remove(plain, "", 404)
	if _, err := d.Exec("CREATE TRIGGER refuse BEFORE DELETE ON chat_messages BEGIN SELECT RAISE(ABORT, 'fail'); END"); err != nil {
		t.Fatal(err)
	}
	remove("thread:1", "", 500)
	if _, err := d.Exec("DROP TRIGGER refuse"); err != nil {
		t.Fatal(err)
	}
	if rows, err := chat.Messages(t.Context(), d, "thread:1"); err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	remove("thread%3A1", "", 200)
	remove("thread:1", "", 404)
	if rows, err := chat.Messages(t.Context(), d, "thread:1"); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := chat.Messages(t.Context(), d, other); err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	if _, err := chat.GetThread(t.Context(), d, "thread:2"); err != nil {
		t.Fatal(err)
	}
	// Reimport reuses the thread key but cannot restore a Go question.
	if _, err := d.Exec(imported); err != nil {
		t.Fatal(err)
	}
	chatFrames(t, chatPost(s, `{"threadId":"thread:1",`+chatBody[1:]))
	body := fmt.Sprintf(`{"id":%q,"threadId":"thread:1"}`, frames[4]["id"])
	for range 2 {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat/confirm", strings.NewReader(body)))
		if w.Code != 404 {
			t.Fatal(w.Code, w.Body)
		}
	}
	if list, err := memory.List(t.Context(), d); err != nil || len(list.Active) != 0 {
		t.Fatal(list, err)
	}
}

func TestChatRuleDraft(t *testing.T) {
	call := func(name, condition string) string {
		args, _ := json.Marshal(`{"conditions":[` + condition + `]}`)
		return `{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"` + name + `","arguments":` + string(args) + `}}]}`
	}
	refused, draft := call("draft_alert_rule", `{"kind":"volume_ratio"}`), call("draft_alert_rule", `{"kind":"volume_ratio","threshold":1.5}`)
	for _, tc := range []struct {
		name, watchers string
		replies        []string
		card           bool
	}{
		{"watched", "EUR/USD|M5", []string{refused, draft, chatAnswer}, true},
		{"unwatched", "EUR/USD|H1", []string{refused, draft, chatAnswer}, true},
		{"failed turn", "EUR/USD|M5", []string{draft, `{"role":"assistant","refusal":"no"}`}, false},
		{"create call", "EUR/USD|M5", []string{call("create_alert_rule", closeBelow)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := chatServer(t, func(r *http.Request) string {
				if body, _ := io.ReadAll(r.Body); calls == 1 && tc.card && !strings.Contains(string(body), "conditions[0].threshold: required") {
					t.Errorf("the model did not get the field error: %s", body)
				}
				calls++
				return tc.replies[calls-1]
			})
			if _, err := s.st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('EUR/USD','Euro','currencies')`); err != nil {
				t.Fatal(err)
			}
			if _, _, err := settings.Write(t.Context(), s.st.DB, settings.FromAPI, map[string]any{"watchers": tc.watchers}, nil); err != nil {
				t.Fatal(err)
			}
			w := chatPost(s, strings.Replace(chatBody, " x ", "Create it now", 1))
			frames := strings.Split(strings.TrimSpace(w.Body.String()), "\n\n")
			var rules int
			if err := s.st.DB.QueryRow("SELECT count(*) FROM alert_rules").Scan(&rules); err != nil || rules != 0 || calls != len(tc.replies) {
				t.Fatal(rules, calls, err)
			}
			if !tc.card {
				if strings.Contains(w.Body.String(), `"type":"card"`) || !strings.Contains(frames[len(frames)-1], "chat failed") {
					t.Fatal(w.Body)
				}
				return
			}
			if strings.Count(w.Body.String(), `"type":"card"`) != 1 || !strings.Contains(frames[len(frames)-1], `"type":"done"`) {
				t.Fatal(w.Body)
			}
			var event struct {
				ID, Action, Object string
				Old                any
				New                map[string]any
				Watched            *bool
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(frames[len(frames)-2], "data: ")), &event); err != nil {
				t.Fatal(err, w.Body)
			}
			expiry, _ := event.New["expiresAt"].(string)
			if at, err := time.Parse(time.RFC3339, expiry); err != nil || time.Until(at) > 7*24*time.Hour || time.Until(at) < 7*24*time.Hour-time.Minute {
				t.Error(expiry, err)
			}
			delete(event.New, "expiresAt")
			if event.ID == "" || event.Action != "draft_alert_rule" || event.Object != "EUR/USD M5" || event.Old != nil ||
				event.Watched == nil || *event.Watched != (tc.watchers == "EUR/USD|M5") ||
				!reflect.DeepEqual(event.New, map[string]any{"version": 1.0, "instrument": "EUR/USD", "timeframe": "M5", "mode": "once", "cooldownBars": 5.0,
					"conditions": []any{map[string]any{"kind": "volume_ratio", "threshold": 1.5}}}) {
				t.Fatal(w.Body)
			}
			var stored string
			if err := s.st.DB.QueryRow("SELECT group_concat(role || ':' || content || ':' || COALESCE(context, ''), '|' ORDER BY rowid) FROM chat_messages").Scan(&stored); err != nil || stored != `user:Create it now:{"page":"instrument","instrument":"EUR/USD","granularity":"M5"}|assistant:ok:` {
				t.Fatal(stored, err)
			}
		})
	}
}

func TestChatConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name string
		at   time.Duration
		want int
	}{
		{"live", 14*time.Minute + 59*time.Second, 200},
		{"deadline", 15 * time.Minute, 404},
		{"expired", 15*time.Minute + time.Second, 404},
		{"failed insert", time.Minute, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testChatConfirmation(t, tc.at, tc.want)
		})
	}
}

func testChatConfirmation(t *testing.T, at time.Duration, want int) {
	calls := 0
	s := chatServer(t, func(*http.Request) string {
		calls++
		if calls == 1 {
			return propose
		}
		return chatAnswer
	})
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s.proposalNow = func() time.Time { return now }
	frames := chatFrames(t, chatPost(s, chatBody))
	now = now.Add(at)
	if len(frames) != 7 || frames[4]["type"] != "delta" || frames[5]["type"] != "card" ||
		frames[5]["id"] == "" || frames[5]["new"] != "wait" || frames[5]["object"] != "Memory, weight 4" || frames[6]["type"] != "done" {
		t.Fatal(frames)
	}
	confirm := func(body string, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat/confirm", strings.NewReader(body)))
		if w.Code != code {
			t.Fatal(w.Code, w.Body)
		}
	}
	body := fmt.Sprintf(`{"id":%q,"threadId":%q}`, frames[5]["id"], frames[0]["id"])
	r := httptest.NewRequest("POST", "http://localhost/api/v1/chat/confirm", strings.NewReader(body))
	r.Header.Set("Origin", "https://other.invalid")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	original := s
	s = New(s.cfg, s.st, slog.Default())
	confirm(body, 404)
	s = original
	confirm(`{"content":"other",`+body[1:], 400)
	confirm(strings.Replace(body, frames[0]["id"], "other", 1), 404)
	var n int
	if err := s.st.DB.QueryRow("SELECT count(*) FROM standing_rules").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if want == 500 {
		if _, err := s.st.DB.Exec("CREATE TRIGGER fail_save BEFORE INSERT ON standing_rules BEGIN SELECT RAISE(ABORT, 'save failed'); END"); err != nil {
			t.Fatal(err)
		}
	}
	confirm(body, want)
	if want == 500 {
		if _, err := s.st.DB.Exec("DROP TRIGGER fail_save"); err != nil {
			t.Fatal(err)
		}
	}
	if want == 404 {
		confirm(body, 404)
	} else {
		confirm(body, 410)
	}
	if want != 200 {
		if err := s.st.DB.QueryRow("SELECT count(*) FROM standing_rules").Scan(&n); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		return
	}
	var content string
	var weight int
	if err := s.st.DB.QueryRow("SELECT count(*), content, weight FROM standing_rules").Scan(&n, &content, &weight); err != nil || n != 1 || content != "wait" || weight != 4 || calls != 2 {
		t.Fatal(n, calls, err)
	}
}

func TestChatConfirmationDuringFailedFlush(t *testing.T) {
	calls := 0
	s := chatServer(t, func(*http.Request) string {
		calls++
		if calls == 1 {
			return propose
		}
		return chatAnswer
	})
	blocked, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := &chatWriter{ResponseRecorder: httptest.NewRecorder(), failAt: 7, onFailure: func() {
		close(blocked)
		<-release
	}}
	go func() {
		defer close(done)
		s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat", strings.NewReader(chatBody)))
	}()
	defer func() {
		close(release)
		<-done
	}()
	select {
	case <-blocked:
	case <-done:
		t.Fatal("missing final flush")
	}
	frames := chatFrames(t, w.ResponseRecorder)
	body := fmt.Sprintf(`{"id":%q,"threadId":%q}`, frames[5]["id"], frames[0]["id"])
	res := httptest.NewRecorder()
	s.Handler().ServeHTTP(res, httptest.NewRequest("POST", "http://localhost/api/v1/chat/confirm", strings.NewReader(body)))
	var n int
	if err := s.st.DB.QueryRow("SELECT count(*) FROM standing_rules").Scan(&n); err != nil || n != 0 || res.Code != 404 {
		t.Fatal(n, res.Code, err)
	}
}

func TestChatCannotConfirm(t *testing.T) {
	for _, failure := range []string{"confirm_memory", "running", "done", "memory", "final"} {
		calls := 0
		s := chatServer(t, func(*http.Request) string {
			calls++
			if failure == "confirm_memory" {
				return strings.Replace(propose, "save_memory", failure, 1)
			}
			if calls == 1 {
				return propose
			}
			return chatAnswer
		})
		at := map[string]int{"running": 3, "done": 4, "memory": 6, "final": 7}[failure]
		w := &chatWriter{ResponseRecorder: httptest.NewRecorder(), failAt: at}
		s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat", strings.NewReader(chatBody)))
		s.proposals.Range(func(key, value any) bool {
			t.Fatal("abandoned proposal", key)
			return false
		})
		if at >= 6 {
			if calls != 2 || w.flushes != at {
				t.Fatal(w.Body, calls)
			}
			continue
		}
		var n int
		if err := s.st.DB.QueryRow("SELECT count(*) FROM standing_rules").Scan(&n); err != nil || n != 0 ||
			calls != 1 || strings.Contains(w.Body.String(), `"type":"card"`) || at != 0 && w.flushes != at ||
			failure == "confirm_memory" && !strings.Contains(w.Body.String(), "chat failed") {
			t.Fatal(w.Body, n, calls, err)
		}
	}
}

func TestChatConcurrentHistory(t *testing.T) {
	const turns = 14
	var mu sync.Mutex
	histories := make(map[string][]chatMsg)
	s := chatServer(t, func(r *http.Request) string {
		var req struct{ Messages []chatMsg }
		var in struct {
			Question string
			History  []chatMsg
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) < 2 ||
			json.Unmarshal([]byte(req.Messages[1].Content), &in) != nil {
			t.Error("invalid model request")
		}
		mu.Lock()
		histories[in.Question] = in.History
		mu.Unlock()
		// Keep the stored sequence to questions alone.
		return `{"role":"assistant","refusal":"fixture"}`
	})
	ctx, d := t.Context(), s.st.DB
	id, err := chat.CreateThread(ctx, d, "existing", "EUR/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range turns {
		wg.Go(func() {
			<-start
			chatPost(s, `{"threadId":"`+id+`",`+strings.Replace(chatBody[1:], " x ", fmt.Sprint(i), 1))
		})
	}
	close(start)
	wg.Wait()
	rows, err := chat.Messages(ctx, d, id)
	if err != nil || len(rows) != turns || len(histories) != turns {
		t.Fatal(rows, histories, err)
	}
	var prior []chatMsg
	for _, row := range rows {
		if got, ok := histories[row.Content]; !ok || !reflect.DeepEqual(got, prior) {
			t.Fatalf("question %q got %v, want %v", row.Content, got, prior)
		}
		prior = append(prior, chatMsg{row.Role, row.Content})
		prior = prior[max(0, len(prior)-12):]
	}
}

type chatWriter struct {
	*httptest.ResponseRecorder
	failAt, flushes int
	failWrite       bool
	writes          int
	onFailure       func()
}

func (w *chatWriter) Write(data []byte) (int, error) {
	w.writes++
	if w.failWrite && w.writes == w.failAt {
		return 0, errors.New("broken write")
	}
	return w.ResponseRecorder.Write(data)
}

func (w *chatWriter) FlushError() error {
	w.flushes++
	if w.flushes == w.failAt {
		if w.onFailure != nil {
			w.onFailure()
		}
		return errors.New("broken stream")
	}
	w.Flush()
	return nil
}

func TestChatFailures(t *testing.T) {
	for _, failure := range []string{"thread", "turn", "delta", "done", "flush", "provider", "superseded"} {
		t.Run(failure, func(t *testing.T) {
			calls := 0
			var s *Server
			s = chatServer(t, func(*http.Request) string {
				calls++
				switch failure {
				case "provider":
					return `{"role":"assistant","refusal":"private provider message"}`
				case "superseded":
					if _, err := s.st.DB.Exec("DELETE FROM chat_messages"); err != nil {
						t.Fatal(err)
					}
				}
				return chatAnswer
			})
			at := map[string]int{"thread": 1, "turn": 2, "delta": 3, "done": 4, "flush": 3}[failure]
			w := &chatWriter{ResponseRecorder: httptest.NewRecorder(), failAt: at, failWrite: failure != "flush"}
			s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "http://localhost/api/v1/chat", strings.NewReader(chatBody)))
			wantCalls, wantReplies := 1, 0
			if at == 1 || at == 2 {
				wantCalls = 0
			}
			if at == 4 {
				wantReplies = 1
			}
			var n int
			if err := s.st.DB.QueryRow("SELECT count(*) FROM chat_messages WHERE role='assistant'").Scan(&n); err != nil ||
				n != wantReplies || calls != wantCalls || at != 0 && w.writes != at {
				t.Fatal(n, calls, w.flushes, err)
			}
			if at == 0 {
				events := chatFrames(t, w.ResponseRecorder)
				if len(events) != w.flushes || !reflect.DeepEqual(events[len(events)-1], map[string]string{"type": "error", "error": "chat failed"}) || strings.Contains(w.Body.String(), "done") {
					t.Fatal(events)
				}
			}
		})
	}
}

func TestChatDisconnect(t *testing.T) {
	for _, stage := range []string{"model", "tool"} {
		t.Run(stage, func(t *testing.T) {
			started, finished := make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context) {
				close(started)
				select {
				case <-ctx.Done():
				case <-time.After(4 * time.Second):
					t.Error("not canceled")
				}
			}
			models, tools := 0, 0
			s := chatServer(t, func(r *http.Request) string {
				models++
				if stage == "model" {
					block(r.Context())
				}
				return chatTool
			})
			s.cfg.ChatTools.Articles = func(ctx context.Context, _, _ int) (string, error) {
				tools++
				block(ctx)
				return "late", nil
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(finished)
				s.Handler().ServeHTTP(w, r)
			}))
			defer server.Close()
			client := server.Client()
			client.Timeout = 5 * time.Second
			res, err := client.Post(server.URL+"/api/v1/chat", "application/json", strings.NewReader(chatBody))
			if err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(res.Body)
			for _, typ := range []string{"thread", "turn"} {
				line, _ := reader.ReadString('\n')
				blank, _ := reader.ReadString('\n')
				if !strings.Contains(line, `"type":"`+typ+`"`) || blank != "\n" {
					t.Fatal(line)
				}
			}
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("work did not start")
			}
			res.Body.Close()
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Fatal("handler did not stop")
			}
			var n int
			if err := s.st.DB.QueryRow("SELECT count(*) FROM chat_messages WHERE role='assistant'").Scan(&n); err != nil ||
				n != 0 || models != 1 || tools != map[string]int{"model": 0, "tool": 1}[stage] {
				t.Fatal(n, models, tools, err)
			}
		})
	}
}
