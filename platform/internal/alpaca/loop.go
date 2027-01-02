package alpaca

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/say"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

const (
	lookEvery  = 5 * time.Second  // also the shortest time between two sights of a difference that counts
	roundEvery = 60 * time.Second // without an open order and without a first sight
	pause      = 60 * time.Second // after too many requests
)

// StopRecovery is what the operator can do after a stop.
const StopRecovery = "Look at both sides, disconnect, and connect a new test account."

// Connection is the stored connection. The zero value is none.
type Connection struct {
	Key     Key
	Account string
}

// Connected returns the connection in the values of the settings store. It is zero unless all of it is stored.
func Connected(values map[string]any) Connection {
	account, _ := values[settings.AlpacaAccount].(map[string]any)
	id, _ := account["id"].(string)
	keyID, _ := values[settings.AlpacaKeyID].(string)
	secret, _ := values[settings.AlpacaSecret].(string)
	if id == "" || keyID == "" || secret == "" {
		return Connection{}
	}
	return Connection{Key{keyID, secret}, id}
}

// Record is an order of this program as its database holds it. State is waiting, known, refused or expired. Status is
// the text of Alpaca.
type Record struct {
	ID           string     `json:"-"`
	AlpacaID     string     `json:"-"`
	Symbol       string     `json:"symbol"`
	Side         string     `json:"side"`
	Qty          string     `json:"qty"`
	Type         string     `json:"type"`
	TimeInForce  string     `json:"timeInForce"`
	State        string     `json:"state"`
	SentAt       *time.Time `json:"sentAt"` // the last try, nil before the first one
	SendUntil    time.Time  `json:"-"`      // a waiting order does not leave after this time
	Status       string     `json:"status"`
	FilledQty    string     `json:"filledQty"`
	AveragePrice string     `json:"averagePrice"`
	FilledAt     *time.Time `json:"filledAt"`
	Reason       string     `json:"reason"`
}

// Stop is an open stop of an account.
type Stop struct {
	StartedAt  time.Time
	Difference string
}

// Stored returns the test order and the open stop of an account. Each one is nil when the account has none.
// q is the database or a transaction.
func Stored(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, account string) (*Record, *Stop, error) {
	r, s := &Record{}, &Stop{}
	err := q.QueryRowContext(ctx, `SELECT id, alpaca_id, symbol, side, quantity, type, time_in_force, state, sent_at, send_until, status, filled_quantity,
		average_price, filled_at, reason FROM alpaca_orders WHERE account_id = $1 AND kind = 'test'`, account).
		Scan(&r.ID, &r.AlpacaID, &r.Symbol, &r.Side, &r.Qty, &r.Type, &r.TimeInForce, &r.State, &r.SentAt, &r.SendUntil, &r.Status, &r.FilledQty,
			&r.AveragePrice, &r.FilledAt, &r.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		r = nil
	} else if err != nil {
		return nil, nil, err
	}
	err = q.QueryRowContext(ctx, `SELECT started_at, difference FROM alpaca_stops WHERE account_id = $1 AND ended_at IS NULL`, account).
		Scan(&s.StartedAt, &s.Difference)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil, nil
	}
	return r, s, err
}

// Seen is what the last rounds saw of the connected account.
type Seen struct {
	Value, Cash string     // empty when Alpaca did not give it
	Positions   []Position // of the last complete round, as the next two fields
	LastRound   *time.Time // nil before the first complete round
	Failure     string     // the reason when the last round was not complete
}

// Latest shares the newest Seen between the loop and the readers. The zero value is ready.
type Latest struct {
	mu   sync.Mutex
	conn Connection
	seen Seen
}

// For returns what the loop saw of conn. It is empty for another connection than the one of the loop.
func (l *Latest) For(conn Connection) Seen {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != conn {
		return Seen{}
	}
	return l.seen
}

func (l *Latest) change(fn func(*Latest)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fn(l)
}

// Loop reads the connected account and compares it with our record. After a difference it stores one stop and one message.
// It is the only sender of an order, and it sends only a waiting one. Without a connected account it reads only the
// settings.
type Loop struct {
	DB      *sql.DB
	Log     *slog.Logger
	Network http.RoundTripper // replaces the network behind the address guard in tests; nil is the real one
	Latest  *Latest

	conn       Connection // the fields up to firstAt belong to this connection
	tried      time.Time  // the start of the last round
	first      string     // a difference that one round saw
	firstAt    time.Time
	pauseUntil time.Time
}

