package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

type event = testutil.VoiceEvent

var (
	created, played, said, called = testutil.Created, testutil.Played, testutil.Said, testutil.Called
	completed, cancelled          = testutil.Done("completed", testutil.Used(9, 9, 9)), testutil.Done("cancelled", testutil.Used(0, 0, 3))
	speechStarted, speechStopped  = event{"type": runtime.SpeechStarted}, event{"type": runtime.SpeechStopped}
)

func transcript(text string) event { return event{"type": runtime.Transcript, "transcript": text} }

// voiceRig is the voice route between the double of the provider and the console.
type voiceRig struct {
	*voiceRoute
	t        *testing.T
	double   *testutil.VoiceDouble
	tools    *chat.ToolGateway
	console  http.RoundTripper
	speaking sync.WaitGroup // the microphones
	stopAPI  chan struct{}
	log      bytes.Buffer
	stored   map[string]any // the settings
	dials    int            // of the provider
	limited  bool
	noPong   bool
	asked    []chatQuestion
	ran      []string // the actions of the tools
	calls    []runtime.SpendCall
}

// newVoiceRig uses the route of s. Without s, it uses a route of its own that needs no database.
func newVoiceRig(t *testing.T, d *testutil.VoiceDouble, s *Server) *voiceRig {
	r := &voiceRig{t: t, double: d, stopAPI: make(chan struct{})}
	provider, stopProvider := d.Start()
	if s != nil {
		s.cfg.VoiceTransport, r.voiceRoute, r.tools = provider, s.voice, s.cfg.ChatTools
		if _, _, err := settings.Write(t.Context(), s.st.DB, settings.FromAPI, map[string]any{settings.InworldKey: testutil.VoiceKey}, nil); err != nil {
			t.Fatal(err)
		}
	} else {
		r.tools = &chat.ToolGateway{Pages: chat.Pages}
		record := func(_ context.Context, c runtime.SpendCall) error { r.calls = append(r.calls, c); return nil }
		counted := roundTrip(func(req *http.Request) (*http.Response, error) { r.dials++; return provider.RoundTrip(req) })
		r.voiceRoute = &voiceRoute{log: slog.New(slog.NewTextHandler(&r.log, nil)), stop: r.stopAPI, answer: r.answerWithoutDatabase,
			detection: func(context.Context) (runtime.VoiceDetection, error) { return voiceDetection(r.stored), nil },
			prepare: func(context.Context) (runtime.VoiceConfig, error) {
				return runtime.VoiceConfig{Key: testutil.VoiceKey, Transport: counted, Record: record, Detection: voiceDetection(r.stored),
					CapReached: func(context.Context) (bool, error) { return r.limited, nil }}, nil
			}}
	}
	var stopConsole func()
	r.console, stopConsole = testutil.Serve(r.voiceRoute)
	t.Cleanup(func() {
		r.open.Wait()
		r.speaking.Wait()
		stopConsole()
		stopProvider()
	})
	return r
}

// answerWithoutDatabase does the part of answerQuestion that voice needs. Only the deletion of a rule gives a card.
func (r *voiceRig) answerWithoutDatabase(ctx context.Context, q chatQuestion, send func(any) error) (string, error) {
	r.asked = append(r.asked, q)
	tools, reply, card := *r.tools, "", false
	tools.Stopped = q.stopped
	tools.Progress = func(name, state string) error {
		return send(map[string]string{"type": "tool", "name": name, "state": state})
	}
	tools.Run = func(_ context.Context, action string, _ map[string]any) (json.RawMessage, error) {
		r.ran, card = append(r.ran, action), action == "delete_alert_rule"
		return json.RawMessage(`{}`), nil
	}
	for step := range chat.ModelSteps(q.model, &tools, q.system, q.text) {
		for text, err := range step(ctx) {
			if err != nil {
				return "", err
			}
			reply += text
		}
	}
	if card {
		_ = send(map[string]string{"type": "card"})
	}
	return "thread", send(map[string]string{"type": "done", "reply": reply})
}

type voiceConsole struct {
	t    *testing.T
	conn *websocket.Conn
}

func (r *voiceRig) dial(start string) *voiceConsole {
	r.t.Helper()
	conn, _, err := websocket.Dial(r.t.Context(), "ws://localhost/api/v1/voice", &websocket.DialOptions{HTTPClient: &http.Client{Transport: r.console},
		OnPingReceived: func(context.Context, []byte) bool { return !r.noPong }})
	if err != nil {
		r.t.Fatal(err)
	}
	conn.SetReadLimit(-1)
	c := &voiceConsole{r.t, conn}
	if start != "" {
		c.send(start)
	}
	return c
}

const voiceStart = `{"type":"start","sampleRate":16000,"page":"desk","tz":"Europe/Berlin"}`

func (c *voiceConsole) send(message string) {
	if err := c.conn.Write(c.t.Context(), websocket.MessageText, []byte(message)); err != nil {
		c.t.Error(err)
	}
}

// microphone sends one second of sound in each second until the connection ends.
func (c *voiceConsole) microphone() {
	for c.conn.Write(c.t.Context(), websocket.MessageBinary, make([]byte, 32_000)) == nil {
		time.Sleep(time.Second)
	}
}

// until returns the messages up to the first event of the type kind. A sound has the type "sound".
func (c *voiceConsole) until(kind string) (got []event) {
	c.t.Helper()
	for {
		format, data, err := c.conn.Read(c.t.Context())
		if err != nil {
			c.t.Fatalf("no %s after %v: %v", kind, got, err)
		}
		e := event{"type": "sound", "sound": string(data)}
		if format == websocket.MessageText {
			e = nil
			if err := json.Unmarshal(data, &e); err != nil {
				c.t.Fatal(err)
			}
		}
		if got = append(got, e); e["type"] == kind {
			return got
		}
	}
}

func (c *voiceConsole) reply() any {
	c.t.Helper()
	got := c.until("done")
	return got[len(got)-1]["reply"]
}

func (c *voiceConsole) reason() any {
	c.t.Helper()
	got := c.until("error")
	c.conn.CloseNow()
	return got[len(got)-1]["error"]
}

func (r *voiceRig) speak(text string) {
	for _, e := range []event{speechStarted, speechStopped, transcript(text)} {
		r.double.Out <- e
	}
}

