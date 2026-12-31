package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
)

const voiceSystem = turnSystem + " Your answer is spoken. Answer in one or two short sentences, in the language of the question, without a table, a list or Markdown."

const (
	voiceLength   = 10 * time.Minute
	voiceQuiet    = 20 * time.Second // the longest time without speech while voice listens
	voiceNoSound  = 10 * time.Second // the longest time without sound of the microphone
	voiceAhead    = 5 * time.Second  // the sound that can arrive before its time
	voiceWait     = 10 * time.Second // for the first message, and for one write to the browser or to the provider
	voicePing     = 15 * time.Second
	voiceChart    = 5 * time.Second // the longest wait of a question for the chart of its page
	voiceNoWords  = 5 * time.Second // the longest wait for the transcript of a speech, only for its line in the log
	voiceGoodbye  = time.Second     // for the browser to read the reason and to close
	voiceMaxSize  = 64 << 10        // bytes in a message of the browser
	voiceMaxInput = 128             // messages of the browser that wait, more than voiceWait has with pieces of 100 ms
	voiceMaxQueue = 1024            // messages that wait for the browser
	voiceMaxTurns = 8               // the present answer and the questions that wait for it

	voicePlayRate = 2 * runtime.VoiceSoundRate // bytes in a second of the sound of an answer
)

// voiceWords are the names that the trials misheard. The provider ignores a long list. It allows only letters, digits, spaces and
// . , ' ( ) : ! ? ; - in a word, and one other character rejects the whole request.
var voiceWords = []string{"WTI", "Nasdaq"}

// literalOrigin escapes an allowed origin, because the library reads it as a pattern of path.Match.
var literalOrigin = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// The reasons for the end of a session. The console shows them.
const (
	errVoiceKey      runtime.VoiceError = "No key of the voice provider is stored. Store " + settings.InworldKey + " in Settings, then start voice again."
	errVoiceMessage  runtime.VoiceError = "The console sent no valid voice message. Reload the console, then start voice again."
	errVoiceRate     runtime.VoiceError = "The sample rate of the microphone is not from 8,000 to 48,000. Select another microphone, then start voice again."
	errVoicePlace    runtime.VoiceError = "The page or the time zone of the console is not valid. Reload the console, then start voice again."
	errVoiceAhead    runtime.VoiceError = "The console sent more sound than the time allows. Reload the console, then start voice again."
	errVoiceQuiet    runtime.VoiceError = "Voice ended after 20 seconds without speech. Start voice again."
	errVoiceNoSound  runtime.VoiceError = "No sound of the microphone arrived for 10 seconds. Check the microphone, then start voice again."
	errVoiceLength   runtime.VoiceError = "Voice ended after 10 minutes. Start voice again."
	errVoiceLost     runtime.VoiceError = "The connection to the console ended. Start voice again."
	errVoiceSlow     runtime.VoiceError = "The connection to the console is too slow for voice. Check the network, then start voice again."
	errVoiceReplaced runtime.VoiceError = "Voice was started at another place. Start voice again to go on here."
	errVoiceStopped  runtime.VoiceError = "The platform stops. Wait until the console shows data again, then start voice again."
	errVoiceThread   runtime.VoiceError = "The conversation is not stored any more. Open another conversation, then start voice again."
	errVoiceQuestion runtime.VoiceError = "The question is too long, or too many questions wait. Start voice again and ask a shorter question."
	errVoiceFailed   runtime.VoiceError = "Voice failed in the platform. Start voice again."
)

// The console shows it while voice goes on.
const voiceRefused = "The voice provider refused the sensitivity and the silence from Settings. Voice goes on without them."

// voiceRoute holds the one voice session of this process. It reads no database itself, so the tests of its limits need none.
type voiceRoute struct {
	log       *slog.Logger
	origins   []string
	stop      <-chan struct{}                                                                     // closed when the api stops
	prepare   func(context.Context) (runtime.VoiceConfig, error)                                  // checks that voice can start
	detection func(context.Context) (runtime.VoiceDetection, error)                               // reads it for the next answer
	answer    func(context.Context, chatQuestion, func(any) error) (conversation string, _ error) // as answerQuestion
	open      sync.WaitGroup

	mu     sync.Mutex
	newest *voiceCall
}

