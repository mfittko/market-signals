package runtime

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ProviderConfig is one OpenAI-shaped provider. It is also the body of GET /api/v1/runtime/llm-config.
// CapReached reports that today's model spend reached the daily cap.
type ProviderConfig struct {
	Configured bool   `json:"configured"`
	BaseURL    string `json:"baseUrl"`
	APIKey     string `json:"apiKey"`
	Model      string `json:"model"`
	CapReached bool   `json:"capReached"`
}

// ConfigSource returns the provider config. The gateway calls it once per model call.
type ConfigSource func(ctx context.Context) (ProviderConfig, error)

// SpendCall is one model call that got an HTTP 200 answer, or that timed out or was cancelled by its caller after
// its request was sent, before any status arrived. It is also the body of POST /api/v1/runtime/spend, which
// carries no cost: the control plane prices the call. A call without usage, with empty or all-zero usage, with a
// 200 reply that does not parse, has no choices or is a broken stream, or one that timed out or was cancelled after
// its request was sent, has zero prompt tokens and the request's completion limit as completion tokens, and is estimated.
// A voice response has two rows, one for the model and one with its spoken characters as prompt tokens; the record
// method of VoiceAnswer names their estimates.
type SpendCall struct {
	CallSite         string `json:"callSite"`
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	Estimated        bool   `json:"estimated"`
	RunID            int64  `json:"runId,omitempty"`
}

type callKey struct{}

type callInfo struct {
	site  string
	runID int64
}

// WithCall names the call site, and the run for an agent call, of the model calls made with ctx.
func WithCall(ctx context.Context, site string, runID int64) context.Context {
	return context.WithValue(ctx, callKey{}, callInfo{site, runID})
}

// CallFrom returns the call site and run id set by WithCall. A missing call site is "unknown".
func CallFrom(ctx context.Context) (string, int64) {
	c, _ := ctx.Value(callKey{}).(callInfo)
	if c.site == "" {
		c.site = "unknown"
	}
	return c.site, c.runID
}

const (
	defaultDeadline = 120 * time.Second
	breakerFailures = 5
	breakerOpen     = 60 * time.Second
	recordTimeout   = 5 * time.Second
)

// ModelError reasons.
const (
	ReasonNotConfigured   = "not_configured"
	ReasonTimeout         = "timeout"
	ReasonBreakerOpen     = "breaker_open"
	ReasonProvider        = "provider"
	ReasonCapReached      = "cap_reached"
	ReasonSpendUnrecorded = "spend_unrecorded"
)

// ModelError is the one error a model call returns. Error() names only the reason, the provider and the
// HTTP status, so it never carries the API key, a base URL secret or the provider's reply.
type ModelError struct {
	Provider string // the chat endpoint without userinfo and query
	Reason   string
	Status   int
	Err      error
}

func (e *ModelError) Error() string {
	s := "model gateway: " + e.Reason
	if e.Provider != "" {
		s += " (" + e.Provider + ")"
	}
	if e.Status != 0 {
		s += fmt.Sprintf(" status %d", e.Status)
	}
	return s
}

func (e *ModelError) Unwrap() error { return e.Err }

func hasReason(err error, reason string) bool {
	var m *ModelError
	return errors.As(err, &m) && m.Reason == reason
}

// IsNotConfigured reports a model call that failed because no provider is configured.
func IsNotConfigured(err error) bool { return hasReason(err, ReasonNotConfigured) }

// IsCapReached reports a model call refused because today's spend reached the daily cap.
func IsCapReached(err error) bool { return hasReason(err, ReasonCapReached) }

// IsSpendUnrecorded reports a model call whose spend could not be recorded.
func IsSpendUnrecorded(err error) bool { return hasReason(err, ReasonSpendUnrecorded) }

