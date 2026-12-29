package chat

import (
	"context"
	"crypto/rand"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/db"
)

type Thread struct {
	Title                   string
	Instrument, Granularity *string
	CreatedAt               time.Time
}

type Message struct {
	Key       string    `json:"id"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Context   *string   `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

type Summary struct {
	Key         string    `json:"id"`
	Title       string    `json:"title"`
	Instrument  *string   `json:"instrument"`
	Granularity *string   `json:"granularity"`
	CreatedAt   time.Time `json:"created_at"`
	Messages    int       `json:"messages"`
	Deletable   bool      `json:"deletable"`
}

// Every native conversation, and an imported one only with its full chart.
const deletable = `(source_key LIKE 'go:thread:%' OR (instrument IS NOT NULL AND granularity IS NOT NULL))`

func Threads(ctx context.Context, d *sql.DB) ([]Summary, error) {
	rows, err := d.QueryContext(ctx, `SELECT source_key,title,instrument,granularity,created_at,
		(SELECT count(*) FROM chat_messages WHERE thread_key=t.source_key),`+deletable+`
		FROM chat_threads t ORDER BY created_at DESC,rowid DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Summary{}
	for rows.Next() {
		var item Summary
		if err := rows.Scan(&item.Key, &item.Title, &item.Instrument, &item.Granularity, &item.CreatedAt, &item.Messages, &item.Deletable); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// The foreign key cascades to this thread's messages.
func DeleteThread(ctx context.Context, d *sql.DB, key string) error {
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `DELETE FROM chat_threads WHERE source_key=? AND `+deletable+` RETURNING source_key`, key).Scan(&key)
	})
}

// Question matches JavaScript trim and string length before storage.
func Question(raw string) (string, bool) {
	text := strings.TrimFunc(raw, jsSpace)
	return text, text != "" && len(utf16.Encode([]rune(text))) <= 4000
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Native keys stay disjoint from the importer's thread:<id> and message:<id>.
// An empty instrument and granularity are stored as NULL.
func CreateThread(ctx context.Context, d querier, title, instrument, granularity string) (string, error) {
	var key string
	err := d.QueryRowContext(ctx, `INSERT INTO chat_threads (source_key,title,instrument,granularity,created_at)
		VALUES (?,?,NULLIF(?,''),NULLIF(?,''),?) RETURNING source_key`,
		"go:thread:"+rand.Text(), title, instrument, granularity, db.TS(time.Now())).Scan(&key)
	return key, err
}

func GetThread(ctx context.Context, d querier, key string) (Thread, error) {
	var t Thread
	err := d.QueryRowContext(ctx, `SELECT title,instrument,granularity,created_at FROM chat_threads WHERE source_key=?`, key).
		Scan(&t.Title, &t.Instrument, &t.Granularity, &t.CreatedAt)
	return t, err
}

func AppendMessage(ctx context.Context, d querier, thread, role, content string, metadata *string) (string, error) {
	var key string
	err := d.QueryRowContext(ctx, `INSERT INTO chat_messages (source_key,thread_key,role,content,context,created_at)
		VALUES (?,?,?,?,?,?) RETURNING source_key`,
		"go:message:"+rand.Text(), thread, role, content, metadata, db.TS(time.Now())).Scan(&key)
	return key, err
}

func Messages(ctx context.Context, d *sql.DB, thread string) ([]Message, error) {
	return RecentMessages(ctx, d, thread, -1)
}

// RecentMessages returns the last limit messages in conversation order.
// SQLite treats a negative limit as unbounded.
func RecentMessages(ctx context.Context, d querier, thread string, limit int) ([]Message, error) {
	// Match Node's numeric ID order for imported history, then native append order.
	rows, err := d.QueryContext(ctx, `SELECT source_key,role,content,context,created_at FROM chat_messages
		WHERE thread_key=? ORDER BY CASE WHEN source_key LIKE 'message:%'
			THEN CAST(substr(source_key,9) AS INTEGER) END DESC NULLS FIRST, rowid DESC LIMIT ?`, thread, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.Key, &m.Role, &m.Content, &m.Context, &m.CreatedAt); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	slices.Reverse(messages)
	return messages, rows.Err()
}
