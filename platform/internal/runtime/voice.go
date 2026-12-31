package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/mfittko/market-signals/platform/internal/spend"
)

const (
	voiceURL      = "wss://api.inworld.ai/api/v1/realtime/session"
	VoiceProvider = "inworld"
	voiceModel    = "gpt-5.4-mini" // the price name; the provider calls it openai/gpt-5.4-mini
	voiceTokens   = 1024
	voiceSilence  = 10 * time.Second // the longest wait for a message of the provider
	voiceMessage  = 1 << 20          // bytes
	voicePause    = 800              // the silence in ms that always ends a question, unless the operator set a longer one
	interrupted   = "(interrupted)"

	VoiceSoundRate = 24_000 // samples in a second of the sound of an answer
)

var voiceCode = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// VoiceError is the reason of a failed voice call. Its text is fixed, so it never holds a key, a transcript or a text of
// the provider.
type VoiceError string

func (e VoiceError) Error() string { return string(e) }

const (
	ErrVoiceConnect VoiceError = "The voice provider is not reachable or refused the connection. Check the key of the provider, then start voice again."
	ErrVoiceAnswer  VoiceError = "The voice provider did not complete its answer. Start voice again."
	ErrVoiceLimit   VoiceError = "The daily limit of the model calls is reached. Wait until 00:00 UTC, or raise the daily limit (setting llmDailyCapUsd)."
	ErrVoiceSpend   VoiceError = "The model spend of today cannot be read or stored, so the daily limit cannot be checked. Start voice again. If the limit is reached, wait until 00:00 UTC, or raise the daily limit (setting llmDailyCapUsd)."
)

// The messages about the speech of the operator. Only Transcript has a text.
const (
	SpeechStarted = "input_audio_buffer.speech_started"
	SpeechStopped = "input_audio_buffer.speech_stopped"
	Transcript    = "conversation.item.input_audio_transcription.completed"
)

// VoiceConfig holds what a voice session needs from its caller.
type VoiceConfig struct {
	Key        string
	Voice      string                                 // of the session; each answer names its own
	SampleRate int                                    // of the microphone, 16-bit mono
	Words      []string                               // names that the speech input expects; it can be nil
	Heard      func(kind, transcript string)          // gets each SpeechStarted, SpeechStopped and Transcript in order; it must not block and can be nil
	Log        func(event, code string)               // gets the code of each error message and of a close frame of the provider, never a text; it can be nil
	Record     func(context.Context, SpendCall) error // stores one row of the spend
	CapReached func(context.Context) (bool, error)    // reads the spend of today
	Transport  http.RoundTripper                      // nil is the default transport
	Detection  VoiceDetection                         // of the start; each answer has its own
}

// VoiceDetection is how the provider finds the speech of the operator. Without a Threshold, the provider uses its own
// Threshold and Silence.
type VoiceDetection struct {
	Threshold  float64 // from 0 to 1; sound above it is speech
	Silence    int     // the shortest silence that ends a question, in ms
	Interrupts bool    // speech ends the present response
}

// VoiceSession is one connection to the voice provider. It runs one answer at a time.
type VoiceSession struct {
	VoiceConfig
	conn   *websocket.Conn
	ended  chan struct{}  // closed when the connection has ended
	config []byte         // the last session message, without the Threshold and the Silence
	tuned  VoiceDetection // the Threshold and the Silence that the provider has

	mu       sync.Mutex
	items    []voiceItem // the conversation at the provider, with the sound of each question
	response *voiceResponse
}

type voiceItem struct {
	id    string
	sound bool // of the microphone
}

type voiceResponse struct {
	left     <-chan struct{} // closed when nobody reads the messages any more
	messages chan providerMessage
}

type providerMessage struct {
	Type       string
	Delta      string
	Transcript string
	Name       string
	CallID     string `json:"call_id"`
	Arguments  string
	Item       struct {
		ID      string
		Content []struct{ Type string }
	}
	Error    struct{ Code string }
	Response struct {
		Status string
		Usage  voiceUsage
	}
}

type voiceUsage struct {
	Input  float64 `json:"input_tokens"`
	Output float64 `json:"output_tokens"`
	TTS    *struct{ Characters float64 }
}