// Gateway makes every model call: it reads the provider config per call, bounds the call with a deadline and
// keeps one circuit breaker per provider endpoint in memory. Record writes the spend of each call that got an
// HTTP 200 answer, or that timed out or was cancelled by its caller after its request was sent; a non-200 answer
// writes no row. A nil Record refuses every call.
type Gateway struct {
	Source   ConfigSource
	Record   func(ctx context.Context, c SpendCall) error
	HTTP     *http.Client // no fixed timeout: the deadline bounds the call
	Deadline time.Duration
	Now      func() time.Time
	Log      *slog.Logger

	MaxCompletionTokens int // reasoning floor for chat turns

	// Turn-local copies with a pinned Source share the endpoint breakers and lock.
	mu       *sync.Mutex
	breakers map[string]*breaker
}

func NewGateway(src ConfigSource, log *slog.Logger) *Gateway {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	// A followed 307 or 308 would send the request body again, also to another host.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Gateway{Source: src, HTTP: client, Deadline: defaultDeadline, Now: time.Now, Log: log, mu: &sync.Mutex{}, breakers: map[string]*breaker{}}
}

// breaker opens after breakerFailures consecutive counted failures and fails calls at once for breakerOpen.
// It then admits exactly one probe; the probe's result closes or reopens it. gen changes each time the breaker
// opens, so a call admitted before that cannot move it. The zero value is a closed breaker.
type breaker struct {
	mu        sync.Mutex
	fails     int
	openUntil time.Time
	probing   bool
	gen       int
}

// admission is one admitted call: whether it is the half-open probe, and the breaker generation it saw.
type admission struct {
	probe bool
	gen   int
}

// breakerFor returns the breaker of one provider endpoint, creating it on first use.
func (g *Gateway) breakerFor(key string) *breaker {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.breakers[key]
	if b == nil {
		b = &breaker{}
		g.breakers[key] = b
	}
	return b
}

func (b *breaker) admit(now time.Time) (admission, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fails < breakerFailures {
		return admission{gen: b.gen}, true
	}
	if now.Before(b.openUntil) || b.probing {
		return admission{}, false
	}
	b.probing = true
	return admission{probe: true, gen: b.gen}, true
}

// record notes one call result. Only counted failures and successes move the breaker; a probe whose result
// does not count lets the next call probe again. A result from an earlier generation is ignored.
func (b *breaker) record(a admission, ok, counted bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a.probe {
		b.probing = false
	} else if a.gen != b.gen {
		return
	}
	switch {
	case ok && a.probe:
		b.fails, b.openUntil = 0, time.Time{}
	case ok:
		b.fails = 0
	case counted:
		b.fails++
		if a.probe || b.fails >= breakerFailures {
			b.fails, b.openUntil, b.gen = breakerFailures, now.Add(breakerOpen), b.gen+1
		}
	}
}

// chatURL returns the request URL and the provider key, which is the same endpoint without userinfo and query,
// with a lower-case host and without the scheme's default port.
func chatURL(base string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" {
		return "", "", errors.New("invalid base URL")
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1") + "/v1/chat/completions"
	u.RawPath, u.Fragment = "", ""
	full := u.String()
	u.User, u.RawQuery = nil, ""
	u.Host = strings.TrimSuffix(strings.ToLower(u.Host), map[string]string{"https": ":443", "http": ":80"}[u.Scheme])
	return full, u.String(), nil
}

// redact removes the API key, the base URL's username, password and query values (decoded and raw) from a
// provider reply. Longer secrets go first, so a secret that contains a shorter one is never left partly in clear.
func redact(s, full, apiKey string) string {
	secrets := []string{apiKey}
	if u, err := url.Parse(full); err == nil {
		secrets = append(secrets, u.User.Username())
		if p, ok := u.User.Password(); ok {
			secrets = append(secrets, p)
		}
		for _, vs := range u.Query() {
			secrets = append(secrets, vs...)
		}
		for _, kv := range strings.FieldsFunc(u.RawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
			if _, v, ok := strings.Cut(kv, "="); ok {
				secrets = append(secrets, v)
			}
		}
	}
	slices.SortStableFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, v := range secrets {
		if v != "" {
			s = strings.ReplaceAll(s, v, "[redacted]")
		}
	}
	return s
}

