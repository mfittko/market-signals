package evaluation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// RunReviews makes a due review at once and then checks every interval until ctx ends. The next check repeats a
// failed one.
func RunReviews(ctx context.Context, d *sql.DB, log *slog.Logger, every time.Duration) {
	for {
		if err := reviewTick(ctx, d, time.Now()); err != nil && ctx.Err() == nil {
			log.Error("strategy review", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// reviewTick stores the review of the newest due time and queues its message, unless a review for it exists.
// A settings error is no review.
func reviewTick(ctx context.Context, d *sql.DB, now time.Time) error {
	due := reviewDue(now)
	r, earlier, err := newReview(ctx, d, due)
	if err != nil || r == nil {
		return err
	}
	text := reviewMessage(*r, earlier)
	return storeReview(ctx, d, due, now, *r, text, func(lang string) string { return reviewMessage(*r, earlier, lang) })
}

// reviewDue returns the newest Saturday 06:00 UTC at or before now.
func reviewDue(now time.Time) time.Time {
	now = now.UTC()
	due := time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+1)%7, 6, 0, 0, 0, time.UTC)
	if due.After(now) {
		due = due.AddDate(0, 0, -7)
	}
	return due
}

// newReview computes the review for due and its message, or returns nil when there is nothing to do. The bootstrap is
// slow, so it runs in a read transaction, which blocks no writer.
func newReview(ctx context.Context, d *sql.DB, due time.Time) (*Review, []Review, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	snap, err := settings.Load(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	earlier, newest, err := storedReviews(ctx, tx)
	if err != nil || !newest.Before(due) {
		return nil, nil, err
	}
	r, err := ReviewStrategies(ctx, tx, snap.Values, earlier)
	if err != nil {
		return nil, nil, err
	}
	return &r, earlier, nil
}

// storedReviews returns every review, newest first, and the newest due time, which is zero without a review.
func storedReviews(ctx context.Context, tx *sql.Tx) (reviews []Review, newest time.Time, err error) {
	rows, err := tx.QueryContext(ctx, "SELECT due_at, balance_reset_at, entries FROM strategy_reviews ORDER BY due_at DESC")
	if err != nil {
		return nil, newest, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Review
		var due time.Time
		var entries []byte
		if err := rows.Scan(&due, &r.Reset, &entries); err != nil {
			return nil, newest, err
		}
		if err := json.Unmarshal(entries, &r.Entries); err != nil {
			return nil, newest, fmt.Errorf("review of %s: %w", due.Format(time.DateOnly), err)
		}
		if len(reviews) == 0 {
			newest = due
		}
		reviews = append(reviews, r)
	}
	return reviews, newest, rows.Err()
}

// storeReview adds the row and queues its message in one transaction. When another run stored the due time first, it
// does nothing.
func storeReview(ctx context.Context, d *sql.DB, due, now time.Time, r Review, text string, render ...func(string) string) error {
	entries, err := json.Marshal(r.Entries)
	if err != nil {
		return err
	}
	var reset *string
	if r.Reset != nil {
		reset = new(db.TS(*r.Reset))
	}
	return db.Write(ctx, d, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO strategy_reviews(due_at,reviewed_at,balance_reset_at,entries) VALUES(?,?,?,?)
			ON CONFLICT(due_at) DO NOTHING`, db.TS(due), db.TS(now), reset, string(entries))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		lang := ""
		if len(render) > 0 && render[0] != nil {
			if snap, err := settings.Load(ctx, tx); err == nil {
				lang = say.Language(snap.Values)
			}
			text = render[0](lang)
		}
		// A timeframe of a day and the time of the review keep the dispatcher from dropping the message as stale.
		return alert.Enqueue(ctx, tx, alert.Event{Kind: "strategy-review", Timeframe: "H24", BarTime: now.UTC(), Message: text, Language: lang})
	})
}

// verdictText translates a review verdict; an unknown verdict stays as it is.
func verdictText(lang, verdict string) string {
	switch verdict {
	case Keep:
		return say.Format(lang, "keep")
	case Watch:
		return say.Format(lang, "watch")
	case Retire:
		return say.Format(lang, "retire")
	case TooEarly:
		return say.Format(lang, "too early")
	}
	return verdict
}

// reviewMessage has the count of each verdict and then each changed strategy, so the length cut of the sender can only
// lose the last changes. earlier is newest first.
func reviewMessage(r Review, earlier []Review, lang ...string) string {
	l := ""
	if len(lang) > 0 {
		l = lang[0]
	}
	count := map[string]int{}
	var changes strings.Builder
	for _, e := range r.Entries {
		count[e.Verdict]++
		if _, was, ok := lastEntry(earlier, e.Name, e.Version); ok && was.Verdict != e.Verdict {
			changes.WriteString(say.Format(l, "\n%s v%d: %s, now %s", e.Name, e.Version, verdictText(l, was.Verdict), verdictText(l, e.Verdict)))
		}
	}
	return say.Format(l, "Weekly strategy review: %d keep, %d watch, %d retire, %d too early",
		count[Keep], count[Watch], count[Retire], count[TooEarly]) + changes.String()
}
