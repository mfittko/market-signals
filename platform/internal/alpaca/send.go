package alpaca

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const (
	sendWithin = 2 * time.Minute  // after this time, a stored order does not leave any more
	arrival    = 30 * time.Second // a sent order that Alpaca does not know can still be on its way for this time
)

// The reasons of a waiting order that may not leave, beside those of failures.
const (
	reasonStop       = "An open stop refuses new orders. " + StopRecovery
	reasonDifference = "The account differs from our record, so no order leaves. Look at both sides."
	reasonBlocked    = "Alpaca takes no orders for this account. Check the account in the Alpaca dashboard."
	reasonLate       = "The order was not placed in time, and the program stopped trying. Send it again."
)

// orderID is the same for every order of an account, so an account gets one test order, also from a restored database.
func orderID(account string) string {
	sum := sha256.Sum256([]byte("test\n" + account))
	return "ms-" + hex.EncodeToString(sum[:])[:32]
}

// StoreTestOrder stores the test order of account in the transaction of the caller, and the loop sends it. A waiting or
// known order stays as it is. A refused or expired one waits again with the same ID and keeps its time of sending. It
// does not check the connection or an open stop: the route answers these cases, and the loop checks them before it sends.
func StoreTestOrder(ctx context.Context, tx *sql.Tx, account string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO alpaca_orders (id, account_id, kind, symbol, side, quantity, type, time_in_force, state, send_until)
		VALUES ($1, $2, 'test', 'SPY', 'buy', '1', 'market', 'day', 'waiting', $3)
		ON CONFLICT (id) DO UPDATE SET state = 'waiting', send_until = excluded.send_until, reason = ''
		WHERE alpaca_orders.state IN ('refused', 'expired')`, orderID(account), account, db.TS(now.Add(sendWithin)))
	return err
}

// ask looks for a waiting order at Alpaca before anything else, so the first try, a repeated one, a restart and a
// restored database are one path. It returns the order that Alpaca has, or nil, and the record that the comparison
// expects: a sent order that Alpaca has with the same content is known. Without a time of sending, another copy of the
// program sent it, or this database is older than the order.
func (l *Loop) ask(ctx context.Context, ours *Record) (expected *Record, found *order, err error) {
	if ours == nil || ours.State != "waiting" {
		return ours, nil, nil
	}
	found, err = findOrder(ctx, l.conn.Key, l.Network, ours.ID)
	if found != nil && ours.SentAt != nil && ours.sameContent(*found) {
		known := *ours
		known.State = "known"
		return &known, found, err
	}
	return ours, found, err
}

// deliver takes a waiting order one step further at the end of a round. unknown means that Alpaca, asked in this round
// with the key of the confirmed account, does not know the order. cause is the reason why it may not leave, or "" after
// a complete round without a difference and without an open stop.
func (l *Loop) deliver(ctx context.Context, ours *Record, unknown bool, cause string) error {
	switch {
	case !unknown:
		return l.mark(ctx, ours, "waiting", cause)
	case ours.SentAt != nil && l.tried.Sub(*ours.SentAt) < arrival: // tried is the time of the question to Alpaca
		return l.mark(ctx, ours, "waiting", cause)
	case !time.Now().Before(ours.SendUntil):
		if cause == "" {
			cause = ours.Reason
		}
		if cause != "" {
			cause, _, _ = strings.Cut(cause, " The program tries again") // an expired order gets no other try
			cause = " The last cause was: " + cause
		}
		return l.mark(ctx, ours, "expired", reasonLate+cause)
	case cause != "":
		return l.mark(ctx, ours, "waiting", cause)
	}
	account, err := ReadAccount(ctx, l.conn.Key, l.Network)
	if err == nil && account.ID != l.conn.Account {
		err = errOtherAccount
	}
	if err != nil {
		return l.mark(ctx, ours, "waiting", l.failure(err))
	}
	if !account.takesOrders() {
		return l.mark(ctx, ours, "waiting", reasonBlocked)
	}
	if ok, err := l.claim(ctx, ours); err != nil || !ok {
		return err
	}
	// from here on, only a new question to Alpaca in a later round can lead to another try
	placed, refusal, err := placeOrder(ctx, l.conn.Key, l.Network, ours)
	if err != nil {
		return l.mark(ctx, ours, "waiting", l.failure(err))
	}
	if placed != nil {
		return l.store(ctx, time.Now(), ours, placed, "", false)
	}
	found, err := findOrder(ctx, l.conn.Key, l.Network, ours.ID)
	if err != nil {
		return l.mark(ctx, ours, "waiting", l.failure(err))
	}
	if found != nil {
		return nil // the next round takes it over
	}
	return l.mark(ctx, ours, "refused", refusal)
}

// claim stores the time of sending, which must be committed before the order leaves. It reports false when the order may
// no longer leave: a stop opened, the last time is over, or the order does not wait any more.
func (l *Loop) claim(ctx context.Context, ours *Record) (ok bool, err error) {
	err = l.write(ctx, func(tx *sql.Tx, _ settings.Snapshot) error {
		res, err := tx.ExecContext(ctx, `UPDATE alpaca_orders SET sent_at = $3 WHERE id = $1 AND account_id = $2 AND state = 'waiting' AND send_until > $3
			AND NOT EXISTS (SELECT 1 FROM alpaca_stops WHERE account_id = $2 AND ended_at IS NULL)`, ours.ID, l.conn.Account, db.TS(time.Now()))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok && err == nil, err
}

// mark stores the state and the reason of a waiting order when one of them is new. Without a reason, the last one stays.
func (l *Loop) mark(ctx context.Context, ours *Record, state, reason string) error {
	if state == ours.State && (reason == "" || reason == ours.Reason) {
		return nil
	}
	return l.write(ctx, func(tx *sql.Tx, _ settings.Snapshot) error {
		_, err := tx.ExecContext(ctx, `UPDATE alpaca_orders SET state = $2, reason = $3 WHERE id = $1 AND state = 'waiting'`, ours.ID, state, reason)
		return err
	})
}

// failure returns the reason that the operator sees for an error of a request. After too many requests the loop pauses.
func (l *Loop) failure(err error) string {
	if errors.Is(err, ErrTooManyRequests) {
		l.pauseUntil = time.Now().Add(pause)
	}
	if text, ok := failures[err]; ok {
		return text
	}
	return failures[ErrUnreachable] // never empty, because an empty cause lets an order leave
}

// write runs fn in one write transaction. It writes nothing when the connection changed since the look began.
func (l *Loop) write(ctx context.Context, fn func(*sql.Tx, settings.Snapshot) error) error {
	return db.Write(ctx, l.DB, func(tx *sql.Tx) error {
		snap, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		if Connected(snap.Values) != l.conn {
			return errDisconnected
		}
		return fn(tx, snap)
	})
}
