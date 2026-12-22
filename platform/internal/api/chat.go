package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/memory"
)

const turnSystem = "You are the market-signals trading copilot. Give brief analysis, never execute orders. Use the supplied view and conversation history to answer the question. Market timestamps are in the trader's zone. Compare stored bars with now before describing current prices. Do not invent missing market data. Trader memories are advisory only. You cannot watch the market or save an alert rule. Only the operator can create a rule, in the console."

// Use only the requested chart's completed bars. Never wait for a live tail or send raw signal reasons.
func (s *Server) chatMarket(ctx context.Context, symbol, gran string, zone *time.Location) (map[string]any, error) {
	local := func(at time.Time) string { return at.In(zone).Format(time.RFC3339) }
	duration, _ := domain.GranularityDuration(gran) // validated by checkScope
	day := int(24*time.Hour/duration) + 1
	cs, err := marketdata.Recent(ctx, s.st.DB, symbol, gran, max(400, day))
	if err != nil {
		return nil, err
	}
	rows, err := alert.RecentSignals(ctx, s.st.DB, symbol, gran, 10)
	if err != nil {
		return nil, err
	}
	signals := make([]liveSignal, len(rows))
	flip := ""
	for i, r := range rows {
		signals[i] = liveSignal{Time: local(r.Time), Granularity: gran, Kind: r.Kind, Signal: r.Signal, Price: r.Price, Verdict: r.Verdict}
		if flip == "" && r.Kind == "supertrend-flip" {
			flip = r.Signal
		}
	}
	bars := indicatorBars(cs)
	axis := indicator.AxisSnapshot(bars, symbol, gran, flip)
	for i := range bars {
		bars[i].Time = local(cs[i].Time)
	}
	if axis != nil {
		axis.At = bars[len(bars)-1].Time
	}
	// Quote compares against the first supplied bar. Gaps can span a weekend.
	first := 0
	for first < len(cs) && cs[len(cs)-1].Time.Sub(cs[first].Time) > 24*time.Hour {
		first++
	}
	quote := indicator.Quote(bars[first:])
	if quote != nil && cs[len(cs)-1].Time.Sub(cs[first].Time) != 24*time.Hour {
		quote.Change24hPct = nil
	}
	rules, err := memory.Context(ctx, s.st.DB)
	if err != nil {
		return nil, err
	}
	return map[string]any{"now": local(time.Now()), "quote": quote, "candles": bars[max(0, len(bars)-24):],
		"signals": signals, "axisGate": axis, "traderMemories": rules}, nil
}

func matchesView(t chat.Thread, instrument, granularity string) bool {
	if t.Instrument == nil || t.Granularity == nil {
		return t.Instrument == nil && t.Granularity == nil
	}
	return *t.Instrument == instrument && *t.Granularity == granularity
}

func (s *Server) chatHistory(w http.ResponseWriter, r *http.Request) {
	ctx, d := r.Context(), s.st.DB
	q := r.URL.Query()
	instrument, granularity := q.Get("instrument"), q.Get("granularity")
	if checkScope(instrument, granularity) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid view"})
		return
	}
	key := r.PathValue("thread")
	if key == "" {
		list, err := chat.Threads(ctx, d, instrument, granularity)
		if err != nil {
			s.fail500(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"threads": list})
		return
	}
	t, err := chat.GetThread(ctx, d, key)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, 404, map[string]string{"error": "unknown thread"})
	case err != nil:
		s.fail500(w, err)
	case !matchesView(t, instrument, granularity):
		writeJSON(w, 409, map[string]string{"error": "thread belongs to another view"})
	default:
		messages, err := chat.Messages(ctx, d, key)
		if err != nil {
			s.fail500(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"messages": messages})
	}
}

func (s *Server) chatDelete(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	instrument, granularity := q.Get("instrument"), q.Get("granularity")
	if err != nil || len(q["instrument"]) != 1 || len(q["granularity"]) != 1 || checkScope(instrument, granularity) != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid view"})
		return
	}
	err = chat.DeleteThread(r.Context(), s.st.DB, r.PathValue("thread"), instrument, granularity)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, 404, map[string]string{"error": "conversation not found in this view"})
	case err != nil:
		s.fail500(w, err)
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func decodeChat(w http.ResponseWriter, r *http.Request, body any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(body) != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "invalid chat request"})
		return false
	}
	return true
}

type confirmation struct {
	ID, ThreadID, Instrument, Granularity string
}

const proposalTTL = 15 * time.Minute

type pendingProposal struct {
	chat.MemoryProposal
	user      string
	expiresAt time.Time
}

func (s *Server) chatConfirm(w http.ResponseWriter, r *http.Request) {
	var key confirmation
	if !decodeChat(w, r, &key) {
		return
	}
	// Consume atomically before saving. Neither a retry nor a concurrent click can save twice.
	value, _ := s.proposals.LoadAndDelete(key)
	p, ok := value.(pendingProposal)
	if !ok || !s.proposalNow().Before(p.expiresAt) {
		writeJSON(w, 404, map[string]string{"error": "unknown or expired proposal"})
		return
	}
	saved, err := p.Confirm(r.Context(), s.st.DB, key.ThreadID, p.user)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "unknown or expired proposal"})
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, 200, saved)
}

