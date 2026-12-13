package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/chat"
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
	b.Message = strings.TrimSpace(b.Message)
	_, zoneErr := time.LoadLocation(b.TZ)
	if b.Message == "" || len(utf16.Encode([]rune(b.Message))) > 4000 ||
		checkScope(b.Instrument, b.Granularity) != nil || b.TZ == "" || zoneErr != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid message, view or time zone"})
		return
	}

	ctx, d := r.Context(), s.st.DB
	var key, title string
	var history []chatMsg
	if b.ThreadID != nil {
		key = *b.ThreadID
		thread, err := chat.GetThread(ctx, d, key)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 404, map[string]string{"error": "unknown thread"})
			return
		}
		if err != nil {
			s.fail500(w, err)
			return
		}
		if (thread.Instrument != nil && *thread.Instrument != b.Instrument) ||
			(thread.Granularity != nil && *thread.Granularity != b.Granularity) {
			writeJSON(w, 409, map[string]string{"error": "thread belongs to another view"})
			return
		}
		rows, err := chat.RecentMessages(ctx, d, key, 12)
		if err != nil {
			s.fail500(w, err)
			return
		}
		for _, m := range rows {
			history = append(history, chatMsg{Role: m.Role, Content: m.Content})
		}
	} else {
		title = fmt.Sprintf("%.48s", b.Message)
		var err error
		key, err = chat.CreateThread(ctx, d, title, b.Instrument, b.Granularity)
		if err != nil {
			s.fail500(w, err)
			return
		}
	}
	user, err := chat.AppendMessage(ctx, d, key, "user", b.Message, nil)
	if err != nil {
		s.fail500(w, err)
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
		"history": history, "question": b.Message,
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