// voiceCall is one session. The goroutine of run owns the fields below out.
type voiceCall struct {
	*voiceRoute
	conn  *websocket.Conn
	end   context.CancelCauseFunc // the first reason counts
	done  chan struct{}
	in    chan voiceInput
	heard chan [2]string // a message about the speech and its transcript
	out   chan any       // the sound of an answer as []byte, or an event

	provider         *runtime.VoiceSession
	rate             int
	place            chatPlace
	loading          bool // the chart of the page still loads
	language         voiceLanguage
	turns            []*voiceTurn // the first one is answered when busy is true
	busy             bool
	answered         chan error
	interrupts       bool // speech ends the present answer
	paused, speaking bool
	ready            time.Time
	received         int         // bytes of the microphone
	soundAt          time.Time   // the last sound of the microphone
	quietFrom        time.Time   // the last speech, or the end of the sound of the last answer, which can still play
	spokenAt         time.Time   // the last end of speech
	detectedAt       time.Time   // the start of the speech during an answer that has no line in the log yet
	untranscribed    int         // the starts of speech of that line that still have no transcript
	limit            *time.Timer // ends the session at its next limit
}

type voiceInput struct {
	sound bool
	data  []byte
}

// voiceRequest is a JSON message of the browser.
type voiceRequest struct {
	Type       string
	SampleRate int
	Loading    bool
	chatPlace
}

type voiceTurn struct {
	chatQuestion
	answer   *runtime.VoiceAnswer
	spokenAt time.Time
	playsTo  time.Time // the end of its sound in the browser
	chartTo  time.Time // the end of its wait for a chart, zero without one
}

func (s *Server) voiceConfig(ctx context.Context) (runtime.VoiceConfig, error) {
	// The browser gets the fixed ErrVoiceSpend, so these two log the cause themselves, at the start and during an answer.
	logged := func(ctx context.Context, err error) error {
		if err != nil && ctx.Err() != context.Canceled { // a read that the end of the session cancels is no failure
			s.log.Error("voice spend failed", "err", err)
		}
		return err
	}
	record := RecordSpend(s.st.DB)
	cfg := runtime.VoiceConfig{Transport: s.cfg.VoiceTransport, Words: voiceWords, Record: func(ctx context.Context, c runtime.SpendCall) error {
		return logged(ctx, record(ctx, c))
	}, CapReached: func(ctx context.Context) (bool, error) {
		spent, limit, err := spendToday(ctx, s.st.DB, time.Now())
		return spend.CapReached(spent, limit), logged(ctx, err)
	}}
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		if ctx.Err() != context.Canceled { // as in logged
			s.log.Error("voice start failed", "err", err)
		}
		return cfg, errVoiceFailed
	}
	cfg.Detection = voiceDetection(snap.Values)
	key, _ := snap.Values[settings.InworldKey].(string)
	if cfg.Key = strings.TrimSpace(key); cfg.Key == "" {
		return cfg, errVoiceKey
	}
	if reached, err := cfg.CapReached(ctx); err != nil {
		return cfg, runtime.ErrVoiceSpend
	} else if reached {
		return cfg, runtime.ErrVoiceLimit
	}
	// The provider bills an open microphone for its complete time, so one row covers the longest session.
	if err := cfg.Record(ctx, runtime.SpendCall{CallSite: spend.Voice, Provider: runtime.VoiceProvider, Model: spend.VoiceListening,
		PromptTokens: int64(voiceLength.Seconds()), Estimated: true}); err != nil {
		return cfg, runtime.ErrVoiceSpend
	}
	return cfg, nil
}

func (s *Server) storedDetection(ctx context.Context) (runtime.VoiceDetection, error) {
	snap, err := settings.Load(ctx, s.st.DB)
	return voiceDetection(snap.Values), err
}