func TestLanguageOf(t *testing.T) {
	for text, want := range map[string][2]voiceLanguage{ // after an English and after a German answer
		"Wie steht WTI gerade, und wie weit ist es bis zweiundachtzig Dollar?": {german, german},
		"Und was machen Gold, Silber und der Nasdaq hundert?":                  {german, german},
		"Öffne bitte das Portfolio.":                                           {german, german},
		"Schalte den Bot für den Nasdaq hundert aus.":                          {german, german},
		"Ja, bestätige das.":                                                   {german, german},
		"How far is the euro from one point one zero?":                         {english, english},
		"Open the alerts page, please.":                                        {english, english},
		"Stop. What is the price of gold?":                                     {english, english},
		"Why did gold fall?":                                                   {english, english},
		"Did gold fall?":                                                       {english, english},
		"Warum steigt Gold?":                                                   {german, german},
		"Was gold higher yesterday?":                                           {english, german},
		"WTI?":                                                                 {english, german},
		"Stop":                                                                 {english, german},
	} {
		if got := [2]voiceLanguage{languageOf(text, english), languageOf(text, german)}; got != want {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
}

func TestVoiceConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{
			{created, called("1", "price_distance", `{"from":1,"to":2}`), completed},
			{created, played("marked sound"), said("Es ist 1."), completed},
			{created, said("WTI steigt."), completed},
			{created, said("Here."), completed},
		}}, nil)
		c := r.dial(voiceStart)
		c.until("ready")
		if err := c.conn.Write(t.Context(), websocket.MessageBinary, []byte("marked speech.")); err != nil {
			t.Fatal(err)
		}
		r.double.Out <- speechStarted
		r.double.Out <- speechStopped
		synctest.Wait()
		time.Sleep(700 * time.Millisecond)
		r.double.Out <- transcript("Wie weit ist es, marked?")
		if got, want := c.until("done"), []event{{"type": "speech"}, {"type": "question", "text": "Wie weit ist es, marked?", "page": "desk", "id": "", "speechInterrupts": true},
			{"type": "tool", "name": "price_distance", "state": "running"}, {"type": "tool", "name": "price_distance", "state": "done"},
			{"type": "sound", "sound": "marked sound"}, {"type": "done", "reply": "Es ist 1."}}; !reflect.DeepEqual(got, want) {
			t.Errorf("messages %v, want %v", got, want)
		}
		c.send(`{"type":"page","page":"portfolio","tz":"Europe/London"}`)
		synctest.Wait()
		r.speak("WTI?")
		c.reply()
		r.speak(" ")                  // a noise is no question
		r.double.Out <- speechStarted // the provider sends no end of this speech and no transcript
		r.speak("Open the alerts page, please.")
		c.reply()
		for _, e := range []event{speechStarted, speechStopped, speechStarted, transcript("Gold?")} { // the operator speaks again before the transcript
			r.double.Out <- e
		}
		if reply := c.reply(); reply != "(interrupted)" {
			t.Errorf("reply %q while the operator speaks", reply)
		}
		c.conn.CloseNow()
		r.open.Wait()

		var asked, spoken []string
		for _, q := range r.asked {
			thread := "none"
			if q.ThreadID != nil {
				thread = *q.ThreadID
			}
			asked = append(asked, q.text+" "+q.Page+" "+q.TZ+" "+thread)
			if !strings.Contains(q.system, allSources) {
				t.Errorf("the system text is %q", q.system)
			}
		}
		if want := []string{"Wie weit ist es, marked? desk Europe/Berlin none", "WTI? portfolio Europe/London thread", "Open the alerts page, please. portfolio Europe/London thread", "Gold? portfolio Europe/London thread"}; !slices.Equal(asked, want) {
			t.Errorf("questions %q", asked)
		}
		for _, m := range r.double.Messages() {
			if item, ok := m["item"].(event); ok && item["role"] == "system" {
				spoken = append(spoken, item["content"].([]any)[0].(event)["text"].(string))
			} else if response, ok := m["response"].(event); ok {
				spoken = append(spoken, response["voice"].(string))
			}
		}
		const de, en = "Answer this question in German only, and say it once.", "Answer this question in English only, and say it once."
		if want := []string{de, "Johanna", de, "Johanna", de, "Johanna", en, "Dennis"}; !slices.Equal(spoken, want) {
			t.Errorf("languages and voices %q", spoken)
		}
		if i := slices.IndexFunc(r.double.Messages(), func(m event) bool { return m["type"] == "input_audio_buffer.append" }); i < 0 || r.double.Messages()[i]["audio"] != "bWFya2VkIHNwZWVjaC4=" {
			t.Error("the provider did not get the sound of the microphone")
		}
		log := r.log.String()
		if strings.Count(log, "firstSoundMs=700") != 1 {
			t.Errorf("no time of the first sound: %s", log)
		}
		for _, private := range []string{"marked", "bWFya2Vk", testutil.VoiceKey, "WTI", "steigt"} {
			if strings.Contains(log, private) {
				t.Errorf("the log holds %q: %s", private, log)
			}
		}
	})
}

func TestVoiceQuestionKeepsItsPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, called("1", "fxempire_articles", `{}`), completed}, {created, said("Here."), completed}}}, nil)
		tool := make(chan struct{})
		r.tools.Articles = func(context.Context, int, int) (string, error) { <-tool; return "", nil }
		c := r.dial(strings.Replace(voiceStart, `"desk"`, `"strategies","id":"Trend A"`, 1))
		c.until("ready")
		r.speak("WTI?")
		c.until("tool")
		r.speak("Rewrite the text.") // it waits for the end of the tool
		synctest.Wait()
		c.send(`{"type":"page","page":"strategies","id":"Trend B","tz":"UTC"}`)
		synctest.Wait()
		close(tool)
		got := c.until("question")
		if want := (event{"type": "question", "text": "Rewrite the text.", "page": "strategies", "id": "Trend A", "speechInterrupts": true}); !reflect.DeepEqual(got[len(got)-1], want) {
			t.Errorf("event %v, want %v", got[len(got)-1], want)
		}
		c.reply()
		c.conn.CloseNow()
		r.open.Wait()
		if q := r.asked[1]; q.Page != "strategies" || q.ID != "Trend A" {
			t.Errorf("asked with %q %q", q.Page, q.ID)
		}
	})
}

func TestVoiceInterruptionLetsTheRunningReadsFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, said("I look."), called("1", "fxempire_articles", `{}`),
			called("2", "live_rates", `{"market":"indices","slugs":"dax"}`), called("3", "run_action", `{"action":"switch_alert_rule","rule":1,"on":false}`),
			called("4", "truthsocial_posts", `{}`), completed}}}, nil)
		tool := make(chan struct{})
		var finished atomic.Int32
		read := func(ctx context.Context) error {
			<-tool
			if ctx.Err() == nil {
				finished.Add(1)
			}
			return ctx.Err()
		}
		r.tools.Articles = func(ctx context.Context, _, _ int) (string, error) { return "", read(ctx) }
		r.tools.Rates = func(ctx context.Context, _ string) ([]byte, error) { return []byte("{}"), read(ctx) }
		r.tools.Archive = func(context.Context) ([]byte, error) { t.Error("a later read ran"); return nil, nil }
		c := r.dial(voiceStart)
		c.until("ready")
		r.speak("WTI?")
		c.until("tool")
		synctest.Wait()
		r.double.Out <- speechStarted
		synctest.Wait()
		close(tool)
		var ended []any
		for _, e := range c.until("done") {
			if e["state"] == "done" {
				ended = append(ended, e["name"])
			} else if e["type"] == "done" && e["reply"] != "I look. (interrupted)" {
				t.Errorf("reply %q", e["reply"])
			}
		}
		if finished.Load() != 2 || len(ended) != 2 || slices.Contains(ended, any("run_action")) || len(r.ran) != 0 {
			t.Errorf("%d reads finished, marks ended %v, actions %q", finished.Load(), ended, r.ran)
		}
		c.conn.CloseNow()
	})
}

func TestVoiceWaitsForAChart(t *testing.T) {
	const loads, chart = `{"type":"page","page":"instrument","tz":"UTC","loading":true}`, `{"type":"page","page":"instrument","instrument":"EUR/USD","granularity":"M5","tz":"UTC"}`
	type step struct {
		after time.Duration // of the question
		send  string        // by the console; empty is speech
	}
	for name, tc := range map[string]struct {
		start string // the message before the question, or the start itself
		steps []step
		page  string // of the answer
		took  time.Duration
		reply string
	}{
		"the chart arrives":                {start: loads, steps: []step{{2 * time.Second, chart}}, page: "instrument EUR/USD", took: 2 * time.Second, reply: "Here."},
		"the chart of the start arrives":   {start: strings.Replace(loads, `"page",`, `"start","sampleRate":16000,`, 1), steps: []step{{2 * time.Second, chart}}, page: "instrument EUR/USD", took: 2 * time.Second, reply: "Here."},
		"no chart":                         {start: loads, page: "instrument ", took: 5 * time.Second, reply: "Here."},
		"a second page loads":              {start: loads, steps: []step{{3 * time.Second, loads}}, page: "instrument ", took: 5 * time.Second, reply: "Here."},
		"a page without a chart":           {start: loads, steps: []step{{time.Second, `{"type":"page","page":"desk","tz":"UTC"}`}}, page: "desk ", took: time.Second, reply: "Here."},
		"Stop":                             {start: loads, steps: []step{{time.Second, `{"type":"stop"}`}}, page: "instrument ", took: time.Second, reply: "(interrupted)"},
		"speech":                           {start: loads, steps: []step{{time.Second, ""}}, page: "instrument ", took: time.Second, reply: "(interrupted)"},
		"the chart came before the speech": {start: chart, page: "instrument EUR/USD", reply: "Here."},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, said("Here."), completed}}}, nil)
				first := tc.start
				if !strings.Contains(first, `"start"`) {
					first = voiceStart
				}
				c := r.dial(first)
				c.until("ready")
				if first != tc.start {
					c.send(tc.start)
				}
				r.speaking.Go(c.microphone)
				time.Sleep(17 * time.Second) // so that the wait passes the 20 seconds without speech
				r.speak("WTI?")
				synctest.Wait()
				asked := time.Now()
				for _, s := range tc.steps {
					time.AfterFunc(s.after, func() {
						if s.send == "" {
							r.double.Out <- speechStarted
						} else {
							c.send(s.send)
						}
					})
				}
				reply := c.reply()
				if took := time.Since(asked); took != tc.took || reply != tc.reply {
					t.Errorf("reply %q after %v, want %q after %v", reply, took, tc.reply, tc.took)
				}
				if q := r.asked[0]; q.Page+" "+q.Instrument != tc.page {
					t.Errorf("asked with %q, want %q", q.Page+" "+q.Instrument, tc.page)
				}
				c.conn.CloseNow()
			})
		})
	}
}

