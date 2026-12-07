package api

import (
	"context"
	"database/sql"
	"regexp"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// newsItem is one headline in the engine's /api/news shape.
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

// storedNews returns the newest limit dated headlines of symbol from the last hours in the Go store when
// jobOwner.news is go. ok false means Node owns news or the settings did not load, so the caller asks the engine.
func (s *Server) storedNews(ctx context.Context, symbol string, hours, limit int) (items []newsItem, ok bool, err error) {
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil || snap.Values[settings.JobOwnerKey("news")] != "go" {
		return nil, false, nil
	}
	rows, err := s.st.DB.QueryContext(ctx, `SELECT title, source, provider, time, url, tone, escalation FROM news
		WHERE instrument = ? AND time IS NOT NULL AND time >= ? ORDER BY time DESC LIMIT ?`,
		symbol, db.TS(time.Now().Add(-time.Duration(hours)*time.Hour)), limit)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	items = []newsItem{}
	for rows.Next() {
		var it newsItem
		var provider sql.NullString
		var tm time.Time
		var url string
		var tone sql.NullFloat64
		if err := rows.Scan(&it.Title, &it.Source, &provider, &tm, &url, &tone, &it.Escalation); err != nil {
			return nil, true, err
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
	return items, true, rows.Err()
}