func (s *Server) chatTurn(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Message, Instrument, Granularity, TZ string
		ThreadID                             *string
	}
	if !decodeChat(w, r, &b) {
		return
	}
	question, ok := chat.Question(b.Message)
	zone, zoneErr := time.LoadLocation(b.TZ)
	if !ok || checkScope(b.Instrument, b.Granularity) != nil || b.TZ == "" || zoneErr != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid message, view or time zone"})
		return
	}

	ctx, d := r.Context(), s.st.DB
	model, err := s.cfg.ChatModel(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Chat unavailable. Check the selected provider and spending cap. Restart the API after changing model prices."})
		return
	}
	var key, title, user string
	var history []chatMsg
	unknown := errors.New("unknown thread")
	conflict := errors.New("thread belongs to another view")
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		var err error
		if b.ThreadID == nil {
			title = fmt.Sprintf("%.48s", question)
			key, err = chat.CreateThread(ctx, tx, title, b.Instrument, b.Granularity)
			if err != nil {
				return err
			}
		} else {
			key = *b.ThreadID
			thread, err := chat.GetThread(ctx, tx, key)
			if errors.Is(err, sql.ErrNoRows) {
				return unknown
			}
			if err != nil {
				return err
			}
			if !matchesView(thread, b.Instrument, b.Granularity) {
				return conflict
			}
			rows, err := chat.RecentMessages(ctx, tx, key, 12)
			if err != nil {
				return err
			}
			for _, m := range rows {
				history = append(history, chatMsg{Role: m.Role, Content: m.Content})
			}
		}
		user, err = chat.AppendMessage(ctx, tx, key, "user", question, nil)
		return err
	})
	if err != nil {
		switch err {
		case unknown:
			writeJSON(w, 404, map[string]string{"error": unknown.Error()})
		case conflict:
			writeJSON(w, 409, map[string]string{"error": conflict.Error()})
		default:
			s.fail500(w, err)
		}
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	var streamErr error
	send := func(event any) error {
		data, _ := json.Marshal(event)
		if _, streamErr = fmt.Fprintf(w, "data: %s\n\n", data); streamErr == nil {
			streamErr = controller.Flush()
		}
		return streamErr
	}
	if b.ThreadID == nil && send(map[string]string{"type": "thread", "id": key, "title": title}) != nil {
		return
	}
	if send(map[string]string{"type": "turn", "id": user}) != nil {
		return
	}

	market, err := s.chatMarket(ctx, b.Instrument, b.Granularity, zone)
	if err != nil {
		send(map[string]string{"type": "error", "error": "chat failed"})
		return
	}
	market["view"] = map[string]string{"instrument": b.Instrument, "granularity": b.Granularity, "traderTimezone": b.TZ}
	market["history"], market["question"] = history, question
	input, err := json.Marshal(market)
	if err != nil {
		send(map[string]string{"type": "error", "error": "chat failed"})
		return
	}
	tools := *s.cfg.ChatTools
	tools.Prediction = &s.gw.Predictions
	tools.DB, tools.Proposals, tools.Rules = d, nil, nil
	tools.Progress = func(name, state string) error {
		return send(map[string]string{"type": "tool", "name": name, "state": state})
	}
	tools.View = chat.Thread{Instrument: &b.Instrument, Granularity: &b.Granularity}
	steps := chat.ModelSteps(model, &tools, turnSystem, string(input))
	err = chat.StreamReply(ctx, d, key, user, steps, func(e chat.Event) error {
		if e.Type == "delta" {
			return send(map[string]string{"type": e.Type, "text": e.Text})
		}
		// Keep tokens local until the final frame flushes successfully.
		tokens := make([]confirmation, len(tools.Proposals))
		for i, p := range tools.Proposals {
			token := confirmation{rand.Text(), key, b.Instrument, b.Granularity}
			tokens[i] = token
			if err := send(map[string]string{"type": "memory", "id": token.ID, "content": p.Content, "weight": strconv.Itoa(p.Weight)}); err != nil {
				return err
			}
		}
		for _, draft := range tools.Rules {
			if err := send(struct {
				Type string `json:"type"`
				chat.RuleDraft
			}{"rule", draft}); err != nil {
				return err
			}
		}
		if err := send(map[string]string{"type": e.Type, "reply": e.Reply}); err != nil {
			return err
		}
		for i, token := range tokens {
			s.proposals.Store(token, pendingProposal{tools.Proposals[i], user, s.proposalNow().Add(proposalTTL)})
			time.AfterFunc(proposalTTL, func() { s.proposals.Delete(token) })
		}
		return nil
	})
	if err != nil && streamErr == nil && ctx.Err() == nil {
		send(map[string]string{"type": "error", "error": "chat failed"})
	}
}