// One other character rejects the whole request at the provider.
func TestVoiceWordsHaveOnlyAllowedCharacters(t *testing.T) {
	for _, word := range voiceWords {
		if !regexp.MustCompile(`^[\pL\pN .,'():!?;-]+$`).MatchString(word) {
			t.Errorf("the provider refuses %q", word)
		}
	}
}

func TestVoiceLogsTheCodesOfTheProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{}, nil)
		c := r.dial(voiceStart)
		c.until("ready")
		r.double.Out <- event{"type": "error", "error": event{"code": "stt_invalid_argument", "message": "refused " + testutil.VoiceKey}}
		r.double.Out <- event{"type": "close"}
		if got := c.reason(); got != string(runtime.ErrVoiceAnswer) {
			t.Errorf("reason %q", got)
		}
		r.open.Wait()
		log := r.log.String()
		if strings.Count(log, `msg="voice provider error" code=stt_invalid_argument`) != 1 || strings.Count(log, `msg="voice provider closed" code=1011`) != 1 ||
			strings.Contains(log, "refused") || strings.Contains(log, testutil.VoiceKey) {
			t.Errorf("log %s", log)
		}
	})
}

// Each case ends the session. The end of the bubble proves that both connections are closed and no goroutine stays.
func TestVoiceLimits(t *testing.T) {
	ready := func(c *voiceConsole) {
		c.send(voiceStart)
		c.until("ready")
	}
	sends := func(message string) func(*voiceRig, *voiceConsole) {
		return func(_ *voiceRig, c *voiceConsole) {
			ready(c)
			c.send(message)
		}
	}
	starts := func(message string) func(*voiceRig, *voiceConsole) {
		return func(_ *voiceRig, c *voiceConsole) { c.send(message) }
	}
	speaks := func(texts ...string) func(*voiceRig, *voiceConsole) {
		return func(r *voiceRig, c *voiceConsole) {
			ready(c)
			r.speaking.Go(c.microphone)
			for _, text := range texts {
				r.speak(text)
			}
		}
	}
	// blocks asks a question after which the provider reads nothing, so the piece of sound that follows waits for it.
	blocks := func(then func(*voiceRig, *voiceConsole)) func(*voiceRig, *voiceConsole) {
		return func(r *voiceRig, c *voiceConsole) {
			ready(c)
			r.speak("WTI?")
			synctest.Wait()
			if err := c.conn.Write(c.t.Context(), websocket.MessageBinary, make([]byte, 2)); err != nil {
				c.t.Error(err)
			}
			synctest.Wait()
			then(r, c)
		}
	}
	deaf := [][]event{{created, {"type": "stop reading"}}}
	for name, tc := range map[string]struct {
		run     func(*voiceRig, *voiceConsole)
		answers [][]event
		want    runtime.VoiceError
		after   time.Duration
		silent  bool // the console does not read, so only the log has the reason
		creates int
		cause   string // in the log only
	}{
		"no first message": {run: func(*voiceRig, *voiceConsole) {}, want: errVoiceMessage, after: 10 * time.Second},
		"no start":         {run: starts(`{"type":"stop"}`), want: errVoiceMessage},
		"low rate":         {run: starts(strings.Replace(voiceStart, "16000", "7999", 1)), want: errVoiceRate},
		"high rate":        {run: starts(strings.Replace(voiceStart, "16000", "48001", 1)), want: errVoiceRate},
		"wrong page":       {run: starts(strings.Replace(voiceStart, "desk", "nowhere", 1)), want: errVoicePlace},
		"wrong zone":       {run: starts(strings.Replace(voiceStart, "Berlin", "Nowhere", 1)), want: errVoicePlace},
		"later wrong page": {run: sends(`{"type":"page","page":"run","id":"x","tz":"UTC"}`), want: errVoicePlace},
		"later wrong zone": {run: sends(`{"type":"page","page":"desk"}`), want: errVoicePlace},
		"unknown message":  {run: sends(`{"type":"other"}`), want: errVoiceMessage},
		"unknown field":    {run: sends(`{"type":"stop","other":1}`), want: errVoiceMessage},
		"trailing brace":   {run: sends(`{"type":"stop"}}`), want: errVoiceMessage},
		"trailing bracket": {run: sends(`{"type":"stop"}]`), want: errVoiceMessage},
		"second object":    {run: sends(`{"type":"stop"}{}`), want: errVoiceMessage},
		"large message":    {run: sends(strings.Repeat(" ", 64<<10) + "{"), want: errVoiceMessage},
		"too much sound": {run: func(_ *voiceRig, c *voiceConsole) {
			ready(c)
			for range 3 {
				_ = c.conn.Write(c.t.Context(), websocket.MessageBinary, make([]byte, 64_000))
			}
		}, want: errVoiceAhead},
		"no sound": {run: func(_ *voiceRig, c *voiceConsole) { ready(c) }, want: errVoiceNoSound, after: 10 * time.Second},
		"no sound after a pause of 40 seconds": {run: func(_ *voiceRig, c *voiceConsole) {
			ready(c)
			c.send(`{"type":"pause"}`)
			time.AfterFunc(40*time.Second, func() { c.send(`{"type":"resume"}`) })
		}, want: errVoiceNoSound, after: 50 * time.Second},
		"no speech": {run: speaks(), want: errVoiceQuiet, after: 20 * time.Second},
		"no transcript of the speech": {run: func(r *voiceRig, c *voiceConsole) {
			speaks()(r, c)
			r.double.Out <- speechStarted
			r.double.Out <- speechStopped
		}, want: errVoiceQuiet, after: 20 * time.Second},
		"no speech after 30 seconds of an answer with a gap": {run: func(r *voiceRig, c *voiceConsole) {
			speaks("WTI?")(r, c)
			time.AfterFunc(8*time.Second, func() { // the first 5 seconds of sound are over, and 22 seconds follow
				for _, e := range []event{played(strings.Repeat("s", 528_000)), played(strings.Repeat("s", 528_000)), said("Long."), completed} {
					r.double.Out <- e
				}
			})
		}, answers: [][]event{{created, played(strings.Repeat("s", 240_000))}}, want: errVoiceQuiet, after: 50 * time.Second, creates: 1},
		"no speech after two long answers that speech cannot interrupt": {run: func(r *voiceRig, c *voiceConsole) {
			r.stored = map[string]any{settings.VoiceInterrupt: false}
			speaks("WTI?", "Gold?")(r, c)
			time.AfterFunc(5*time.Second, func() { r.speak(" ") }) // while the first of two times 11 seconds of sound plays
		}, answers: slices.Repeat([][]event{{created, played(strings.Repeat("s", 528_000)), said("Long."), completed}}, 2), want: errVoiceQuiet, after: 42 * time.Second, creates: 2},
		"10 minutes without an end of the speech": {run: func(r *voiceRig, c *voiceConsole) {
			speaks()(r, c)
			r.double.Out <- speechStarted
		}, want: errVoiceLength, after: 10 * time.Minute},
		"no answer to a ping": {run: func(r *voiceRig, c *voiceConsole) {
			ready(c)
			c.send(`{"type":"pause"}`)
			r.noPong = true
		}, want: errVoiceLost, after: 30 * time.Second},
		"slow console": {run: speaks("WTI?"), answers: [][]event{slices.Repeat([]event{created, played("s")}, 1100)}, want: errVoiceSlow, after: voiceGoodbye, silent: true, creates: 1},
		"another start": {run: func(r *voiceRig, c *voiceConsole) {
			ready(c)
			go func() {
				newer := r.dial(voiceStart)
				newer.until("ready")
				newer.conn.CloseNow()
			}()
		}, want: errVoiceReplaced},
		"lost provider":                 {run: speaks("WTI?"), answers: [][]event{{created, {"type": "hang up"}}}, want: runtime.ErrVoiceAnswer, creates: 1},
		"provider that reads nothing":   {run: blocks(func(*voiceRig, *voiceConsole) {}), answers: deaf, want: runtime.ErrVoiceAnswer, after: 10 * time.Second, creates: 1},
		"console closes while it waits": {run: blocks(func(_ *voiceRig, c *voiceConsole) { c.conn.CloseNow() }), answers: deaf, want: errVoiceLost, silent: true, creates: 1},
		"stop of the api while it waits": {run: blocks(func(r *voiceRig, _ *voiceConsole) { close(r.stopAPI) }), answers: deaf,
			want: errVoiceStopped, creates: 1},
		"much speech while it waits": {run: blocks(func(r *voiceRig, _ *voiceConsole) {
			for range 40 {
				r.double.Out <- speechStarted
			}
		}), answers: deaf, want: errVoiceFailed, creates: 1},
		"10 minutes while an interruption waits": {run: func(r *voiceRig, c *voiceConsole) {
			ready(c)
			c.send(`{"type":"pause"}`)
			time.AfterFunc(voiceLength-3*time.Second, func() { r.speak("WTI?") })
			time.AfterFunc(voiceLength-2*time.Second, func() { r.double.Out <- speechStarted })
		}, answers: deaf, want: errVoiceLength, after: 10 * time.Minute, creates: 1},
		"long question": {run: speaks(strings.Repeat("x", 4001)), want: errVoiceQuestion},
		"too many questions": {run: func(r *voiceRig, c *voiceConsole) {
			speaks("WTI?")(r, c)
			synctest.Wait()
			for range voiceMaxTurns {
				r.speak("Gold?")
			}
		}, answers: [][]event{{created}}, want: errVoiceQuestion, creates: 1},
		"limit before an answer": {run: func(r *voiceRig, c *voiceConsole) {
			r.limited = true
			speaks("WTI?", "Gold?")(r, c)
		}, want: runtime.ErrVoiceLimit},
		"answer without a start": {run: speaks("WTI?"), answers: [][]event{nil}, want: runtime.ErrVoiceAnswer, after: 10 * time.Second, creates: 1},
		"interrupted answer without a start": {run: func(r *voiceRig, c *voiceConsole) {
			speaks("WTI?")(r, c)
			time.Sleep(time.Second)
			r.speak("Gold?")
		}, answers: [][]event{nil, {created, said("Late."), completed}}, want: runtime.ErrVoiceAnswer, after: 10 * time.Second, creates: 1},
		"deleted conversation": {run: func(r *voiceRig, c *voiceConsole) {
			r.answer = func(context.Context, chatQuestion, func(any) error) (string, error) { return "", errUnknownThread }
			speaks("WTI?")(r, c)
		}, want: errVoiceThread},
		"question that cannot be stored": {run: func(r *voiceRig, c *voiceConsole) {
			r.answer = func(context.Context, chatQuestion, func(any) error) (string, error) {
				return "", errors.New("marked cause")
			}
			speaks("WTI?")(r, c)
		}, want: errVoiceFailed, cause: "marked cause"},
		"settings that cannot be read before an answer": {run: func(r *voiceRig, c *voiceConsole) {
			r.detection = func(context.Context) (runtime.VoiceDetection, error) {
				return runtime.VoiceDetection{}, errors.New("marked cause")
			}
			speaks("WTI?")(r, c)
		}, want: errVoiceFailed, cause: "marked cause"},
		"failed tool call": {run: speaks("WTI?"), answers: [][]event{{created, called("1", "unknown", `{}`), completed}}, want: errVoiceFailed, creates: 1, cause: "invalid chat tool call"},
		"stop of the api": {run: func(r *voiceRig, c *voiceConsole) {
			speaks("WTI?")(r, c)
			c.until("question")
			synctest.Wait()
			close(r.stopAPI)
		}, answers: [][]event{{created, said("Oil")}}, want: errVoiceStopped, creates: 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newVoiceRig(t, &testutil.VoiceDouble{Answers: tc.answers}, nil)
				c := r.dial("")
				start := time.Now()
				tc.run(r, c)
				if !tc.silent {
					if got := c.reason(); got != string(tc.want) {
						t.Errorf("reason %q, want %q", got, tc.want)
					}
				}
				took := time.Since(start)
				r.open.Wait()
				if tc.silent {
					took = time.Since(start)
					c.conn.CloseNow()
				}
				if took != tc.after {
					t.Errorf("the end came after %v, want %v", took, tc.after)
				}
				if !strings.Contains(r.log.String(), fmt.Sprintf("reason=%q", string(tc.want))) {
					t.Errorf("log %s", &r.log)
				}
				if failed := strings.Contains(r.log.String(), "voice answer failed"); failed != (tc.cause != "") || !strings.Contains(r.log.String(), tc.cause) {
					t.Errorf("want the cause %q in the log %s", tc.cause, &r.log)
				}
				if got := r.double.Count("response.create"); got != tc.creates {
					t.Errorf("%d responses, want %d", got, tc.creates)
				}
				if tc.want == errVoiceStopped && (len(r.calls) != 2 || !r.calls[0].Estimated) {
					t.Errorf("rows of the open response: %+v", r.calls)
				}
				time.Sleep(time.Minute) // a double that reads nothing ends
			})
		})
	}
}

