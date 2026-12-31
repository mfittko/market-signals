// Package alpaca reads the test account of Alpaca. Its client reaches only the address of the test system.
package alpaca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// address is the only address of this client. The program holds no address for real orders.
const address = "https://paper-api.alpaca.markets"

const maxBody = 64 << 10

// maxList is the limit for a list. It leaves 8 KB for each of the 500 orders of the longest answer.
const maxList = 500 * 8 << 10

// The errors of a request. Their texts are fixed, because an error of the network or of the decoder can hold the key.
var (
	ErrKeyRefused      = errors.New("Alpaca refused the key. Create a key in the test account.")
	ErrTooManyRequests = errors.New("Alpaca got too many requests. Try again later.")
	ErrUnreachable     = errors.New("Alpaca gave no usable answer. Try again later.")
)

type Key struct{ ID, Secret string }

// Account holds the facts of the test account as Alpaca sent them. Number, Currency, Value and Cash can be empty.
type Account struct {
	ID       string `json:"id"`
	Number   string `json:"account_number"`
	Status   string `json:"status"`
	Currency string `json:"currency"`
	Value    string `json:"equity"`
	Cash     string `json:"cash"`
}

// decimal is a plain number with every digit that Alpaca sent. A missing one is empty, and another form breaks the answer.
type decimal string

func (d *decimal) UnmarshalJSON(b []byte) error {
	var s *string
	if err := json.Unmarshal(b, &s); err != nil || s == nil {
		return err
	}
	if !valueForm.MatchString(*s) {
		return errors.New("not a plain decimal")
	}
	*d = decimal(*s)
	return nil
}

// order is one order as Alpaca sent it. Every field can be missing or null, and its texts can have any form. An empty
// text in a decimal or a time breaks the whole list.
type order struct {
	ID           string    `json:"id"`
	ClientID     string    `json:"client_order_id"`
	Symbol       string    `json:"symbol"`
	Side         string    `json:"side"`
	Qty          decimal   `json:"qty"`
	Type         string    `json:"type"`
	TimeInForce  string    `json:"time_in_force"`
	Status       string    `json:"status"`
	FilledQty    decimal   `json:"filled_qty"`
	AveragePrice decimal   `json:"filled_avg_price"`
	FilledAt     time.Time `json:"filled_at"` // zero before a fill
}

// Position is one position of the test account.
type Position struct {
	Symbol string  `json:"symbol"`
	Side   string  `json:"side"` // long or short
	Qty    decimal `json:"qty"`
}

// AccountID is the form of an Account.ID.
var AccountID = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

var (
	numberForm = regexp.MustCompile(`^[A-Za-z0-9]{0,40}$`)
	wordForm   = regexp.MustCompile(`^[A-Za-z_]{1,40}$`)
	valueForm  = regexp.MustCompile(`^-?[0-9]{1,20}(\.[0-9]{1,18})?$`)
)

func (a Account) valid() bool {
	return AccountID.MatchString(a.ID) && numberForm.MatchString(a.Number) && wordForm.MatchString(a.Status) &&
		(a.Currency == "" || wordForm.MatchString(a.Currency)) && (a.Value == "" || valueForm.MatchString(a.Value)) &&
		(a.Cash == "" || valueForm.MatchString(a.Cash))
}

// guard stands directly in front of the network and refuses every request to another scheme, host or port.
type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme+"://"+r.URL.Host != address {
		return nil, errors.New("only the address of the Alpaca test system is allowed")
	}
	return g.next.RoundTrip(r)
}

// ownNetwork has no Proxy, so it ignores a proxy of the environment, and it checks TLS certificates as usual.
// A dial goes on after its request ends, so the handshake needs its own limit.
var ownNetwork = &http.Transport{IdleConnTimeout: time.Minute, TLSHandshakeTimeout: 10 * time.Second}

func newClient(network http.RoundTripper) *http.Client {
	if network == nil {
		network = ownNetwork
	}
	return &http.Client{
		Transport:     guard{network},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second, // for the whole request with its body
	}
}

// read sends one GET request and decodes the answer into out, a pointer to an Account or a list. It returns one of the
// fixed errors. An answer above limit bytes, or with the key ID or the secret in a field of out, is not usable.
func read(ctx context.Context, key Key, network http.RoundTripper, path string, limit int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+path, nil)
	if err != nil {
		return ErrUnreachable
	}
	req.Header.Set("APCA-API-KEY-ID", key.ID)
	req.Header.Set("APCA-API-SECRET-KEY", key.Secret)
	res, err := newClient(network).Do(req)
	if err != nil {
		return ErrUnreachable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrKeyRefused
	case http.StatusTooManyRequests:
		return ErrTooManyRequests
	default:
		return ErrUnreachable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, out) != nil {
		return ErrUnreachable
	}
	// a key can have the form of a number or a status, so only the comparison finds it
	if all := fmt.Sprint(out); strings.Contains(all, key.ID) || strings.Contains(all, key.Secret) {
		return ErrUnreachable
	}
	return nil
}

// ReadAccount returns the account of key or one of the fixed errors. network replaces the network behind the address
// guard in tests, and nil is the real one.
func ReadAccount(ctx context.Context, key Key, network http.RoundTripper) (Account, error) {
	var a Account
	if err := read(ctx, key, network, "/v2/account", maxBody, &a); err != nil {
		return Account{}, err
	}
	if !a.valid() {
		return Account{}, ErrUnreachable
	}
	return a, nil
}

// readOrders returns the newest 500 orders of every status, the most that Alpaca gives in one answer.
func readOrders(ctx context.Context, key Key, network http.RoundTripper) ([]order, error) {
	var list []order
	err := read(ctx, key, network, "/v2/orders?status=all&limit=500", maxList, &list)
	if err == nil && list == nil { // null is no empty list
		err = ErrUnreachable
	}
	return list, err
}

func readPositions(ctx context.Context, key Key, network http.RoundTripper) ([]Position, error) {
	var list []Position
	err := read(ctx, key, network, "/v2/positions", maxList, &list)
	if err == nil && (list == nil || slices.ContainsFunc(list, func(p Position) bool { return p.Qty == "" })) {
		err = ErrUnreachable
	}
	return list, err
}
