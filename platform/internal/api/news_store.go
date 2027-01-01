package api

import (
	"context"
	"database/sql"
	"regexp"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// newsItem is one headline in the shape the instrument news route answers.
type newsItem struct {
	Title      string   `json:"title"`
	Source     string   `json:"source"`
	Provider   *string  `json:"provider"`
	Time       string   `json:"time"`
	Tone       *float64 `json:"tone"`
	Escalation bool     `json:"escalation"`
	URL        *string  `json:"url"`
}

// jsSpace is the whitespace set of JavaScript's trim() and \s, which differs from Go's \s and strings.TrimSpace.
const jsSpace = `\t\n\x{0B}\f\r \x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

// webURLPattern is the engine's url test, /^https?:\/\/\S+$/i on the trimmed url. The scheme letters are listed
// because Go's (?i) also folds s to the long s, which JavaScript does not.
var webURLPattern = regexp.MustCompile(`^[` + jsSpace + `]*([hH][tT][tT][pP][sS]?://[^` + jsSpace + `]+)[` + jsSpace + `]*$`)

// webURL returns the trimmed url when the engine would hand it to the browser, otherwise nil.
func webURL(raw string) *string {
	m := webURLPattern.FindStringSubmatch(raw)
	if m == nil {
		return nil
	}
	return &m[1]
}

// storedNews returns the newest limit dated headlines of symbol from the last hours in the Go store.
func (s *Server) storedNews(ctx context.Context, symbol string, hours, limit int) ([]newsItem, error) {
	return readNews(ctx, s.st.DB, symbol, time.Now().Add(-time.Duration(hours)*time.Hour), time.Time{}, limit)
}

func paperNews(ctx context.Context, d *sql.DB, symbol string, capturedAt time.Time) (any, error) {
	items, err := readNews(ctx, d, symbol, capturedAt.Add(-24*time.Hour), capturedAt, 5)
	if err != nil {
		return nil, err
	}
	return sentinelContext(ctx, d, items)
}

func readNews(ctx context.Context, d *sql.DB, symbol string, since, through time.Time, limit int) ([]newsItem, error) {
	query := `SELECT title, source, provider, time, url, tone, escalation FROM news
		WHERE instrument = ? AND time IS NOT NULL AND time >= ?`
	args := []any{symbol, db.TS(since)}
	if through.IsZero() {
		query += " ORDER BY time DESC, url LIMIT ?"
	} else {
		query += " AND time <= ? AND fetched_at <= ? ORDER BY time DESC, url LIMIT ?"
		args = append(args, db.TS(through), db.TS(through))
	}
	rows, err := d.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []newsItem{}
	for rows.Next() {
		var it newsItem
		var provider sql.NullString
		var tm time.Time
		var url string
		var tone sql.NullFloat64
		if err := rows.Scan(&it.Title, &it.Source, &provider, &tm, &url, &tone, &it.Escalation); err != nil {
			return nil, err
		}
		it.Time = tm.UTC().Format("2006-01-02T15:04:05.000Z")
		if provider.Valid {
			it.Provider = &provider.String
		}
		if tone.Valid {
			it.Tone = &tone.Float64
		}
		it.URL = webURL(url)
		items = append(items, it)
	}
	return items, rows.Err()
}

// newsContext is the sentinel block the bot sees, in the shape of the engine's newsContextFor: the newest 5
// headlines of the last 24 hours. It returns a literal nil without rows or when the store or the settings do not
// read, so the snapshot has no sentinel key. A headline carries its provider only when the sentinelSourceFootnotes
// setting is on (absent, true or "1") and the provider is not empty.
func (s *Server) newsContext(ctx context.Context, instrument string) any {
	items, err := s.storedNews(ctx, instrument, 24, 5)
	if err != nil {
		s.log.Warn("sentinel news read", "instrument", instrument, "err", err)
		return nil
	}
	block, err := sentinelContext(ctx, s.st.DB, items)
	if err != nil {
		s.log.Warn("sentinel settings read", "instrument", instrument, "err", err)
		return nil
	}
	return block
}

func sentinelContext(ctx context.Context, d *sql.DB, items []newsItem) (any, error) {
	if len(items) == 0 {
		return nil, nil
	}
	snap, err := settings.Load(ctx, d)
	if err != nil {
		return nil, err
	}
	return newSentinelBlock(items, snap.Values), nil
}

// The sentinel types hold the fields in the key order of the engine's newsContextFor, so the filter payload text
// equals the engine's.
type (
	sentinelBlock struct {
		Escalation bool               `json:"escalation"`
		Headlines  []sentinelHeadline `json:"headlines"`
		AsOf       string             `json:"asOf"`
	}
	sentinelHeadline struct {
		Title    string  `json:"title"`
		Source   string  `json:"source"`
		Time     string  `json:"time"`
		URL      *string `json:"url,omitempty"`
		Provider string  `json:"provider,omitempty"`
	}
)

// newSentinelBlock builds the block of items, which must hold at least one headline, newest first.
func newSentinelBlock(items []newsItem, values map[string]any) sentinelBlock {
	fn, set := values["sentinelSourceFootnotes"]
	footnotes := !set || fn == true || fn == "1"
	b := sentinelBlock{AsOf: items[0].Time}
	for _, it := range items {
		b.Escalation = b.Escalation || it.Escalation
		h := sentinelHeadline{Title: it.Title, Source: it.Source, Time: it.Time, URL: it.URL}
		if footnotes && it.Provider != nil {
			h.Provider = *it.Provider
		}
		b.Headlines = append(b.Headlines, h)
	}
	return b
}
