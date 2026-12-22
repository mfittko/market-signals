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

// reviewTick stores the review of the newest due time and queues its message, unless a review for it exists or Go does
// not own the paper bot. A settings error is no review.
func reviewTick(ctx context.Context, d *sql.DB, now time.Time) error {
	due := reviewDue(now)
	r, text, err := newReview(ctx, d, due)
	if err != nil || r == nil {
		return err
	}
	return storeReview(ctx, d, due, now, *r, text)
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
func newReview(ctx context.Context, d *sql.DB, due time.Time) (*Review, string, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	snap, err := settings.Load(ctx, tx)
	if err != nil || snap.Values[settings.JobOwnerKey("bot")] != "go" {
		return nil, "", err
	}
	earlier, newest, err := storedReviews(ctx, tx)
	if err != nil || !newest.Before(due) {
		return nil, "", err
	}
	r, err := ReviewStrategies(ctx, tx, snap.Values, earlier)
	if err != nil {
		return nil, "", err
	}
	return &r, reviewMessage(r, earlier), nil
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
func storeReview(ctx context.Context, d *sql.DB, due, now time.Time, r Review, text string) error {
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
		// A timeframe of a day and the time of the review keep the dispatcher from dropping the message as stale.
		return alert.Enqueue(ctx, tx, alert.Event{Kind: "strategy-review", Timeframe: "H24", BarTime: now.UTC(), Message: text})
	})
}

// reviewMessage has the count of each verdict and then each changed strategy, so the length cut of the sender can only
// lose the last changes. earlier is newest first.
func reviewMessage(r Review, earlier []Review) string {
	count := map[string]int{}
	var changes strings.Builder
	for _, e := range r.Entries {
		count[e.Verdict]++
		if was := lastVerdict(earlier, e.Name, e.Version); was != "" && was != e.Verdict {
			fmt.Fprintf(&changes, "\n%s v%d: %s, now %s", e.Name, e.Version, was, e.Verdict)
		}
	}
	return fmt.Sprintf("Weekly strategy review: %d keep, %d watch, %d retire, %d too early",
		count[Keep], count[Watch], count[Retire], count[TooEarly]) + changes.String()
}

// lastVerdict returns the verdict in the newest earlier entry of the version, or "" for a new version.
func lastVerdict(earlier []Review, name string, version int) string {
	for _, r := range earlier {
		for _, e := range r.Entries {
			if e.Name == name && e.Version == version {
				return e.Verdict
			}
		}
	}
	return ""
}
