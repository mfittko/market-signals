package chat

import (
	"context"
	"database/sql"
	"errors"
	"iter"
	"strings"
)

type Event struct {
	Type  string
	Text  string
	Reply string
}

// StreamReply forwards each delta synchronously. The source must yield an error
// on an incomplete stream. If sending done fails, the reply is already stored.
func StreamReply(ctx context.Context, d *sql.DB, thread string, source func(context.Context) iter.Seq2[string, error], send func(Event) error) error {
	var reply strings.Builder
	for text, err := range source(ctx) {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := send(Event{Type: "delta", Text: text}); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		reply.WriteString(text)
	}
	if reply.Len() == 0 {
		return errors.New("empty chat reply")
	}
	if _, err := AppendMessage(ctx, d, thread, "assistant", reply.String(), nil); err != nil {
		return err
	}
	return send(Event{Type: "done", Reply: reply.String()})
}
