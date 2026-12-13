package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
)

// The console prompt expects full market context and a generated title.
const turnSystem = "You are the market-signals trading copilot. Give brief analysis, never execute orders. Use the supplied view and conversation history to answer the question. Do not invent missing market data."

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
	_, zoneErr := time.LoadLocation(b.TZ)
	if !ok || checkScope(b.Instrument, b.Granularity) != nil || b.TZ == "" || zoneErr != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid message, view or time zone"})
		return
	}

	ctx, d := r.Context(), s.st.DB
	var key, title, user string
	var history []chatMsg
	unknown := errors.New("unknown thread")
	conflict := errors.New("thread belongs to another view")
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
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

	input, _ := json.Marshal(map[string]any{
		"view":    map[string]string{"instrument": b.Instrument, "granularity": b.Granularity, "traderTimezone": b.TZ},
		"history": history, "question": question,
	})
	tools := *s.cfg.ChatTools
	tools.DB, tools.Proposals = d, nil
	tools.View = chat.Thread{Instrument: &b.Instrument, Granularity: &b.Granularity}
	steps := chat.ModelSteps(s.cfg.ChatModel, &tools, turnSystem, string(input))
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