// voiceDetection reads the stored settings. The card "Voice" of the console shows the same defaults.
func voiceDetection(stored map[string]any) runtime.VoiceDetection {
	number := func(key string, unset float64) float64 {
		if n, ok := stored[key].(float64); ok {
			return n
		}
		return unset
	}
	return runtime.VoiceDetection{Threshold: (100 - number(settings.VoiceSensitivity, 25)) / 100, Silence: int(number(settings.VoiceSilence, 192)),
		Interrupts: stored[settings.VoiceInterrupt] != false}
}

// WaitVoice returns when no voice session runs, or when ctx ends. http.Server.Shutdown does not wait for a WebSocket, so the
// stop of the api calls this before it closes the database.
func (s *Server) WaitVoice(ctx context.Context) {
	ended := make(chan struct{})
	go func() {
		s.voice.open.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-ctx.Done():
	}
}

func (v *voiceRoute) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.open.Add(1)
	defer v.open.Done()
	var origins []string
	for _, o := range v.origins {
		origins = append(origins, literalOrigin.Replace(o))
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: origins})
	if err != nil {
		return // Accept has answered
	}
	conn.SetReadLimit(-1) // read has its own limit, because the library closes without a reason for the console
	ctx, end := context.WithCancelCause(context.WithoutCancel(r.Context()))
	c := &voiceCall{voiceRoute: v, conn: conn, end: end, done: make(chan struct{}), in: make(chan voiceInput, voiceMaxInput), heard: make(chan [2]string, 32),
		out: make(chan any, voiceMaxQueue), answered: make(chan error, 1), language: english}
	defer close(c.done)
	context.AfterFunc(ctx, func() { time.AfterFunc(voiceGoodbye, func() { conn.CloseNow() }) }) // ends each part that still waits for the browser
	var parts sync.WaitGroup
	parts.Go(func() { c.read(ctx) })
	parts.Go(func() { c.write(ctx) })
	parts.Go(func() { c.ping(ctx) })
	parts.Go(func() {
		select {
		case <-v.stop:
			end(errVoiceStopped)
		case <-ctx.Done():
		}
	})
	end(c.run(ctx))
	parts.Wait()
	v.log.Info("voice ended", "reason", context.Cause(ctx))
}

// run returns the reason for the end.
func (c *voiceCall) run(ctx context.Context) error {
	var first voiceInput
	select {
	case first = <-c.in:
	case <-time.After(voiceWait):
		return errVoiceMessage
	case <-ctx.Done():
		return ctx.Err()
	}
	b, err := first.request()
	if err != nil {
		return err
	}
	if b.Type != "start" {
		return errVoiceMessage
	}
	if b.SampleRate < 8000 || b.SampleRate > 48_000 {
		return errVoiceRate
	}
	if !b.valid() {
		return errVoicePlace
	}
	c.rate, c.place, c.loading = b.SampleRate, b.chatPlace, b.Loading

	c.mu.Lock()
	older := c.newest
	c.newest = c
	c.mu.Unlock()
	if older != nil {
		older.end(errVoiceReplaced)
		<-older.done
	}
	cfg, err := c.prepare(ctx)
	if err != nil {
		return err
	}
	cfg.SampleRate, cfg.Voice = c.rate, c.language.voice
	// The reader of the provider calls this, so it only passes the message on. A Close or a Stop here would wait for the reader itself.
	cfg.Heard = func(kind, transcript string) {
		select {
		case c.heard <- [2]string{kind, transcript}:
		default:
			c.end(errVoiceFailed)
		}
	}
	cfg.Log = func(event, code string) { c.log.Warn(event, "code", code) }
	if c.provider, err = cfg.Open(ctx); err != nil {
		return err
	}
	defer c.provider.Close()
	if c.provider.Detection != cfg.Detection {
		c.push(map[string]string{"type": "notice", "text": voiceRefused})
	}
	c.interrupts = cfg.Detection.Interrupts
	return c.talk(ctx)
}

