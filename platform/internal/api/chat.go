package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/memory"
)

const turnSystem = "You are the market-signals trading copilot. Give brief analysis, never execute orders. Use the supplied view and conversation history to answer the question. Market timestamps are in the trader's zone. Compare stored bars with now before describing current prices. Do not invent missing market data. Trader memories are advisory only."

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

func (s *Server) chatTurn(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Message, Instrument, Granularity, TZ string
		ThreadID                             *string
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&b) != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "invalid chat request"})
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
			if (thread.Instrument != nil && *thread.Instrument != b.Instrument) ||
				(thread.Granularity != nil && *thread.Granularity != b.Granularity) {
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
	send := func(event map[string]string) error {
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
	tools.DB, tools.Proposals = d, nil
	tools.View = chat.Thread{Instrument: &b.Instrument, Granularity: &b.Granularity}
	steps := chat.ModelSteps(model, &tools, turnSystem, string(input))
	err = chat.StreamReply(ctx, d, key, user, steps, func(e chat.Event) error {
		if e.Type == "delta" {
			return send(map[string]string{"type": e.Type, "text": e.Text})
		}
		return send(map[string]string{"type": e.Type, "reply": e.Reply})
	})
	if err != nil && streamErr == nil && ctx.Err() == nil {
		send(map[string]string{"type": "error", "error": "chat failed"})
	}
}