// Run looks every 5 seconds until ctx ends.
func (l *Loop) Run(ctx context.Context) {
	for {
		// after a changed connection, the next look starts with the new state
		if err := l.look(ctx); err != nil && !errors.Is(err, errDisconnected) && ctx.Err() == nil {
			l.Log.Error("the look at the Alpaca test account failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(lookEvery):
		}
	}
}

var (
	errOtherAccount = errors.New("the key belongs to another account")
	errDisconnected = errors.New("the connection changed during the round")
)

// failures holds the reason that the operator sees for each error of a round.
var failures = map[error]string{
	ErrKeyRefused:      "Alpaca refused the key. Disconnect, and connect the account with a new key.",
	ErrTooManyRequests: "Alpaca got too many requests. The program tries again after one minute.",
	ErrUnreachable:     "Alpaca gave no usable answer. The program tries again.",
	errOtherAccount:    "The key now belongs to another account. Disconnect, and connect the account again.",
}

// look runs a round when one is due. Its error is one of the database, or errDisconnected.
func (l *Loop) look(ctx context.Context) error {
	snap, err := settings.Load(ctx, l.DB)
	if err != nil {
		return err
	}
	conn := Connected(snap.Values)
	if conn != l.conn {
		l.conn, l.tried, l.first, l.firstAt = conn, time.Time{}, "", time.Time{}
		l.Latest.change(func(s *Latest) { s.conn, s.seen = conn, Seen{} })
	}
	if conn == (Connection{}) || time.Now().Before(l.pauseUntil) {
		return nil
	}
	ours, stop, err := Stored(ctx, l.DB, conn.Account)
	if err != nil {
		return err
	}
	open := ours != nil && (ours.State == "waiting" || ours.State == "known" && !finalStatus[ours.Status])
	if !open && l.first == "" && time.Since(l.tried) < roundEvery {
		return nil
	}
	l.tried = time.Now()
	waiting := ours != nil && ours.State == "waiting"
	expected, found, err := l.ask(ctx, ours)
	unknown := waiting && err == nil && found == nil
	var account Account
	var positions []Position
	var match *order
	var difference string
	if err == nil {
		account, positions, match, difference, err = l.round(ctx, expected, found)
	}
	now := time.Now().UTC()
	if err != nil {
		failure := l.failure(err)
		l.Latest.change(func(s *Latest) { s.seen.Failure = failure })
		if waiting {
			return l.deliver(ctx, ours, unknown && account.ID == conn.Account, failure)
		}
		return nil
	}
	// a fill between two reads shows a difference once, so only the second sight counts
	counts := stop == nil && difference != "" && difference == l.first && now.Sub(l.firstAt) >= lookEvery
	if match != nil || counts {
		if err := l.store(ctx, now, ours, match, difference, counts); err != nil {
			return err
		}
	}
	if stop != nil || counts || difference == "" {
		l.first = ""
	} else if difference != l.first {
		l.first, l.firstAt = difference, now
	}
	l.Latest.change(func(s *Latest) {
		s.seen = Seen{Value: account.Value, Cash: account.Cash, Positions: positions, LastRound: &now}
	})
	if !waiting || match != nil {
		return nil
	}
	cause := ""
	if stop != nil || counts {
		cause = reasonStop
	} else if difference != "" {
		cause = reasonDifference
	}
	return l.deliver(ctx, ours, unknown, cause)
}

// round reads the account, the orders and then the positions, and compares them with ours. found is the answer of ask. It
// belongs to the account also when the order list does not show it yet.
func (l *Loop) round(ctx context.Context, ours *Record, found *order) (account Account, positions []Position, match *order, difference string, err error) {
	if account, err = ReadAccount(ctx, l.conn.Key, l.Network); err != nil {
		return
	}
	if account.ID != l.conn.Account {
		err = errOtherAccount
		return
	}
	orders, err := readOrders(ctx, l.conn.Key, l.Network)
	if err != nil {
		return
	}
	if positions, err = readPositions(ctx, l.conn.Key, l.Network); err != nil {
		return
	}
	if found != nil && !slices.ContainsFunc(orders, func(o order) bool { return o.ID == found.ID }) {
		orders = append(orders, *found)
	}
	match, difference, err = compare(ours, orders, positions)
	for i, p := range positions { // the answer of the api shows them
		positions[i].Symbol, positions[i].Side = shown(symbolForm, p.Symbol, "symbol"), shown(wordForm, p.Side, "side")
	}
	return
}

// store writes the state of our order, and a stop with its message when the difference counts, in one transaction. A
// waiting order becomes known and loses the reason of its waiting.
func (l *Loop) store(ctx context.Context, now time.Time, ours *Record, match *order, difference string, counts bool) error {
	return l.write(ctx, func(tx *sql.Tx, snap settings.Snapshot) error {
		if match != nil {
			var filledAt any
			if !match.FilledAt.IsZero() {
				filledAt = db.TS(match.FilledAt)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE alpaca_orders SET alpaca_id = $2, status = $3, filled_quantity = $4, average_price = $5, filled_at = $6,
				reason = CASE state WHEN 'known' THEN reason ELSE '' END, state = 'known' WHERE id = $1`, ours.ID, match.ID, match.Status, string(match.FilledQty), string(match.AveragePrice), filledAt); err != nil {
				return err
			}
		}
		if !counts {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO alpaca_stops (account_id, started_at, difference) VALUES ($1, $2, $3)`, l.conn.Account, db.TS(now), difference); err != nil {
			return err
		}
		console, _ := snap.Values["consoleUrl"].(string)
		lang := say.Language(snap.Values)
		return alert.Enqueue(ctx, tx, alert.Event{Kind: "alpaca-stop", Timeframe: "H24", BarTime: now, DeepLink: alert.PageLink(console, "/portfolio/alpaca"),
			Message:  say.Format(lang, "The Alpaca test account differs from our record. No new order leaves. Look at both sides, disconnect, and connect a new test account."),
			Language: lang})
	})
}