// tunings lists for each session message the part that sets the detection of speech: providerData.stt, or nil without it.
func (r *voiceRig) tunings() (got []any) {
	for _, m := range r.double.Messages() {
		if m["type"] == "session.update" {
			got = append(got, testutil.Tuning(m))
		}
	}
	return got
}

// interruptResponses lists the field interrupt_response of each session message.
func (r *voiceRig) interruptResponses() (got []any) {
	for _, m := range r.double.Messages() {
		if session, ok := m["session"].(event); ok {
			got = append(got, session["audio"].(event)["input"].(event)["turn_detection"].(event)["interrupt_response"])
		}
	}
	return got
}

func TestVoiceDetectionOfTheStoredSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		stored                      map[string]any
		threshold, silence, longest float64
		interrupts                  bool
	}{
		"nothing stored":       {nil, 0.75, 192, 800, true},
		"shortest silence":     {map[string]any{settings.VoiceSilence: 96.0}, 0.75, 96, 800, true},
		"silence of 800 ms":    {map[string]any{settings.VoiceSilence: 800.0}, 0.75, 800, 800, true},
		"longest silence":      {map[string]any{settings.VoiceSilence: 2880.0}, 0.75, 2880, 2880, true},
		"lowest sensitivity":   {map[string]any{settings.VoiceSensitivity: 10.0}, 0.9, 192, 800, true},
		"highest sensitivity":  {map[string]any{settings.VoiceSensitivity: 90.0}, 0.1, 192, 800, true},
		"no interruption":      {map[string]any{settings.VoiceInterrupt: false}, 0.75, 192, 800, false},
		"interruption, stored": {map[string]any{settings.VoiceInterrupt: true}, 0.75, 192, 800, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newVoiceRig(t, &testutil.VoiceDouble{}, nil)
				r.stored = tc.stored
				c := r.dial(voiceStart)
				c.until("ready")
				c.conn.CloseNow()
				want := event{"vad_threshold": tc.threshold, "min_end_of_turn_silence": tc.silence, "max_turn_silence": tc.longest}
				if got := r.tunings(); !reflect.DeepEqual(got, []any{want}) || !slices.Equal(r.interruptResponses(), []any{tc.interrupts}) {
					t.Errorf("values %v, want %v; interrupt_response %v, want %v", got, want, r.interruptResponses(), tc.interrupts)
				}
				turn := r.double.Messages()[0]["session"].(event)["audio"].(event)["input"].(event)["turn_detection"].(event)
				if turn["eagerness"] != "high" {
					t.Errorf("turn detection %v", turn)
				}
			})
		})
	}
}