// talk runs the session until it ends. It waits for the present answer, which stores its cost.
func (c *voiceCall) talk(ctx context.Context) (err error) {
	c.ready = time.Now()
	c.soundAt, c.quietFrom = c.ready, c.ready
	c.push(map[string]string{"type": "ready"})
	defer func() {
		c.limit.Stop()
		c.detected("open")
		c.end(err) // ends the present answer
		if c.busy {
			<-c.answered
		}
	}()
	for {
		c.watch()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var chart <-chan time.Time
		if !c.busy && len(c.turns) > 0 {
			if t := c.turns[0]; time.Now().Before(t.chartTo) && !t.answer.Stopped() {
				chart = time.After(time.Until(t.chartTo))
			} else if err := c.begin(ctx, t); err != nil {
				return err
			}
		}
		var noWords <-chan time.Time
		if !c.detectedAt.IsZero() && !c.speaking {
			noWords = time.After(time.Until(c.spokenAt.Add(voiceNoWords)))
		}
		select {
		case <-ctx.Done():
		case <-chart:
		case <-noWords:
			c.detected("no words")
		case <-c.provider.Ended():
			err = runtime.ErrVoiceAnswer
		case m := <-c.in:
			err = c.take(ctx, m)
		case h := <-c.heard:
			err = c.hear(ctx, h[0], h[1])
		case err = <-c.answered:
			c.finish()
		}
		if err != nil {
			return err
		}
	}
}

// watch sets the timer of the next limit. The timer also ends a session that waits for the provider to read.
func (c *voiceCall) watch() {
	at, reason := c.ready.Add(voiceLength), errVoiceLength
	sooner := func(t time.Time, r runtime.VoiceError) {
		if t.Before(at) {
			at, reason = t, r
		}
	}
	if !c.paused {
		sooner(c.soundAt.Add(voiceNoSound), errVoiceNoSound)
		if !c.speaking && len(c.turns) == 0 {
			sooner(c.quietFrom.Add(voiceQuiet), errVoiceQuiet)
		}
	}
	if c.limit != nil {
		c.limit.Stop()
	}
	c.limit = time.AfterFunc(time.Until(at), func() { c.end(reason) })
}

// toProvider runs a send, which can wait for the provider. Meanwhile the sound of the microphone waits in c.in, so it is not missing.
func (c *voiceCall) toProvider(send func() error) error {
	c.soundAt = time.Now().Add(voiceWait)
	c.watch()
	err := send()
	c.soundAt = time.Now()
	return err
}

// detect reads the settings for the answer of t. Speech that goes on ends the answer only when these settings say so.
func (c *voiceCall) detect(ctx context.Context, t *voiceTurn) error {
	detection, err := c.detection(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Error("voice answer failed", "err", err)
		}
		return errVoiceFailed
	}
	t.answer.Detection, c.interrupts = detection, detection.Interrupts
	if c.speaking && c.interrupts {
		return t.answer.Stop(ctx)
	}
	return nil
}

func (c *voiceCall) begin(ctx context.Context, t *voiceTurn) error {
	if err := c.detect(ctx, t); err != nil {
		return err
	}
	c.busy = true
	t.chartTo = time.Time{}       // a later page changes only the questions that still wait
	t.ThreadID = c.place.ThreadID // the first question starts the conversation of the later ones
	t.playsTo = c.quietFrom       // the sound of the answer before can still play
	question := map[string]any{"type": "question", "text": t.text, "page": t.Page, "id": t.ID, "speechInterrupts": c.interrupts}
	if !c.interrupts && t.answer.Stopped() {
		question["stopped"] = true // the browser then keeps the microphone on
	}
	c.push(question)
	go func() {
		conversation, err := c.answer(ctx, t.chatQuestion, c.push)
		t.ThreadID = &conversation // finish reads it
		if reason, ok := errors.AsType[runtime.VoiceError](err); ok {
			err = reason
		} else if err == errUnknownThread {
			err = errVoiceThread
		} else if err != nil {
			if ctx.Err() == nil { // an answer that the end of the session cancels is no failure
				c.log.Error("voice answer failed", "err", err) // no text of the speech, of the model or of the provider is in it
			}
			err = errVoiceFailed
		}
		c.answered <- err
	}()
	return nil
}