// Configured reports whether a Chat request without a model would reach a provider: it reads the same
// per-call config and applies the same not_configured checks as Chat. A failed config read returns its error,
// so a caller can tell a transient read failure apart from a config that has no model.
func (g *Gateway) Configured(ctx context.Context) (bool, error) {
	cfg, err := g.Source(ctx)
	if err != nil {
		return false, err
	}
	if !cfg.Configured || cfg.Model == "" {
		return false, nil
	}
	_, _, err = chatURL(cfg.BaseURL)
	return err == nil, nil
}

// The call site of a typed question, and its output limit without a configured one, as in the engine.
const (
	ChatSite   = "chat"
	ChatTokens = 8192
)

// CopilotCall applies the configured output limit, but at least the engine's chat minimum.
func (g *Gateway) CopilotCall() (string, int) {
	if g.MaxCompletionTokens > 0 {
		return ChatSite, max(2048, g.MaxCompletionTokens)
	}
	return ChatSite, ChatTokens
}

// Chat sends one chat completion request. A request without a model gets the configured model.
// Every return after config resolution names the resolved model and the provider key in the usage.
func (g *Gateway) Chat(ctx context.Context, req map[string]any) (map[string]any, usage, error) {
	return g.Stream(ctx, req, nil)
}

// Stream is Chat that also gives each part of the text to part while the model writes it, before the checks of the
// complete message. It calls part in its own goroutine, and a false result ends the request. A provider that answers
// with plain JSON gives no part. One that refuses the stream with HTTP 400 gets the request once more without it.
func (g *Gateway) Stream(ctx context.Context, req map[string]any, part func(string) bool) (msg map[string]any, u usage, err error) {
	callCtx, cancel := context.WithTimeout(ctx, g.Deadline)
	defer cancel()
	// Error() drops the cause, so a failed config read or a bad base URL is logged here or it would look like an
	// empty config; the sources' errors and chatURL's fixed text carry no config value
	cfg, err := g.Source(callCtx)
	if err != nil || !cfg.Configured {
		if err != nil {
			g.Log.Warn("model config unavailable", "err", err)
		}
		return nil, u, &ModelError{Reason: ReasonNotConfigured, Err: err}
	}
	full, key, err := chatURL(cfg.BaseURL)
	if err != nil {
		g.Log.Warn("model config unavailable", "err", err)
		return nil, u, &ModelError{Reason: ReasonNotConfigured, Err: err}
	}
	defer func() { u.Model, _ = req["model"].(string); u.Provider = key }()
	if m, _ := req["model"].(string); m == "" {
		if cfg.Model == "" {
			return nil, u, &ModelError{Provider: key, Reason: ReasonNotConfigured, Err: errors.New("no model configured")}
		}
		req["model"] = cfg.Model
	}
	// a cap refusal sends nothing, so it never moves the breaker
	if cfg.CapReached {
		return nil, u, &ModelError{Provider: key, Reason: ReasonCapReached}
	}
	if g.Record == nil {
		return nil, u, &ModelError{Provider: key, Reason: ReasonSpendUnrecorded, Err: errors.New("no spend recorder")}
	}
	b := g.breakerFor(key)
	a, ok := b.admit(g.Now())
	if !ok {
		return nil, u, &ModelError{Provider: key, Reason: ReasonBreakerOpen}
	}
	var sent atomic.Bool
	traced := httptrace.WithClientTrace(callCtx, &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
		if i.Err == nil {
			sent.Store(true)
		}
	}})
	msg, u, status, counted, hasUsage, err := g.send(traced, full, key, cfg.APIKey, req, part)
	if part != nil && status == http.StatusBadRequest {
		sent.Store(false) // the refused request is not billed
		msg, u, status, counted, hasUsage, err = g.send(traced, full, key, cfg.APIKey, req, nil)
	}
	// a caller deadline expiry counts like the gateway's own; only the caller's cancellation does not
	b.record(a, err == nil, counted && !errors.Is(ctx.Err(), context.Canceled), g.Now())
	timedOut := err != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded)
	// a sent call whose context ended by deadline or by the caller's cancellation is a generation the
	// provider may still bill
	ended := timedOut || (err != nil && errors.Is(callCtx.Err(), context.Canceled))
	// the provider bills an answered call, and may bill a generation whose context ended after the request was
	// sent; a non-200 status whose body stalled past the deadline is an unbilled error answer
	if status == http.StatusOK || (ended && sent.Load() && status == 0) {
		if rerr := g.spend(ctx, key, req, u, hasUsage && !ended); rerr != nil {
			return nil, usage{}, &ModelError{Provider: key, Reason: ReasonSpendUnrecorded, Err: rerr}
		}
	}
	if err == nil {
		return msg, u, nil
	}
	reason := ReasonProvider
	if timedOut {
		reason = ReasonTimeout
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // url.Error quotes the request URL, which may hold a secret
	}
	if status == http.StatusOK {
		status = 0
	}
	return nil, u, &ModelError{Provider: key, Reason: reason, Status: status, Err: err}
}

