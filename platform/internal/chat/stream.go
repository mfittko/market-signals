package chat

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"iter"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
)

type Event struct {
	Type  string
	Text  string
	Reply string
}

// A Step runs one model round or tool call. It must honor ctx, yield only
// text of the model, report incomplete streams as errors and stop on false.
type Step func(context.Context) iter.Seq2[string, error]

// StreamReply dispatches steps synchronously. The iterator must defer work
// to each Step. The reply is the text of the last step, because text before
// a tool call is no answer. A deleted user message supersedes the reply
// (sql.ErrNoRows). If sending done fails, the reply is already stored.
func StreamReply(ctx context.Context, d *sql.DB, thread, user string, steps iter.Seq[Step], send func(Event) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var reply strings.Builder
	for step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		reply.Reset()
		for text, err := range step(ctx) {
			if err != nil {
				cancel()
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := send(Event{Type: "delta", Text: text}); err != nil {
				cancel()
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			reply.WriteString(text)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if reply.Len() == 0 {
		return errors.New("empty chat reply")
	}
	// Check the original user row in the same statement as the insert.
	var key string
	err := d.QueryRowContext(ctx, `INSERT INTO chat_messages (source_key,thread_key,role,content,created_at)
		SELECT ?,thread_key,'assistant',?,? FROM chat_messages
		WHERE source_key=? AND thread_key=? AND role='user' RETURNING source_key`,
		"go:message:"+rand.Text(), reply.String(), db.TS(time.Now()), user, thread).Scan(&key)
	if err != nil {
		return err
	}
	return send(Event{Type: "done", Reply: reply.String()})
}