// Open connects to the provider and returns when it is ready. The end of ctx ends the session. When the provider refuses the
// session, Open tries once more without the Threshold and the Silence, and the Detection of the session then has none.
func (c VoiceConfig) Open(ctx context.Context) (*VoiceSession, error) {
	s, refused := c.open(ctx)
	if refused && c.Detection.Threshold != 0 {
		c.Detection.Threshold, c.Detection.Silence = 0, 0
		s, _ = c.open(ctx)
	}
	if s == nil {
		return nil, ErrVoiceConnect
	}
	return s, nil
}

// open returns no session when it fails. refused means that the provider accepted the connection and then answered the session
// with an error or closed.
func (c VoiceConfig) open(ctx context.Context) (_ *VoiceSession, refused bool) {
	opening, cancel := context.WithTimeout(ctx, voiceSilence)
	defer cancel()
	var id [16]byte
	rand.Read(id[:])
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80 // a random UUID, which names the session and is no secret
	conn, _, err := websocket.Dial(opening, fmt.Sprintf("%s?key=%x-%x-%x-%x-%x&protocol=realtime", voiceURL, id[:4], id[4:6], id[6:8], id[8:10], id[10:]),
		&websocket.DialOptions{
			// a redirect is refused, so the key goes to no other address
			HTTPClient: &http.Client{Transport: c.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
			HTTPHeader: http.Header{"Authorization": {"Basic " + c.Key}},
		})
	if err != nil {
		return nil, false
	}
	conn.SetReadLimit(voiceMessage)
	s := &VoiceSession{VoiceConfig: c, conn: conn, ended: make(chan struct{})}
	_, err = s.configure(opening, "", nil, c.Detection)
	for err == nil {
		var m providerMessage
		m, err = s.receive(opening)
		if m.Type == "error" {
			break
		}
		if m.Type == "session.updated" {
			go s.read(ctx)
			return s, false
		}
	}
	conn.CloseNow()
	return nil, opening.Err() == nil // a provider that says nothing refuses nothing
}

// Close ends the connection and waits for its reader.
func (s *VoiceSession) Close() {
	s.conn.CloseNow()
	<-s.ended
}

// Ended is closed when the connection to the provider has ended.
func (s *VoiceSession) Ended() <-chan struct{} { return s.ended }

// Append sends a piece of the sound of the microphone.
func (s *VoiceSession) Append(ctx context.Context, pcm []byte) error {
	_, err := s.send(ctx, map[string]any{"type": "input_audio_buffer.append", "audio": pcm}) // JSON holds bytes as base64
	return err
}

func (s *VoiceSession) read(ctx context.Context) {
	defer close(s.ended)
	defer s.conn.CloseNow()
	for {
		m, err := s.receive(ctx)
		if err != nil {
			return
		}
		switch m.Type {
		case SpeechStarted, SpeechStopped, Transcript:
			if s.Heard != nil {
				s.Heard(m.Type, m.Transcript)
			}
		}
		s.mu.Lock()
		if m.Type == "conversation.item.added" && m.Item.ID != "" {
			sound := slices.ContainsFunc(m.Item.Content, func(part struct{ Type string }) bool { return part.Type == "input_audio" })
			s.items = append(s.items, voiceItem{m.Item.ID, sound})
		}
		r := s.response
		s.mu.Unlock()
		// An error can belong to a deletion or a late cancel, so it ends no answer. A refused response ends after voiceSilence.
		if r != nil && (strings.HasPrefix(m.Type, "response.") || m.Type == "session.updated") {
			select {
			case r.messages <- m:
			case <-r.left:
			}
		}
	}
}

func (s *VoiceSession) receive(ctx context.Context) (m providerMessage, err error) {
	_, data, err := s.conn.Read(ctx)
	_ = json.Unmarshal(data, &m) // a message with an unknown form has no known type, and nobody reads it; a field of a wrong type stays empty
	if s.Log == nil {
		return m, err
	}
	if status := websocket.CloseStatus(err); status != -1 {
		s.Log("voice provider closed", strconv.Itoa(int(status)))
	} else if m.Type == "error" {
		code := m.Error.Code
		if !voiceCode.MatchString(code) { // it can hold any text
			code = "unknown"
		}
		s.Log("voice provider error", code)
	}
	return m, err
}

// send returns the size of the message.
func (s *VoiceSession) send(ctx context.Context, message any) (int, error) {
	data, err := json.Marshal(message)
	if err != nil {
		return 0, err
	}
	if ctx.Err() != nil { // with an ended ctx, the write would sometimes close the connection
		return 0, ctx.Err()
	}
	writing, cancel := context.WithTimeout(ctx, voiceSilence)
	defer cancel()
	if s.conn.Write(writing, websocket.MessageText, data) != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, ErrVoiceAnswer
	}
	return len(data), nil
}