// The values restart the recognition of speech, so a session message holds them only at the start and after a change.
func TestVoiceSendsAChangedDetectionBeforeTheNextAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: slices.Repeat([][]event{{created, said("Yes."), completed}}, 5)}, nil)
		c := r.dial(voiceStart)
		c.until("ready")
		ask := func(interrupts bool) {
			t.Helper()
			r.speak("WTI?")
			got := c.until("question")
			if e := got[len(got)-1]; e["speechInterrupts"] != interrupts {
				t.Errorf("event %v", e)
			}
			if reply := c.reply(); reply != "Yes." {
				t.Errorf("reply %q", reply)
			}
		}
		ask(true)
		ask(true)
		r.stored = map[string]any{settings.VoiceSensitivity: 40.0}
		ask(true)
		ask(true) // the message without the values differs from no other, so none is sent
		r.stored = map[string]any{settings.VoiceSensitivity: 40.0, settings.VoiceInterrupt: false}
		ask(false)
		c.conn.CloseNow()
		r.open.Wait()
		values := func(threshold float64) event {
			return event{"vad_threshold": threshold, "min_end_of_turn_silence": 192.0, "max_turn_silence": 800.0}
		}
		if got, want := r.tunings(), []any{values(0.75), nil, values(0.6), nil}; !reflect.DeepEqual(got, want) {
			t.Errorf("values %v, want %v", got, want)
		}
		if got, want := r.interruptResponses(), []any{true, true, true, false}; !slices.Equal(got, want) {
			t.Errorf("interrupt_response %v, want %v", got, want)
		}
		if r.dials != 1 {
			t.Errorf("%d connections", r.dials)
		}
	})
}

func TestVoiceStartsWithoutARefusedDetection(t *testing.T) {
	for _, refusal := range []string{"error", "close", "hang up"} {
		t.Run(refusal, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newVoiceRig(t, &testutil.VoiceDouble{Tuned: refusal, Answers: slices.Repeat([][]event{{created, said("Yes."), completed}}, 2)}, nil)
				c := r.dial(voiceStart)
				if got, want := c.until("ready"), []event{{"type": "notice", "text": "The voice provider refused the sensitivity and the silence from Settings. Voice goes on without them."}, {"type": "ready"}}; !reflect.DeepEqual(got, want) {
					t.Errorf("messages %v, want %v", got, want)
				}
				for _, sensitivity := range []float64{25, 40} { // also a changed value is not sent
					r.stored = map[string]any{settings.VoiceSensitivity: sensitivity}
					r.speak("WTI?")
					if reply := c.reply(); reply != "Yes." {
						t.Errorf("reply %q", reply)
					}
				}
				c.conn.CloseNow()
				r.open.Wait()
				if got := r.tunings(); len(got) != 3 || got[0] == nil || got[1] != nil || got[2] != nil || r.dials != 2 {
					t.Errorf("values %v on %d connections", got, r.dials)
				}
			})
		})
	}
}

func TestVoiceStartFails(t *testing.T) {
	for name, tc := range map[string]struct {
		double *testutil.VoiceDouble
		dials  int
		after  time.Duration
	}{
		"the second try is refused too": {&testutil.VoiceDouble{Opening: "error"}, 2, 0},
		"the second try is closed too":  {&testutil.VoiceDouble{Opening: "close"}, 2, 0},
		"failed login":                  {&testutil.VoiceDouble{Status: http.StatusUnauthorized}, 1, 0},
		"no reply to the session":       {&testutil.VoiceDouble{Opening: "ping"}, 1, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newVoiceRig(t, tc.double, nil)
				start := time.Now()
				got := r.dial(voiceStart).until("error")
				if want := []event{{"type": "error", "error": string(runtime.ErrVoiceConnect)}}; !reflect.DeepEqual(got, want) || r.dials != tc.dials || time.Since(start) != tc.after {
					t.Errorf("messages %v on %d connections after %v", got, r.dials, time.Since(start))
				}
			})
		})
	}
}

func TestVoiceThatSpeechCannotInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, played("one")}, {created, said("Second."), completed}}}, nil)
		r.stored = map[string]any{settings.VoiceInterrupt: false}
		c := r.dial(voiceStart)
		c.until("ready")
		// the second speech begins before the question of the first one
		for _, e := range []event{speechStarted, speechStopped, speechStarted, transcript("One?")} {
			r.double.Out <- e
		}
		got := c.until("sound")
		for _, e := range []event{speechStopped, transcript("Two?"), speechStarted, speechStopped, transcript(" ")} {
			r.double.Out <- e
		}
		synctest.Wait()
		for _, e := range []event{played("more"), said("The first answer."), completed} {
			r.double.Out <- e
		}
		got = append(append(got, c.until("done")...), c.until("done")...)
		question := func(text string) event {
			return event{"type": "question", "text": text, "page": "desk", "id": "", "speechInterrupts": false}
		}
		if want := []event{question("One?"), {"type": "sound", "sound": "one"}, {"type": "sound", "sound": "more"}, {"type": "done", "reply": "The first answer."},
			question("Two?"), {"type": "done", "reply": "Second."}}; !reflect.DeepEqual(got, want) {
			t.Errorf("messages %v, want %v", got, want)
		}
		if n := r.double.Count("response.cancel"); n != 0 || len(r.asked) != 2 || slices.Contains(r.interruptResponses(), any(true)) {
			t.Errorf("%d cancels, %d questions, interrupt_response %v", n, len(r.asked), r.interruptResponses())
		}
		c.conn.CloseNow()
	})
}

// With the switch off, the event of a question that "Stop" ended while it waited says so.
func TestVoiceStopMarksAQuestionThatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, played("one")}}, Cancel: []event{cancelled}}, nil)
		r.stored = map[string]any{settings.VoiceInterrupt: false}
		c := r.dial(voiceStart)
		c.until("ready")
		r.speak("One?")
		got := c.until("sound")
		r.speak("Two?")
		synctest.Wait()
		c.send(`{"type":"stop"}`)
		got = append(append(got, c.until("done")...), c.until("done")...)
		first := event{"type": "question", "text": "One?", "page": "desk", "id": "", "speechInterrupts": false}
		second := event{"type": "question", "text": "Two?", "page": "desk", "id": "", "speechInterrupts": false, "stopped": true}
		interrupted := event{"type": "done", "reply": "(interrupted)"}
		if want := []event{first, {"type": "sound", "sound": "one"}, interrupted, second, interrupted}; !reflect.DeepEqual(got, want) {
			t.Errorf("messages %v, want %v", got, want)
		}
		c.conn.CloseNow()
	})
}

// With the switch off, a question that waits during a tool gets its own answer, and its sound leaves the present one.
func TestVoiceQuestionWaitsForAnAnswerWithATool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, played("one")}, {created, said("First."), completed}, {created, said("Second."), completed}}}, nil)
		r.stored = map[string]any{settings.VoiceInterrupt: false}
		c := r.dial(voiceStart)
		c.until("ready")
		r.speak("One?")
		got := c.until("sound")
		sound := event{"type": "conversation.item.added", "item": event{"id": "waiting sound", "content": []any{event{"type": "input_audio"}}}}
		for _, e := range []event{speechStarted, speechStopped, sound, transcript("Two?"), called("call-1", "price_distance", `{"from":1,"to":2}`), completed} {
			r.double.Out <- e
		}
		got = append(append(got, c.until("done")...), c.until("done")...)
		var texts []any
		for _, e := range got {
			switch e["type"] {
			case "question":
				texts = append(texts, e["text"])
			case "done":
				texts = append(texts, e["reply"])
			}
		}
		if want := []any{"One?", "First.", "Two?", "Second."}; !slices.Equal(texts, want) {
			t.Errorf("questions and answers %v, want %v", texts, want)
		}
		responses, deleted := 0, []int(nil) // the responses before each deletion of the sound
		for _, m := range r.double.Messages() {
			if m["type"] == "response.create" {
				responses++
			} else if m["item_id"] == "waiting sound" {
				deleted = append(deleted, responses)
			}
		}
		if n := r.double.Count("response.cancel"); n != 0 || responses != 3 || !slices.Equal(deleted, []int{1}) {
			t.Errorf("%d cancels, %d responses, sound deleted after %v responses", n, responses, deleted)
		}
		c.conn.CloseNow()
	})
}