// spend records one billed call on a context the caller cannot cancel, so a caller that
// went away after the answer still gets its row. Without usage, or with empty or all-zero usage, the call is
// estimated from the request's completion limit.
func (g *Gateway) spend(ctx context.Context, key string, req map[string]any, u usage, hasUsage bool) error {
	site, runID := CallFrom(ctx)
	model, _ := req["model"].(string)
	c := SpendCall{CallSite: site, Provider: key, Model: model, PromptTokens: int64(u.PromptTokens), CompletionTokens: int64(u.CompletionTokens), RunID: runID}
	if !hasUsage {
		c.PromptTokens, c.CompletionTokens, c.Estimated = 0, maxTokensOf(req), true
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	err := g.Record(rctx, c)
	if err != nil {
		g.Log.Error("model spend unrecorded; the reply is discarded", "callSite", site, "provider", key, "model", model, "err", err)
	}
	return err
}

func maxTokensOf(req map[string]any) int64 {
	limit, ok := req["max_completion_tokens"]
	if !ok {
		limit = req["max_tokens"]
	}
	switch v := limit.(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

// maxReply limits the bytes of a plain reply, of one line of a stream and of the message that a stream makes. The
// complete stream has only the deadline, because the envelopes of its chunks are many times longer than the message.
const maxReply = 4 << 20

type chatUsage struct {
	Prompt     float64 `json:"prompt_tokens"`
	Completion float64 `json:"completion_tokens"`
}

type chatChoice struct {
	Message      map[string]any  `json:"message"`
	FinishReason json.RawMessage `json:"finish_reason"`
}

type chatBody struct {
	Choices []chatChoice `json:"choices"`
	Usage   *chatUsage   `json:"usage"`
}

// startsObject reports a plain JSON reply. The content type does not tell, because some providers name the wrong one.
func startsObject(in *bufio.Reader) bool {
	for {
		next, err := in.Peek(1)
		if err != nil || !bytes.Contains([]byte(" \t\r\n"), next) {
			return err == nil && next[0] == '{'
		}
		_, _ = in.Discard(1)
	}
}

// callPart is one part of a tool call in a stream. The extra fields are those that only the provider knows.
type callPart struct {
	Index    int
	ID, Type string
	Function struct{ Name, Arguments string }

	extra, extraFunction map[string]json.RawMessage
}

func (p *callPart) UnmarshalJSON(data []byte) error {
	type known callPart
	var function struct{ Function map[string]json.RawMessage }
	if err := errors.Join(json.Unmarshal(data, (*known)(p)), json.Unmarshal(data, &p.extra), json.Unmarshal(data, &function)); err != nil {
		return err
	}
	p.extraFunction = function.Function
	for _, name := range []string{"index", "id", "type", "function"} {
		delete(p.extra, name)
	}
	delete(p.extraFunction, "name")
	delete(p.extraFunction, "arguments")
	return nil
}

// readStream collects a stream of chunks to the body of a plain reply and gives each part of the text to part. The
// stream is complete with [DONE] or with a finish reason. counted is that of send, and warn logs an error of the provider.
func readStream(ctx context.Context, in io.Reader, part func(string) bool, warn func([]byte)) (body chatBody, counted bool, err error) {
	type call struct {
		callPart
		arguments        strings.Builder
		fields, function map[string]any // as the next request sends them back
	}
	var content, refusal strings.Builder
	var calls []*call
	var finish json.RawMessage
	role, size, done := "assistant", 0, false
	message := map[string]any{}
	keep := func(to map[string]any, extra map[string]json.RawMessage) {
		for name, value := range extra {
			if string(value) != "null" {
				size += len(name) + len(value)
				to[name] = value
			}
		}
	}
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, maxReply)
	for !done && lines.Scan() {
		data, ok := bytes.CutPrefix(lines.Bytes(), []byte("data:"))
		if data = bytes.TrimSpace(data); !ok || len(data) == 0 {
			continue // a comment, another field or the end of an event
		}
		if done = string(data) == "[DONE]"; done {
			break
		}
		var chunk struct {
			Error   any
			Choices []struct {
				Delta struct {
					Role, Content, Refusal string
					FunctionCall           any        `json:"function_call"`
					ToolCalls              []callPart `json:"tool_calls"`
				}
				FinishReason json.RawMessage `json:"finish_reason"`
			}
			Usage *chatUsage
		}
		if json.Unmarshal(data, &chunk) != nil {
			break // for example a line that the end of the connection cut
		}
		if chunk.Error != nil {
			warn(data)
			return body, false, errors.New("the provider ended the chat reply with an error")
		}
		if chunk.Usage != nil {
			body.Usage = chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		if reason := chunk.Choices[0].FinishReason; reason != nil && string(reason) != "null" {
			finish = reason
		}
		delta := chunk.Choices[0].Delta
		if delta.Role != "" {
			role = delta.Role
		}
		if delta.FunctionCall != nil {
			message["function_call"] = delta.FunctionCall
		}
		size += len(delta.Content) + len(delta.Refusal)
		refusal.WriteString(delta.Refusal)
		content.WriteString(delta.Content)
		for _, p := range delta.ToolCalls {
			// another id is another call, also from a provider that gives each call the same index or none
			at := len(calls) - 1
			for at >= 0 && (calls[at].Index != p.Index || (p.ID != "" && p.ID != calls[at].ID)) {
				at--
			}
			if at < 0 {
				at, calls = len(calls), append(calls, &call{callPart: p, fields: map[string]any{}, function: map[string]any{}})
				size += 1 << 10 // so that calls without arguments have a limit too
			}
			size += len(p.ID) + len(p.Function.Name) + len(p.Function.Arguments)
			calls[at].arguments.WriteString(p.Function.Arguments)
			keep(calls[at].fields, p.extra)
			keep(calls[at].function, p.extraFunction)
		}
		if size > maxReply {
			return body, false, errors.New("the chat reply is too long")
		}
		if delta.Content != "" && !part(delta.Content) {
			return body, false, context.Canceled
		}
	}
	if err := lines.Err(); err != nil && !done && (finish == nil || errors.Is(ctx.Err(), context.Canceled)) {
		return body, !errors.Is(err, bufio.ErrTooLong), err
	}
	if !done && finish == nil {
		return body, false, errors.New("the chat reply is broken or ended early")
	}
	message["role"] = role
	if content.Len() > 0 {
		message["content"] = content.String()
	}
	if refusal.Len() > 0 {
		message["refusal"] = refusal.String()
	}
	slices.SortStableFunc(calls, func(a, b *call) int { return a.Index - b.Index })
	var list []any
	for _, c := range calls {
		c.function["name"], c.function["arguments"] = c.Function.Name, c.arguments.String()
		c.fields["id"], c.fields["type"], c.fields["function"] = c.ID, cmp.Or(c.Type, "function"), c.function
		list = append(list, c.fields)
	}
	if list != nil {
		message["tool_calls"] = list
	}
	body.Choices = []chatChoice{{Message: message, FinishReason: finish}}
	return body, false, nil
}

// send makes the HTTP request. counted reports a failure the breaker counts: a transport error, a deadline
// expiry, HTTP 429 or 5xx. hasUsage reports a 200 reply that carried usage. The clipped reply body goes only
// to the log, with the key redacted. With part, it asks for a stream.
func (g *Gateway) send(ctx context.Context, full, key, apiKey string, req map[string]any, part func(string) bool) (map[string]any, usage, int, bool, bool, error) {
	var u usage
	if part != nil {
		req = maps.Clone(req)
		req["stream"], req["stream_options"] = true, map[string]any{"include_usage": true}
	}
	b, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, full, bytes.NewReader(b))
	if err != nil {
		return nil, u, 0, false, false, err
	}
	hr.Header.Set("Authorization", "Bearer "+apiKey)
	hr.Header.Set("Content-Type", "application/json")
	resp, err := g.HTTP.Do(hr)
	if err != nil {
		return nil, u, 0, true, false, err
	}
	defer resp.Body.Close()
	warn := func(raw []byte) {
		g.Log.Warn("model provider error", "provider", key, "status", resp.StatusCode, "body", clip(redact(string(raw), full, apiKey), 200))
	}
	var body chatBody
	in := bufio.NewReader(resp.Body)
	if part != nil && resp.StatusCode == http.StatusOK && !startsObject(in) {
		var counted bool
		if body, counted, err = readStream(ctx, in, part, warn); err != nil {
			return nil, u, resp.StatusCode, counted, false, err
		}
	} else {
		raw, err := io.ReadAll(io.LimitReader(in, maxReply))
		if err != nil {
			return nil, u, resp.StatusCode, true, false, err
		}
		if resp.StatusCode != http.StatusOK {
			warn(raw)
			return nil, u, resp.StatusCode, resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, false, fmt.Errorf("http %d", resp.StatusCode)
		}
		if err := json.Unmarshal(raw, &body); err != nil || len(body.Choices) == 0 {
			return nil, u, resp.StatusCode, false, false, errors.New("the provider returned no choices")
		}
	}
	// empty or all-zero usage tells nothing about the bill, so it is estimated like missing usage
	hasUsage := body.Usage != nil && (body.Usage.Prompt != 0 || body.Usage.Completion != 0)
	if hasUsage {
		u.PromptTokens, u.CompletionTokens = body.Usage.Prompt, body.Usage.Completion
	}
	choice := body.Choices[0]
	if site, _ := CallFrom(ctx); site == ChatSite && choice.FinishReason != nil {
		var reason string
		if err := json.Unmarshal(choice.FinishReason, &reason); err != nil {
			return nil, u, resp.StatusCode, false, hasUsage, errors.New("invalid chat finish reason")
		}
		calls, _ := choice.Message["tool_calls"].([]any)
		switch reason {
		case "stop":
			if len(calls) != 0 {
				return nil, u, resp.StatusCode, false, hasUsage, errors.New("chat reply stopped with pending tool calls")
			}
		case "length":
			return nil, u, resp.StatusCode, false, hasUsage, errors.New("chat reply reached the token limit")
		case "content_filter":
			return nil, u, resp.StatusCode, false, hasUsage, errors.New("chat reply was filtered")
		case "tool_calls":
			if len(calls) == 0 {
				return nil, u, resp.StatusCode, false, hasUsage, errors.New("chat reply requested tools without any calls")
			}
		default:
			return nil, u, resp.StatusCode, false, hasUsage, errors.New("unexpected chat finish reason")
		}
	}
	return choice.Message, u, resp.StatusCode, false, hasUsage, nil
}