// configure sends the complete session, because the trials confirmed no partial change. An unchanged one is not sent again.
// The Threshold and the Silence go out only when the provider does not have them, because they restart its recognition of speech.
// It returns whether it sent the session.
func (s *VoiceSession) configure(ctx context.Context, instructions string, tools []map[string]any, d VoiceDetection) (bool, error) {
	pcm := func(rate int) map[string]any { return map[string]any{"type": "audio/pcm", "rate": rate} }
	transcription := map[string]any{"model": spend.VoiceListening}
	if len(s.Words) > 0 {
		transcription["prompts"] = s.Words
	}
	extensions := map[string]any{"auto_tool_response": false}
	session := map[string]any{
		"type": "realtime", "model": "openai/" + voiceModel, "instructions": instructions, "output_modalities": []string{"audio", "text"},
		"providerData": extensions,
		"audio": map[string]any{
			"input": map[string]any{"format": pcm(s.SampleRate), "transcription": transcription,
				"turn_detection": map[string]any{"type": "semantic_vad", "eagerness": "high", "create_response": false, "interrupt_response": d.Interrupts}},
			"output": map[string]any{"format": pcm(VoiceSoundRate), "voice": s.Voice, "model": spend.VoiceSpeaking},
		},
	}
	if len(tools) > 0 {
		session["tools"], session["tool_choice"] = tools, "auto"
	}
	message := map[string]any{"type": "session.update", "session": session}
	config, err := json.Marshal(message)
	tuning := VoiceDetection{Threshold: d.Threshold, Silence: d.Silence}
	if s.Detection.Threshold == 0 { // the provider refused these values at the start
		tuning = VoiceDetection{}
	}
	if err != nil || tuning == s.tuned && bytes.Equal(config, s.config) {
		return false, err
	}
	s.config = config
	if tuning != s.tuned {
		s.tuned = tuning
		extensions["stt"] = map[string]any{"vad_threshold": d.Threshold, "min_end_of_turn_silence": d.Silence, "max_turn_silence": max(d.Silence, voicePause)}
	}
	_, err = s.send(ctx, message)
	return true, err
}

// confirmed waits until the provider accepts the session. An error can belong to a deletion or a late cancel, so it ends
// no wait.
func (s *VoiceSession) confirmed(ctx context.Context, r *voiceResponse) error {
	timeout := time.After(voiceSilence)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ended:
			return ErrVoiceAnswer
		case <-timeout:
			return ErrVoiceAnswer
		case m := <-r.messages:
			if m.Type == "session.updated" {
				return nil
			}
		}
	}
}

// VoiceAnswer is the model of one answer that is spoken. Use a fresh one for each question. An answer that the operator
// interrupts is a complete reply with the text so far. If the response of an interrupted answer ends without a status
// and without text, Chat returns ErrVoiceAnswer.
type VoiceAnswer struct {
	Session   *VoiceSession
	Voice     string           // the name of the voice, as Dennis
	Language  string           // the English name of the language, as German
	Detection VoiceDetection   // from the start of this answer on
	Sound     func(pcm []byte) // gets the sound in order, 16-bit mono with VoiceSoundRate samples in each second; it must not block

	sent   int    // the messages of the request that the provider has
	size   int    // the bytes of the input at the provider
	spoken string // the text before a tool call

	mu               sync.Mutex
	running, stopped bool
}

// CopilotCall is a method of ToolChatter.
func (a *VoiceAnswer) CopilotCall() (string, int) { return spend.Voice, voiceTokens }

// Stop interrupts the answer. No further response starts. No later sound passes, except one piece that is already on
// its way to Sound when Stop returns.
func (a *VoiceAnswer) Stop(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopped = true
	if !a.running {
		return nil
	}
	_, err := a.Session.send(ctx, map[string]any{"type": "response.cancel"})
	return err
}

// Stopped reports whether the operator interrupted the answer.
func (a *VoiceAnswer) Stopped() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopped
}