// Speech that goes on when a question arrives follows the switch of the answer to this question.
func TestVoiceSwitchChangesBetweenTwoQuestions(t *testing.T) {
	for _, interrupts := range []bool{true, false} { // the new value
		for _, loading := range []bool{false, true} { // the speech ends while the question waits for its chart
			t.Run(fmt.Sprintf("interrupts %v, loading %v", interrupts, loading), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, said("First."), completed}, {created, said("Second."), completed}}}, nil)
					r.stored = map[string]any{settings.VoiceInterrupt: !interrupts}
					c := r.dial(voiceStart)
					c.until("ready")
					r.speak("One?")
					if reply := c.reply(); reply != "First." {
						t.Errorf("first reply %q", reply)
					}
					r.stored = map[string]any{settings.VoiceInterrupt: interrupts}
					if loading {
						c.send(`{"type":"page","page":"instrument","tz":"UTC","loading":true}`)
					}
					synctest.Wait()
					for _, e := range []event{speechStarted, speechStopped, speechStarted, transcript("Two?"), speechStopped} {
						r.double.Out <- e
						synctest.Wait()
					}
					want := "Second."
					if interrupts {
						want = "(interrupted)"
					}
					if reply := c.reply(); reply != want {
						t.Errorf("second reply %q, want %q", reply, want)
					}
					c.conn.CloseNow()
				})
			})
		}
	}
}

func TestVoiceLogsEachDetectionDuringAnAnswer(t *testing.T) {
	type step struct {
		wait time.Duration
		e    event
	}
	const ms = time.Millisecond
	for name, tc := range map[string]struct {
		steps []step
		ended bool   // the session ends directly after the steps
		want  string // a second line only comes when speech does not end the answer
	}{
		"text":                       {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {200 * ms, transcript("Marked?")}}, false, "speechMs=300 result=words"},
		"empty transcript":           {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {200 * ms, transcript(" ")}}, false, `speechMs=300 result="no words"`},
		"no transcript":              {[]step{{0, speechStarted}, {300 * ms, speechStopped}}, false, `speechMs=300 result="no words"`},
		"a late transcript":          {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {5001 * ms, transcript("Marked?")}}, false, `speechMs=300 result="no words"`},
		"a second start":             {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {100 * ms, speechStarted}, {200 * ms, speechStopped}, {0, transcript("Marked?")}}, false, "speechMs=600 result=words"},
		"a second start, then noise": {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {100 * ms, speechStarted}, {0, transcript("")}, {200 * ms, speechStopped}, {0, transcript("Marked?")}}, false, "speechMs=600 result=words"},
		"noise after a second end":   {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {100 * ms, speechStarted}, {200 * ms, speechStopped}, {0, transcript("")}, {0, transcript("Marked?")}}, false, "speechMs=600 result=words"},
		"two noises":                 {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {100 * ms, speechStarted}, {200 * ms, speechStopped}, {0, transcript("")}, {0, transcript("")}}, false, `speechMs=600 result="no words"`},
		"two noises and a question":  {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {100 * ms, speechStarted}, {200 * ms, speechStopped}, {0, transcript("")}, {0, transcript("")}, {2 * time.Second, speechStarted}, {400 * ms, speechStopped}, {0, transcript("Marked?")}}, false, `speechMs=600 result="no words"; speechMs=400 result=words`},
		"noise of earlier speech":    {[]step{{0, speechStarted}, {0, transcript("")}, {300 * ms, speechStopped}, {100 * ms, speechStarted}, {200 * ms, speechStopped}, {0, transcript("")}, {0, transcript("Marked?")}}, false, "speechMs=600 result=words"},
		"the end of the session":     {[]step{{0, speechStarted}, {300 * ms, speechStopped}, {200 * ms, nil}}, true, "speechMs=300 result=open"},
		"the end during the speech":  {[]step{{0, speechStarted}, {300 * ms, nil}}, true, "speechMs=300 result=open"},
		"after the answer":           {[]step{{21 * time.Second, nil}}, false, ""},
	} {
		for _, interrupts := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, interrupts %v", name, interrupts), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					// the answer is complete at once, and its sound plays for 11 seconds
					r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, played(strings.Repeat("s", 528_000)), said("Long."), completed}, {created, said("Next."), completed}}}, nil)
					r.stored = map[string]any{settings.VoiceInterrupt: interrupts}
					c := r.dial(voiceStart)
					r.speaking.Go(func() { c.until("error") })
					r.speaking.Go(c.microphone)
					synctest.Wait()
					r.speak("WTI?") // it begins outside an answer
					time.Sleep(time.Second)
					for _, s := range tc.steps {
						time.Sleep(s.wait)
						if s.e != nil {
							r.double.Out <- s.e
						}
						synctest.Wait()
					}
					if !tc.ended && tc.want != "" {
						time.Sleep(6 * time.Second)
					} else if tc.want == "" { // the sound is over
						r.double.Out <- speechStarted
						r.double.Out <- speechStopped
						time.Sleep(6 * time.Second)
					}
					close(r.stopAPI)
					r.open.Wait()
					log, want := r.log.String(), tc.want
					if interrupts {
						want, _, _ = strings.Cut(want, "; ")
					}
					var got []string
					for l := range strings.Lines(log) {
						if _, line, ok := strings.Cut(l, `msg="voice detection" `); ok {
							got = append(got, strings.TrimSpace(line))
						}
					}
					if strings.Join(got, "; ") != want || strings.Contains(log, "Marked") {
						t.Errorf("log %s, want %s", log, want)
					}
				})
			})
		}
	}
}

// interruptVoice asks a question, interrupts its answer and asks the next one. check gets the first reply and returns whether
// the rule was switched.
func interruptVoice(t *testing.T, start func(*testing.T, *testutil.VoiceDouble) (r *voiceRig, check func(reply string) bool)) {
	next := []event{created, said("Next."), completed}
	deletes, switches := `{"action":"delete_alert_rule","rule":1}`, `{"action":"switch_alert_rule","rule":1,"on":false}`
	for name, tc := range map[string]struct {
		answers [][]event
		cancel  []event
		at      string  // the message before the interruption
		stop    bool    // by "Stop", else by speech
		speech  []event // what the provider sends with the speech
		reply   string
		card    bool
		cancels int // at most, because the provider also cancels when it hears speech
	}{
		"during the sound after a card": {answers: [][]event{{created, called("1", "run_action", deletes), completed}, {created, said("I made a"), played("a")}, next},
			at: "sound", speech: []event{cancelled}, reply: "I made a (interrupted)", card: true, cancels: 1},
		"by Stop": {answers: [][]event{{created, said("Oil is"), played("a")}, next}, cancel: []event{played("late"), cancelled},
			at: "sound", stop: true, reply: "Oil is (interrupted)", cancels: 1},
		"before the first word": {answers: [][]event{nil, next}, at: "question", speech: []event{created, cancelled}, reply: "(interrupted)", cancels: 1},
		"during the first of two tool calls": {answers: [][]event{{created, said("I look."), called("1", "fxempire_articles", `{}`), called("2", "run_action", switches), completed}, next},
			at: "tool", reply: "I look. (interrupted)"},
		"after the complete answer": {answers: [][]event{{created, said("Oil rises."), played("a"), completed}, next}, at: "done", reply: "Oil rises."},
	} {
		t.Run(name, func(t *testing.T) {
			r, check := start(t, &testutil.VoiceDouble{Answers: tc.answers, Cancel: tc.cancel})
			tool := make(chan struct{})
			r.tools.Articles = func(context.Context, int, int) (string, error) { <-tool; return "", nil }
			c := r.dial(voiceStart)
			c.until("ready")
			r.speak("Is it?")
			got := c.until(tc.at)
			for r.double.Count("response.create") == 0 {
				time.Sleep(time.Millisecond)
			}
			if tc.stop {
				c.send(`{"type":"stop"}`)
			} else {
				for _, e := range append([]event{speechStarted}, tc.speech...) {
					r.double.Out <- e
				}
				got = append(got, c.until("speech")...)
				r.double.Out <- speechStopped
			}
			close(tool)
			if !slices.ContainsFunc(got, func(e event) bool { return e["type"] == "done" }) { // it can come before "speech"
				got = append(got, c.until("done")...)
			}
			sounds, card, reply := "", false, any(nil)
			for _, e := range got {
				switch e["type"] {
				case "sound":
					sounds += e["sound"].(string)
				case "card":
					card = true
				case "done":
					reply = e["reply"]
				}
			}
			if switched := check(tc.reply); reply != tc.reply || card != tc.card || strings.Contains(sounds, "late") || switched {
				t.Errorf("reply %q, card %v, sound %q, rule switched %v", reply, card, sounds, switched)
			}
			r.double.Out <- transcript("And now?")
			if reply := c.reply(); reply != "Next." {
				t.Errorf("next reply %q", reply)
			}
			if got := r.double.Count("response.cancel"); got > tc.cancels || tc.stop && got != 1 || r.double.Count("response.create") != len(tc.answers) {
				t.Errorf("%d cancels and %d responses", got, r.double.Count("response.create"))
			}
			c.conn.CloseNow()
		})
	}
}