func (c *voiceCall) finish() {
	t := c.turns[0]
	c.place.ThreadID = t.ThreadID
	if !t.answer.Stopped() {
		c.quietFrom = t.playsTo
	}
	c.quietFrom = later(c.quietFrom, time.Now())
	c.busy, c.turns = false, c.turns[1:]
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// take handles a message of the browser.
func (c *voiceCall) take(ctx context.Context, m voiceInput) error {
	now := time.Now()
	if m.sound {
		c.received += len(m.data)
		if allowed := (now.Sub(c.ready) + voiceAhead).Seconds() * float64(2*c.rate); float64(c.received) > allowed {
			return errVoiceAhead
		}
		return c.toProvider(func() error { return c.provider.Append(ctx, m.data) })
	}
	b, err := m.request()
	if err != nil {
		return err
	}
	switch b.Type {
	case "page":
		if !b.valid() {
			return errVoicePlace
		}
		c.place.chatPage, c.place.TZ, c.loading = b.chatPage, b.TZ, b.Loading
		for _, t := range c.turns {
			if t.chartTo.IsZero() {
				continue
			}
			t.chatPage, t.TZ = b.chatPage, b.TZ
			if !b.Loading {
				t.chartTo = time.Time{}
			}
		}
	case "pause":
		c.paused = true
	case "resume":
		c.paused, c.soundAt, c.quietFrom = false, now, later(c.quietFrom, now) // an answer can still play
	case "stop":
		return c.interrupt(ctx)
	default:
		return errVoiceMessage
	}
	return nil
}

func (m voiceInput) request() (b voiceRequest, err error) {
	dec := json.NewDecoder(bytes.NewReader(m.data))
	dec.DisallowUnknownFields()
	if m.sound || dec.Decode(&b) != nil || dec.Decode(new(any)) != io.EOF {
		return b, errVoiceMessage
	}
	return b, nil
}

// interrupt ends the present answer and those that wait. Each stays in the conversation as interrupted.
func (c *voiceCall) interrupt(ctx context.Context) error {
	c.quietFrom = time.Now()
	return c.toProvider(func() error {
		for _, t := range c.turns {
			if err := t.answer.Stop(ctx); err != nil {
				return err
			}
		}
		return nil
	})
}

// hear handles a message of the provider about the speech of the operator. After a failed transcription no transcript arrives,
// so nothing here waits for one.
func (c *voiceCall) hear(ctx context.Context, kind, transcript string) error {
	now := time.Now()
	switch kind {
	case runtime.SpeechStarted:
		c.speaking = true
		if c.detectedAt.IsZero() && (len(c.turns) > 0 || c.quietFrom.After(now)) {
			c.detectedAt, c.untranscribed = now, 0
		}
		c.untranscribed++
		if !c.interrupts {
			return nil
		}
		err := c.interrupt(ctx)
		c.push(map[string]string{"type": "speech"})
		return err
	case runtime.SpeechStopped:
		c.speaking, c.spokenAt, c.quietFrom = false, now, later(c.quietFrom, now)
		return nil
	}
	text, ok := chat.Question(transcript)
	if text == "" { // a noise
		if c.speaking && c.untranscribed == 1 { // it belongs to speech before this line, and the present speech can still have words
			return nil
		}
		if c.untranscribed--; c.untranscribed == 0 {
			c.detected("no words")
		}
		return nil
	}
	c.detected("words")
	if !ok || len(c.turns) == voiceMaxTurns {
		return errVoiceQuestion
	}
	c.language = languageOf(text, c.language)
	answer := &runtime.VoiceAnswer{Session: c.provider, Voice: c.language.voice, Language: c.language.name}
	t := &voiceTurn{chatQuestion: chatQuestion{c.place, text, voiceSystem, answer, answer.Stopped}, answer: answer, spokenAt: c.spokenAt}
	if c.loading {
		t.chartTo = time.Now().Add(voiceChart)
	}
	silent := true
	answer.Sound = func(pcm []byte) {
		now := time.Now()
		if silent {
			silent = false
			c.log.Info("voice answer", "firstSoundMs", now.Sub(t.spokenAt).Milliseconds())
		}
		// a tool can make a gap in the sound
		t.playsTo = later(t.playsTo, now).Add(time.Duration(len(pcm)) * time.Second / voicePlayRate)
		c.push(pcm)
	}
	c.turns = append(c.turns, t)
	if len(c.turns) == 1 { // no answer runs, so the settings of its own answer count, also while it waits for a chart
		return c.detect(ctx, t)
	}
	if c.speaking && c.interrupts { // the operator speaks again already
		return answer.Stop(ctx)
	}
	return nil
}

// detected logs the speech that began during an answer, with its length and its result and without its text. It does nothing
// when no such speech waits for its line.
func (c *voiceCall) detected(result string) {
	if c.detectedAt.IsZero() {
		return
	}
	end := c.spokenAt
	if end.Before(c.detectedAt) { // no end of it arrived
		end = time.Now()
	}
	c.log.Info("voice detection", "speechMs", end.Sub(c.detectedAt).Milliseconds(), "result", result)
	c.detectedAt = time.Time{}
}

// push gives the browser the sound of an answer or an event. It never blocks.
func (c *voiceCall) push(message any) error {
	select {
	case c.out <- message:
		return nil
	default:
		c.end(errVoiceSlow)
		return errVoiceSlow
	}
}

// read passes on the messages of the browser. After the end of the session, it still reads until the browser closes.
func (c *voiceCall) read(ctx context.Context) {
	defer c.end(errVoiceLost)
	for {
		kind, r, err := c.conn.Reader(context.Background())
		if err != nil {
			return
		}
		data, err := io.ReadAll(io.LimitReader(r, voiceMaxSize+1))
		if len(data) > voiceMaxSize {
			c.end(errVoiceMessage)
			_, err = io.Copy(io.Discard, r)
		}
		if err != nil {
			return
		}
		select {
		case <-ctx.Done():
		case c.in <- voiceInput{kind == websocket.MessageBinary, data}:
		}
	}
}

// write sends the messages to the browser, and at the end the reason.
func (c *voiceCall) write(ctx context.Context) {
	send := func(message any) error {
		sound, ok := message.([]byte)
		kind := websocket.MessageBinary
		if !ok {
			kind = websocket.MessageText
			sound, _ = json.Marshal(message)
		}
		writing, cancel := context.WithTimeout(context.Background(), voiceWait)
		defer cancel()
		return c.conn.Write(writing, kind, sound)
	}
	for {
		select {
		case <-ctx.Done():
			_ = send(map[string]string{"type": "error", "error": context.Cause(ctx).Error()})
			return
		case message := <-c.out:
			if send(message) != nil {
				c.end(errVoiceLost)
				return
			}
		}
	}
}

func (c *voiceCall) ping(ctx context.Context) {
	for tick := time.Tick(voicePing); ; {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
		waiting, cancel := context.WithTimeout(context.Background(), voicePing)
		err := c.conn.Ping(waiting)
		cancel()
		if err != nil {
			c.end(errVoiceLost)
			return
		}
	}
}

// voiceLanguage is the language of an answer with its voice.
type voiceLanguage struct{ name, voice string }

var (
	english = voiceLanguage{"English", "Dennis"}
	german  = voiceLanguage{"German", "Johanna"}

	englishWords = strings.Fields("the is are and how what where when which please yes no open show switch from of to for my me you it can do does did why")
	germanWords  = strings.Fields("der die das den dem und ist sind wie wo wann welche bitte ja nein aus ein eine einen mir ich nicht von mit auf bis steht zeig zeige schalte mach warum")
)

// languageOf returns the language of a question, or the one before when the text does not show it.
func languageOf(text string, before voiceLanguage) voiceLanguage {
	text = strings.ToLower(text)
	if strings.ContainsAny(text, "äöüß") {
		return german
	}
	score := 0
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if slices.Contains(germanWords, word) {
			score++
		}
		if slices.Contains(englishWords, word) {
			score--
		}
	}
	switch {
	case score > 0:
		return german
	case score < 0:
		return english
	}
	return before
}
