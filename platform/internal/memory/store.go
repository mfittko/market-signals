// Package memory stores trader standing rules and builds advisory prompt context.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/db"
)

type Saved struct {
	ID      int64  `json:"id"`
	Content string `json:"content"`
	Weight  int    `json:"weight"`
	Source  string `json:"source"`
}

type Rule struct {
	Saved
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Archived  int    `json:"archived"`
}

type Listing struct {
	Active        []Rule `json:"memories"`
	ArchivedCount int    `json:"archivedCount"`
}

var (
	ErrContent = errors.New("content must be 1-500 chars")
	ErrWeight  = errors.New("weight must be an integer 1-5")
	ErrSource  = errors.New("source must be chat|manual")
	ErrUnknown = errors.New("unknown memory")
)

func units(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func normalize(content string) (string, error) {
	// JavaScript whitespace includes BOM and excludes NEXT LINE.
	fields := strings.FieldsFunc(content, func(r rune) bool {
		return r == 0xfeff || (r != 0x85 && unicode.IsSpace(r))
	})
	s := strings.Join(fields, " ")
	if s == "" || units(s) > 500 {
		return "", ErrContent
	}
	return s, nil
}

func validate(m *Saved) error {
	content, err := normalize(m.Content)
	if err != nil {
		return err
	}
	m.Content = content
	if m.Weight < 1 || m.Weight > 5 {
		return ErrWeight
	}
	if m.Source != "chat" && m.Source != "manual" {
		return ErrSource
	}
	return nil
}

// Prepare returns the normalized rule for review without saving it.
func Prepare(content string, weight *int, source *string) (Saved, error) {
	m := Saved{Content: content, Weight: 3, Source: "chat"}
	if weight != nil {
		m.Weight = *weight
	}
	if source != nil {
		m.Source = *source
	}
	if err := validate(&m); err != nil {
		return Saved{}, err
	}
	return m, nil
}

func Save(ctx context.Context, d *sql.DB, content string, weight *int, source *string) (Saved, error) {
	var m Saved
	err := db.Write(ctx, d, func(tx *sql.Tx) error {
		var err error
		m, err = SaveTx(ctx, tx, content, weight, source)
		return err
	})
	return m, err
}

func SaveTx(ctx context.Context, tx *sql.Tx, content string, weight *int, source *string) (Saved, error) {
	m, err := Prepare(content, weight, source)
	if err != nil {
		return Saved{}, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO standing_rules(source_key,content,weight,source,archived,created_at,updated_at)
		VALUES('local:' || hex(randomblob(16)),$1,$2,$3,0,$4,$4) RETURNING id`,
		m.Content, m.Weight, m.Source, db.TS(time.Now())).Scan(&m.ID)
	return m, err
}

func Reweight(ctx context.Context, d *sql.DB, id int64, weight int) error {
	if weight < 1 || weight > 5 {
		return ErrWeight
	}
	return update(ctx, d, id, "weight", weight)
}

func Edit(ctx context.Context, d *sql.DB, id int64, content string) (string, error) {
	s, err := normalize(content)
	if err != nil {
		return "", err
	}
	return s, update(ctx, d, id, "content", s)
}

func Archive(ctx context.Context, d *sql.DB, id int64) error {
	return update(ctx, d, id, "archived", 1)
}

func update(ctx context.Context, d *sql.DB, id int64, column string, value any) error {
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "UPDATE standing_rules SET "+column+"=$1, updated_at=$2 WHERE id=$3 RETURNING id",
			value, db.TS(time.Now()), id).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknown
		}
		return err
	})
}

func List(ctx context.Context, d *sql.DB) (Listing, error) {
	rows, err := d.QueryContext(ctx, `SELECT id,content,weight,source,created_at,updated_at,archived FROM standing_rules
		ORDER BY weight DESC, updated_at DESC, id`)
	if err != nil {
		return Listing{}, err
	}
	defer rows.Close()
	out := Listing{Active: []Rule{}}
	const iso = "2006-01-02T15:04:05.000Z"
	for rows.Next() {
		var m Rule
		var created, updated time.Time
		if err := rows.Scan(&m.ID, &m.Content, &m.Weight, &m.Source, &created, &updated, &m.Archived); err != nil {
			return Listing{}, err
		}
		if m.Archived != 0 {
			out.ArchivedCount++
			continue
		}
		m.CreatedAt, m.UpdatedAt = created.Format(iso), updated.Format(iso)
		out.Active = append(out.Active, m)
	}
	return out, rows.Err()
}

// Context returns the empty string when the caller should omit the block.
func Context(ctx context.Context, d *sql.DB) (string, error) {
	list, err := List(ctx, d)
	if err != nil {
		return "", err
	}
	var lines []string
	remaining := 1200
	for _, m := range list.Active {
		line := fmt.Sprintf("- [w%d] %s", m.Weight, m.Content)
		remaining -= units(line)
		if remaining < 0 {
			break
		}
		lines = append(lines, line)
		remaining-- // newline before the next line
	}
	return strings.Join(lines, "\n"), nil
}
