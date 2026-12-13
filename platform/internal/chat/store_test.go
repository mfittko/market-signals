package chat

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestChatStorage(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	key, err := CreateThread(ctx, d, "Oil", "WTICO/USD", "M5")
	if err != nil || !strings.HasPrefix(key, "go:thread:") {
		t.Fatalf("create thread: %q %v", key, err)
	}
	thread, err := GetThread(ctx, d, key)
	if err != nil || thread.Title != "Oil" || thread.Instrument == nil || *thread.Instrument != "WTICO/USD" ||
		thread.Granularity == nil || *thread.Granularity != "M5" || thread.CreatedAt.IsZero() {
		t.Fatalf("thread: %+v %v", thread, err)
	}
	data := `{"price":80}`
	user, err := AppendMessage(ctx, d, key, "user", "price?", &data)
	if err != nil || !strings.HasPrefix(user, "go:message:") {
		t.Fatalf("append user: %q %v", user, err)
	}
	reply, err := AppendMessage(ctx, d, key, "assistant", "80", nil)
	if err != nil || reply == user {
		t.Fatalf("append reply: %q %v", reply, err)
	}
	msg, err := Messages(ctx, d, key)
	if err != nil || len(msg) != 2 || msg[0].Key != user || msg[0].Role != "user" || msg[0].Content != "price?" ||
		msg[0].Context == nil || *msg[0].Context != data || msg[0].CreatedAt.IsZero() ||
		msg[1].Key != reply || msg[1].Role != "assistant" || msg[1].Content != "80" || msg[1].Context != nil {
		t.Fatalf("history: %+v %v", msg, err)
	}
	if _, err := GetThread(ctx, d, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing thread: %v", err)
	}
	if _, err := AppendMessage(ctx, d, "missing", "user", "orphan", nil); err == nil {
		t.Fatal("accepted orphan message")
	}
	bad := "invalid JSON"
	if _, err := AppendMessage(ctx, d, key, "user", "bad", &bad); err == nil {
		t.Fatal("accepted malformed context")
	}
	if msg, err := Messages(ctx, d, "missing"); err != nil || msg == nil || len(msg) != 0 {
		t.Fatalf("empty history: %+v %v", msg, err)
	}
}

func TestRecentMessages(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	key, err := CreateThread(ctx, d, "Oil", "WTICO/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"go:message:z", "message:10", "message:2", "go:message:a"} {
		if _, err := d.Exec(`INSERT INTO chat_messages (source_key,thread_key,role,content,created_at)
			VALUES (?,?,'user','test','2026-01-01T00:00:00.000000Z')`, id, key); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := RecentMessages(ctx, d, key, 3)
	if err != nil || len(rows) != 3 || rows[0].Key != "message:10" || rows[1].Key != "go:message:z" || rows[2].Key != "go:message:a" {
		t.Fatal(rows, err)
	}
}

func TestMessagesReturnsReadErrors(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	if _, err := d.Exec("DROP TABLE chat_messages"); err != nil {
		t.Fatal(err)
	}
	if _, err := Messages(ctx, d, "missing"); err == nil {
		t.Fatal("ignored query error")
	}
	if _, err := d.Exec(`CREATE TABLE chat_messages AS SELECT 'a' source_key, 'x' thread_key, NULL role,
		'text' content, NULL context, 'bad' created_at`); err != nil {
		t.Fatal(err)
	}
	if _, err := Messages(ctx, d, "x"); err == nil {
		t.Fatal("ignored scan error")
	}
}