// Chat runs one response.
func (a *VoiceAnswer) Chat(ctx context.Context, req map[string]any) (map[string]any, usage, error) {
	msg, err := a.respond(ctx, req)
	return msg, usage{Model: voiceModel, Provider: VoiceProvider}, err
}

func (a *VoiceAnswer) respond(ctx context.Context, req map[string]any) (map[string]any, error) {
	s := a.Session
	if a.Stopped() {
		return a.reply(interrupted), nil
	}
	if reached, err := s.CapReached(ctx); err != nil {
		return nil, ErrVoiceSpend
	} else if reached {
		return nil, ErrVoiceLimit
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &voiceResponse{left: ctx.Done(), messages: make(chan providerMessage)}
	s.listen(r)
	defer s.listen(nil)
	if err := a.ask(ctx, req, r); err != nil {
		return nil, err
	}
	if started, err := a.start(ctx, maxTokensOf(req)); err != nil {
		return nil, err
	} else if !started {
		return a.reply(interrupted), nil
	}
	end, err := a.play(ctx, r)
	a.mu.Lock()
	a.running = false
	stopped := a.stopped
	a.mu.Unlock()
	recorded := a.record(ctx, end, maxTokensOf(req))
	switch completed := end.status == "completed"; {
	case err != nil:
		return nil, err
	case recorded != nil:
		return nil, ErrVoiceSpend
	case end.status == "" && end.text == "": // also after Stop, because a late start of this response could end the next answer
		return nil, ErrVoiceAnswer
	case end.status == "cancelled" || stopped && (!completed || len(end.calls) > 0):
		return a.reply(end.text, interrupted), nil
	case end.status != "" && !completed: // failed or incomplete; without a status the provider was silent
		return nil, ErrVoiceAnswer
	case completed && len(end.calls) > 0:
		a.spoken = joinText(a.spoken, end.text)
		return map[string]any{"role": "assistant", "content": end.text, "tool_calls": end.calls}, nil
	case end.text == "" && !(completed && a.spoken != ""):
		return nil, ErrVoiceAnswer
	}
	return a.reply(end.text), nil
}

func (s *VoiceSession) listen(r *voiceResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.response = r
}

// reply is the final message, with the text before the tools in front.
func (a *VoiceAnswer) reply(parts ...string) map[string]any {
	return map[string]any{"role": "assistant", "content": joinText(append([]string{a.spoken}, parts...)...)}
}

func joinText(parts ...string) string {
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// ask sends the messages that the provider does not have. The first call replaces the conversation at the provider, which
// also holds the sound of the present question. A later call deletes only the sound since then, because it belongs to the
// next question.
func (a *VoiceAnswer) ask(ctx context.Context, req map[string]any, r *voiceResponse) error {
	s, first := a.Session, a.sent == 0
	messages, _ := req["messages"].([]map[string]any)
	if first {
		specs, _ := req["tools"].([]map[string]any)
		var tools []map[string]any
		for _, spec := range specs { // the provider takes the fields of the function beside the type
			fn, _ := spec["function"].(map[string]any)
			tool := map[string]any{"type": spec["type"]}
			maps.Copy(tool, fn)
			tools = append(tools, tool)
		}
		tuned := s.tuned
		sent, err := s.configure(ctx, contentOf(messages[0]), tools, a.Detection)
		if sent && err == nil {
			err = s.confirmed(ctx, r)
		}
		if err != nil {
			s.config = nil        // the next question sends the session again
			if s.tuned != tuned { // this session held the values
				s.tuned = VoiceDetection{}
			}
			return err
		}
		a.sent, a.size = 1, len(s.config)
	}
	var old, kept []voiceItem
	s.mu.Lock()
	for _, item := range s.items {
		if first || item.sound {
			old = append(old, item)
		} else {
			kept = append(kept, item)
		}
	}
	s.items = kept
	s.mu.Unlock()
	for i, item := range old {
		if _, err := s.send(ctx, map[string]any{"type": "conversation.item.delete", "item_id": item.id}); err != nil {
			s.mu.Lock()
			s.items = append(old[i:], s.items...) // the next question deletes them
			s.mu.Unlock()
			return err
		}
	}
	text := func(role, content string) map[string]any {
		return map[string]any{"type": "message", "role": role, "content": []any{map[string]any{"type": "input_text", "text": content}}}
	}
	var items []map[string]any
	for _, m := range messages[a.sent:] {
		switch m["role"] {
		case "user":
			items = append(items, text("user", contentOf(m)))
		case "tool":
			items = append(items, map[string]any{"type": "function_call_output", "call_id": m["tool_call_id"], "output": contentOf(m)})
		}
	}
	a.sent = len(messages)
	items = append(items, text("system", "Answer this question in "+a.Language+" only, and say it once."))
	for _, item := range items {
		n, err := s.send(ctx, map[string]any{"type": "conversation.item.create", "item": item})
		if err != nil {
			return err
		}
		a.size += n
	}
	return nil
}

// start holds the lock while it sends, so that a cancel of Stop never overtakes the response.
func (a *VoiceAnswer) start(ctx context.Context, limit int64) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return false, nil
	}
	_, err := a.Session.send(ctx, map[string]any{"type": "response.create", "response": map[string]any{"voice": a.Voice, "max_output_tokens": limit}})
	a.running = err == nil
	return a.running, err
}