func TestVoiceInterruption(t *testing.T) {
	interruptVoice(t, func(t *testing.T, d *testutil.VoiceDouble) (*voiceRig, func(string) bool) {
		r := newVoiceRig(t, d, nil)
		return r, func(string) bool { return slices.Contains(r.ran, "switch_alert_rule") }
	})
}

func TestVoiceInterruptionIsStored(t *testing.T) {
	interruptVoice(t, func(t *testing.T, d *testutil.VoiceDouble) (*voiceRig, func(string) bool) {
		a := newActionServer(t)
		rule := a.rule("EUR/USD")
		r := newVoiceRig(t, d, a.Server)
		return r, func(reply string) bool {
			var stored string
			if err := a.st.DB.QueryRow(`SELECT content FROM chat_messages WHERE role='assistant'`).Scan(&stored); err != nil || stored != reply {
				t.Errorf("stored %q, want %q, %v", stored, reply, err)
			}
			return a.state(rule).Muted
		}
	})
}

// voiceTurns is what one way of asking gave the model, the console and the database.
type voiceTurns struct {
	System, Tools string
	Inputs        []event
	Results       []string
	Events        []event
	Stored        []string
	Log           string
}

func TestASpokenQuestionIsAnsweredLikeATypedOne(t *testing.T) {
	questions := []struct{ text, page, tool, args string }{
		{"Show EUR/USD", "runs", "fill_form", `{"form":"filters","fields":[{"field":"Only failed or rejected","value":"on"}]}`},
		{"Open the portfolio", "runs", "open_page", `{"page":"portfolio"}`},
		{"Switch the rule off", "portfolio", "run_action", `{"action":"switch_alert_rule","rule":1,"on":false}`},
		{"Remember to wait", "portfolio", "save_memory", `{"content":"wait"}`},
		{"Yes", "portfolio", "", ""},
	}
	seed := func(t *testing.T) *actionServer {
		a := newActionServer(t)
		a.rule("EUR/USD")
		seedExec(t, a.Server, `INSERT INTO instruments (symbol,name,market) VALUES ('EUR/USD','Euro','currencies'), ('WTICO/USD','WTI Crude','commodities'), ('SPX500/USD','S&P 500','indices')`)
		return a
	}
	same := func(raw string) event { // the input without the present time
		var in event
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			t.Fatal(err, raw)
		}
		delete(in, "now")
		return in
	}
	finish := func(a *actionServer, got *voiceTurns) {
		for _, e := range got.Events {
			if e["type"] != "change" {
				delete(e, "id")
			}
		}
		rows, err := a.st.DB.Query(`SELECT role||' '||content||' '||COALESCE(context,'') FROM chat_messages ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			got.Stored = append(got.Stored, row)
		}
		_, got.Log = a.stored()
		var memories, threads int
		if err := a.st.DB.QueryRow(`SELECT (SELECT count(*) FROM standing_rules), (SELECT count(*) FROM chat_threads)`).Scan(&memories, &threads); err != nil || memories != 0 || threads != 1 {
			t.Errorf("%d memories, %d conversations, %v", memories, threads, err)
		}
	}

	var typed, spoken voiceTurns
	a := seed(t)
	reply := a.cfg.ChatModel
	a.cfg.ChatModel = func(ctx context.Context) (runtime.Chatter, error) {
		model, err := reply(ctx)
		gw := *model.(*runtime.Gateway)
		answers := gw.HTTP.Transport
		gw.HTTP = &http.Client{Transport: speechStub(func(r *http.Request) *http.Response {
			raw, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var req struct {
				Messages []chatMsg
				Tools    []struct{ Function event }
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Error(err)
			}
			var tools []event
			for _, tool := range req.Tools {
				tool.Function["type"] = "function"
				tools = append(tools, tool.Function)
			}
			list, _ := json.Marshal(tools)
			typed.System, typed.Tools = req.Messages[0].Content, string(list)
			if last := req.Messages[len(req.Messages)-1]; last.Role == "tool" {
				typed.Results = append(typed.Results, last.Content)
			} else {
				typed.Inputs = append(typed.Inputs, same(last.Content))
			}
			res, _ := answers.RoundTrip(r)
			return res
		})}
		return &gw, err
	}
	thread := "null"
	for _, q := range questions {
		a.script = nil
		if q.tool != "" {
			a.script = []string{toolCalls(q.tool, q.args)}
		}
		w := chatPost(a.Server, fmt.Sprintf(`{"message":%q,"page":%q,"tz":"Europe/Berlin","threadId":%s}`, q.text, q.page, thread))
		for _, line := range strings.Split(strings.TrimSpace(w.Body.String()), "\n\n") {
			var e event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e); err != nil {
				t.Fatal(err, line)
			}
			if e["type"] == "thread" {
				thread = fmt.Sprintf("%q", e["id"])
			}
			typed.Events = append(typed.Events, e)
		}
	}
	finish(a, &typed)

	d := &testutil.VoiceDouble{}
	for _, q := range questions {
		if q.tool != "" {
			d.Answers = append(d.Answers, []event{created, called("0", q.tool, q.args), completed})
		}
		d.Answers = append(d.Answers, []event{created, said("ok"), completed})
	}
	a = seed(t)
	r := newVoiceRig(t, d, a.Server)
	c := r.dial(strings.Replace(voiceStart, "desk", "runs", 1))
	c.until("ready")
	for i, q := range questions {
		c.send(fmt.Sprintf(`{"type":"page","page":%q,"tz":"Europe/Berlin"}`, q.page))
		if err := c.conn.Write(t.Context(), websocket.MessageBinary, make([]byte, 2)); err != nil {
			t.Fatal(err)
		}
		for d.Count("input_audio_buffer.append") <= i { // the page came before this sound
			time.Sleep(time.Millisecond)
		}
		r.speak(q.text)
		for _, e := range c.until("done") {
			if e["type"] != "speech" && e["type"] != "question" {
				spoken.Events = append(spoken.Events, e)
			}
		}
	}
	c.conn.CloseNow()
	r.open.Wait()
	finish(a, &spoken)
	for _, m := range d.Messages() {
		if session, ok := m["session"].(event); ok {
			words := session["audio"].(event)["input"].(event)["transcription"].(event)["prompts"]
			if want := []any{"WTI", "Nasdaq"}; !reflect.DeepEqual(words, want) {
				t.Errorf("expected words %v", words)
			}
			if session["tools"] != nil {
				list, _ := json.Marshal(session["tools"])
				spoken.System, spoken.Tools = session["instructions"].(string), string(list)
			}
		}
		if item, ok := m["item"].(event); ok && item["role"] == "user" {
			spoken.Inputs = append(spoken.Inputs, same(item["content"].([]any)[0].(event)["text"].(string)))
		} else if ok && item["type"] == "function_call_output" {
			spoken.Results = append(spoken.Results, item["output"].(string))
		}
	}
	spoken.System = strings.Replace(spoken.System, strings.TrimPrefix(voiceSystem, turnSystem), "", 1)
	if len(typed.Inputs) != len(questions) || len(typed.Results) != 4 {
		t.Fatalf("typed: %d inputs, results %q", len(typed.Inputs), typed.Results)
	}
	for _, kind := range []string{"fill", "open", "change", "card"} {
		if n := len(slices.DeleteFunc(slices.Clone(typed.Events), func(e event) bool { return e["type"] != kind })); n != 1 {
			t.Errorf("%d events %s", n, kind)
		}
	}
	one, two := reflect.ValueOf(typed), reflect.ValueOf(spoken)
	for i := range one.NumField() {
		if !reflect.DeepEqual(one.Field(i).Interface(), two.Field(i).Interface()) {
			t.Errorf("%s:\ntyped  %v\nspoken %v", one.Type().Field(i).Name, one.Field(i), two.Field(i))
		}
	}
}

func TestVoiceStartIsRefused(t *testing.T) {
	today := spendToday
	t.Cleanup(func() { spendToday = today })
	spent := func(usd float64, err error) func(*Server) {
		return func(*Server) {
			spendToday = func(context.Context, *sql.DB, time.Time) (float64, float64, error) { return usd, 5, err }
		}
	}
	for name, tc := range map[string]struct {
		change  func(*Server)
		status  int
		want    runtime.VoiceError
		cause   string // in the log
		connect int
	}{
		"no key": {change: func(s *Server) {
			if _, _, err := settings.Write(t.Context(), s.st.DB, settings.FromAPI, map[string]any{settings.InworldKey: nil}, nil); err != nil {
				t.Fatal(err)
			}
		}, want: errVoiceKey},
		"at the daily limit":  {change: spent(5, nil), want: runtime.ErrVoiceLimit},
		"unknown spend":       {change: spent(0, errors.New("disk")), want: runtime.ErrVoiceSpend, cause: "disk"},
		"unread settings":     {change: func(s *Server) { seedExec(t, s, `ALTER TABLE settings RENAME TO gone`) }, want: errVoiceFailed, cause: "no such table: settings"},
		"no row of listening": {change: func(s *Server) { seedExec(t, s, `DROP TABLE model_spend; CREATE TABLE model_spend (at, cost_usd)`) }, want: runtime.ErrVoiceSpend, cause: "call_site"},
		"refused by the provider": {change: func(*Server) {}, status: http.StatusUnauthorized,
			want: runtime.ErrVoiceConnect, connect: 1},
	} {
		t.Run(name, func(t *testing.T) {
			spendToday = today
			s := newActionServer(t).Server
			r := newVoiceRig(t, &testutil.VoiceDouble{Status: tc.status}, s)
			connections := countConnections(s)
			tc.change(s)
			var log bytes.Buffer
			s.log = slog.New(slog.NewTextHandler(&log, nil))
			got := r.dial(voiceStart).until("error")
			if !reflect.DeepEqual(got, []event{{"type": "error", "error": string(tc.want)}}) || *connections != tc.connect {
				t.Errorf("%v with %d connections", got, *connections)
			}
			r.open.Wait()
			lines := 0
			if tc.cause != "" {
				lines = 1
			}
			if !strings.Contains(log.String(), tc.cause) || strings.Count(log.String(), "\n") != lines {
				t.Errorf("log %q", &log)
			}
			if tc.connect == 1 {
				var row string
				if err := s.st.DB.QueryRow(`SELECT concat_ws(' ', call_site, provider, model, prompt_tokens, estimated) FROM model_spend`).Scan(&row); err != nil || row != "voice inworld "+spend.VoiceListening+" 600 1" {
					t.Errorf("row %q, %v", row, err)
				}
			}
		})
	}
}

func TestACancelledVoiceStartIsNotLogged(t *testing.T) {
	s := newActionServer(t).Server
	var log bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&log, nil))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.voiceConfig(ctx); err != errVoiceFailed || log.Len() != 0 {
		t.Errorf("%v, log %q", err, &log)
	}
}

// The browser gets a fixed text, so only the log has the cause.
func TestVoiceLogsAFailedSpendOfAnAnswer(t *testing.T) {
	today := spendToday
	t.Cleanup(func() { spendToday = today })
	for name, tc := range map[string]struct {
		change string // after the start; without it, the end of the session cancels the read
		cause  string
		lines  int
	}{
		"failed read":    {`DROP TABLE model_spend`, "no such table: model_spend", 1},
		"failed insert":  {`DROP TABLE model_spend; CREATE TABLE model_spend (at, cost_usd)`, "call_site", 2}, // the model and the spoken characters
		"cancelled read": {},
	} {
		t.Run(name, func(t *testing.T) {
			spendToday = today
			s := newActionServer(t).Server
			r := newVoiceRig(t, &testutil.VoiceDouble{Answers: [][]event{{created, said("Marked answer."), completed}}}, s)
			var log bytes.Buffer
			s.log = slog.New(slog.NewTextHandler(&log, nil))
			c := r.dial(strings.Replace(voiceStart, "desk", "alerts", 1))
			c.until("ready")
			if tc.change != "" {
				seedExec(t, s, tc.change)
				r.speak("Marked question?")
				if got := c.reason(); got != string(runtime.ErrVoiceSpend) {
					t.Errorf("reason %q", got)
				}
			} else {
				reading := make(chan struct{})
				spendToday = func(ctx context.Context, _ *sql.DB, _ time.Time) (float64, float64, error) {
					close(reading)
					<-ctx.Done()
					return 0, 0, ctx.Err()
				}
				r.speak("Marked question?")
				<-reading
				c.conn.CloseNow()
			}
			r.open.Wait()
			if got := log.String(); strings.Count(got, "voice spend failed") != tc.lines || !strings.Contains(got, tc.cause) ||
				strings.Contains(got, "Marked") || strings.Contains(got, testutil.VoiceKey) {
				t.Errorf("log %q", got)
			}
		})
	}
}

func countConnections(s *Server) *int {
	n, provider := 0, s.cfg.VoiceTransport
	s.cfg.VoiceTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		n++
		return provider.RoundTrip(r)
	})
	return &n
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestVoiceNeedsALoginAndAnAllowedOrigin(t *testing.T) {
	s := loginServer(t, queue.NewDB(testutil.DB(t)), testLogin, io.Discard)
	newVoiceRig(t, &testutil.VoiceDouble{}, s)
	connections := countConnections(s)
	browser, stop := testutil.Serve(s.Handler())
	defer stop()
	cookie := logInAs(t, s)
	dial := func(origin, cookie string) (*websocket.Conn, int) {
		conn, res, err := websocket.Dial(t.Context(), "ws://localhost/api/v1/voice", &websocket.DialOptions{HTTPClient: &http.Client{Transport: browser},
			HTTPHeader: http.Header{"Origin": {origin}, "Cookie": {cookie}}})
		if res == nil {
			t.Fatal(err)
		}
		return conn, res.StatusCode
	}
	if _, status := dial("https://console.test", ""); status != http.StatusUnauthorized {
		t.Errorf("without a login: %d", status)
	}
	if _, status := dial("https://other.test", cookie); status != http.StatusForbidden {
		t.Errorf("from a foreign origin: %d", status)
	}
	if *connections != 0 {
		t.Errorf("%d connections to the provider", *connections)
	}
	conn, status := dial("https://console.test", cookie)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("with both: %d", status)
	}
	c := &voiceConsole{t, conn}
	c.send(voiceStart)
	c.until("ready")
	conn.CloseNow()
}

func TestVoiceComparesAnAllowedOriginAsText(t *testing.T) {
	r := newVoiceRig(t, &testutil.VoiceDouble{}, nil)
	for _, tc := range []struct {
		allowed, origin string
		status          int
	}{
		{"[::1]:3737", "http://[::1]:3737", http.StatusSwitchingProtocols},
		{"console.test", "https://console.test", http.StatusSwitchingProtocols},
		{"console.test", "https://other.test", http.StatusForbidden},
		{"*", "https://other.test", http.StatusForbidden},
		{"othe?.test", "https://other.test", http.StatusForbidden},
		{`\other.test`, "https://other.test", http.StatusForbidden},
	} {
		r.origins = []string{tc.allowed}
		conn, res, err := websocket.Dial(t.Context(), "ws://localhost/api/v1/voice", &websocket.DialOptions{HTTPClient: &http.Client{Transport: r.console},
			HTTPHeader: http.Header{"Origin": {tc.origin}}})
		if res == nil {
			t.Fatal(err)
		}
		if res.StatusCode != tc.status {
			t.Errorf("%s from %s: %d", tc.allowed, tc.origin, res.StatusCode)
		}
		if conn != nil {
			conn.CloseNow()
		}
		r.open.Wait()
	}
}