type voiceEnd struct {
	status, text string
	calls        []any
	usage        voiceUsage
}

// play passes the sound on until the response ends. A response without a message for voiceSilence ends without a status.
func (a *VoiceAnswer) play(ctx context.Context, r *voiceResponse) (end voiceEnd, err error) {
	s, created, piece := a.Session, false, ""
	defer func() { end.text = joinText(end.text, piece) }() // a cancelled response has only the pieces
	timer := time.NewTimer(voiceSilence)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			// The caller ends the session, so a provider that does not read must not hold up the row of the cost.
			late, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _ = s.send(late, map[string]any{"type": "response.cancel"})
			return end, ctx.Err()
		case <-s.ended:
			return end, ErrVoiceAnswer
		case <-timer.C:
			_, _ = s.send(ctx, map[string]any{"type": "response.cancel"}) // the answer is over also when this fails
			return end, nil
		case m := <-r.messages:
			timer.Reset(voiceSilence)
			if !created { // skips the rest of an earlier response
				created = m.Type == "response.created"
				continue
			}
			switch m.Type {
			case "response.output_audio.delta":
				if sound, err := base64.StdEncoding.DecodeString(m.Delta); err == nil && !a.Stopped() { // a broken piece is skipped
					a.Sound(sound)
				}
			case "response.output_audio_transcript.delta":
				piece += m.Delta
			case "response.output_audio_transcript.done":
				end.text, piece = joinText(end.text, cmp.Or(m.Transcript, piece)), ""
			case "response.function_call_arguments.done":
				end.calls = append(end.calls, map[string]any{"id": m.CallID, "type": "function", "function": map[string]any{"name": m.Name, "arguments": m.Arguments}})
			case "response.done":
				end.status, end.usage = m.Response.Status, m.Response.Usage
				return end, nil
			}
		}
	}
}

// record stores the cost of the model and of the spoken characters, also when ctx has ended. A cancelled response reports
// no tokens of the model but its characters. What the provider does not report is estimated: two bytes of input for a
// token, which is more than the trials needed, and the complete output limit. An impossible number is not a report,
// and 0 characters for an answer with text are none either.
func (a *VoiceAnswer) record(ctx context.Context, end voiceEnd, limit int64) error {
	possible := func(n float64) bool { return n >= 0 && n <= 1e6 } // more than the model can read or say
	in, out := end.usage.Input, end.usage.Output
	model := SpendCall{CallSite: spend.Voice, Provider: VoiceProvider, Model: voiceModel, PromptTokens: int64(in), CompletionTokens: int64(out)}
	if in+out < 1 || !possible(in) || !possible(out) {
		model.PromptTokens, model.CompletionTokens, model.Estimated = int64(a.size/2), limit, true
	}
	speech := SpendCall{CallSite: spend.Voice, Provider: VoiceProvider, Model: spend.VoiceSpeaking}
	if tts := end.usage.TTS; tts != nil && possible(tts.Characters) && (tts.Characters >= 1 || end.text == "") {
		speech.PromptTokens = int64(tts.Characters)
	} else {
		speech.PromptTokens, speech.Estimated = int64(utf8.RuneCountInString(end.text)), true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return errors.Join(a.Session.Record(ctx, model), a.Session.Record(ctx, speech))
}
