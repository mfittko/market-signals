// Package alpaca reads the test account of Alpaca and places our stored order there. Its client reaches only the address
// of the test system.
package alpaca

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mfittko/market-signals/platform/internal/marketdata"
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

	Blocked        bool `json:"account_blocked"`
	TradingBlocked bool `json:"trading_blocked"`
	Suspended      bool `json:"trade_suspended_by_user"`
}

// takesOrders tells whether Alpaca lets the account place orders.
func (a Account) takesOrders() bool {
	return (a.Status == "ACTIVE" || a.Status == "PAPER_ONLY") && !a.Blocked && !a.TradingBlocked && !a.Suspended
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

// request sends one request, with body as JSON when there is one, and returns the status and the body of the answer.
// status is 0 without an answer. data is nil when the body is broken or above limit bytes.
func request(ctx context.Context, key Key, network http.RoundTripper, method, path string, body []byte, limit int64) (status int, data []byte) {
	return requestBy(ctx, newClient(network), key, method, path, body, limit)
}

// requestBy is request with a client that can have another time limit.
func requestBy(ctx context.Context, client *http.Client, key Key, method, path string, body []byte, limit int64) (status int, data []byte) {
	req, err := http.NewRequestWithContext(ctx, method, address+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil
	}
	req.Header.Set("APCA-API-KEY-ID", key.ID)
	req.Header.Set("APCA-API-SECRET-KEY", key.Secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.GetBody = nil // without a second copy of the body, the network of Go cannot repeat an order that it began to send
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer res.Body.Close()
	data, err = io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		data = nil
	}
	return res.StatusCode, data
}

// read sends one GET request and decodes the answer into out, a pointer to an Account or a list. It returns one of the
// fixed errors. An answer above limit bytes, or with the key ID or the secret in a field of out, is not usable.
func read(ctx context.Context, key Key, network http.RoundTripper, path string, limit int64, out any) error {
	status, data := request(ctx, key, network, http.MethodGet, path, nil, limit)
	return decode(key, status, data, out)
}

// decode is read for an answer that is there already.
func decode(key Key, status int, data []byte, out any) error {
	switch status {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrKeyRefused
	case http.StatusTooManyRequests:
		return ErrTooManyRequests
	default:
		return ErrUnreachable
	}
	if json.Unmarshal(data, out) != nil {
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

// The refusals of ReadAsset. Their texts are fixed, as those of a request.
var (
	ErrInvalidTicker = errors.New("The ticker has a wrong form. Write it as Alpaca does, for example AAPL or BRK.B.")
	ErrUnknownTicker = errors.New("Alpaca does not know this ticker. Check the spelling. Some tickers with a dot cannot be added.")
	ErrNotSupported  = errors.New("This ticker is not supported. Choose an active US stock or fund of an exchange.")
)

// Asset is one stock or fund. Name has at most 120 characters.
type Asset struct {
	Ticker   string `json:"symbol"`
	Name     string `json:"name"`
	Exchange string `json:"exchange"`
	Class    string `json:"class"`
	Status   string `json:"status"`
}

var exchangeForm = regexp.MustCompile(`^[A-Za-z]{1,20}$`)

// ReadAsset returns the active US stock or fund of ticker, one of the refusals above or one of the fixed errors.
func ReadAsset(ctx context.Context, key Key, network http.RoundTripper, ticker string) (Asset, error) {
	if !marketdata.AlpacaTicker.MatchString(ticker) {
		return Asset{}, ErrInvalidTicker
	}
	status, data := request(ctx, key, network, http.MethodGet, "/v2/assets/"+ticker, nil, maxBody)
	if status == http.StatusNotFound {
		return Asset{}, ErrUnknownTicker
	}
	var a Asset
	if err := decode(key, status, data, &a); err != nil {
		return Asset{}, err
	}
	if a.Ticker != ticker {
		return Asset{}, ErrUnreachable
	}
	return a.checked()
}

// checked returns the asset with its name as we store it, or the reason why it cannot be added.
func (a Asset) checked() (Asset, error) {
	switch {
	case !marketdata.AlpacaTicker.MatchString(a.Ticker) || a.Class == "" || a.Status == "":
		return Asset{}, ErrUnreachable
	case a.Class != "us_equity" || a.Status != "active" || a.Exchange == "OTC":
		return Asset{}, ErrNotSupported
	case strings.TrimSpace(a.Name) == "" || strings.ContainsFunc(a.Name, func(r rune) bool { return !unicode.IsGraphic(r) }) || !exchangeForm.MatchString(a.Exchange):
		return Asset{}, ErrUnreachable
	}
	name := []rune(strings.TrimSpace(a.Name))
	a.Name = string(name[:min(len(name), 120)])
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

// problem is the body of a refusal. Its code begins with the HTTP status.
type problem struct {
	Code    json.Number `json:"code"`
	Message string      `json:"message"`
}

// findOrder asks for the order with our ID. It returns nil without an error only when Alpaca itself says that it does
// not know the ID. Another 404, for example of a wrong path, is no usable answer: it would make a sent order look unsent.
func findOrder(ctx context.Context, key Key, network http.RoundTripper, id string) (*order, error) {
	status, data := request(ctx, key, network, http.MethodGet, "/v2/orders:by_client_order_id?client_order_id="+url.QueryEscape(id), nil, maxBody)
	var p problem
	if status == http.StatusNotFound && json.Unmarshal(data, &p) == nil && strings.HasPrefix(p.Code.String(), "404") {
		return nil, nil
	}
	var o order
	if err := decode(key, status, data, &o); err != nil {
		return nil, err
	}
	if o.ClientID != id {
		return nil, ErrUnreachable
	}
	return &o, nil
}

// placeOrder sends r once. It returns the order that Alpaca accepted, or the text of a refusal, or an error when the
// answer does not tell whether the order exists.
func placeOrder(ctx context.Context, key Key, network http.RoundTripper, r *Record) (placed *order, refusal string, err error) {
	body, err := json.Marshal(map[string]string{"symbol": r.Symbol, "qty": r.Qty, "side": r.Side, "type": r.Type, "time_in_force": r.TimeInForce, "client_order_id": r.ID})
	if err != nil {
		return nil, "", err
	}
	status, data := request(ctx, key, network, http.MethodPost, "/v2/orders", body, maxBody)
	switch {
	case status == http.StatusUnauthorized, status == http.StatusRequestTimeout, status == http.StatusTooManyRequests:
	case status >= 400 && status < 500: // 403 refuses the order here, and not the key
		if data == nil {
			return nil, "", ErrUnreachable
		}
		return nil, refusalText(key, data), nil
	}
	var o order
	if err := decode(key, status, data, &o); err != nil {
		return nil, "", err
	}
	if o.ClientID != r.ID || !r.sameContent(o) || !o.usable() {
		return nil, "", ErrUnreachable
	}
	return &o, "", nil
}

// refusalText returns the message of a refusal without the key and with at most 300 characters.
func refusalText(key Key, data []byte) string {
	var p problem
	_ = json.Unmarshal(data, &p) // a broken body leaves no message
	// a fixed word stands for the key, because the rest without it could form the key again
	text := strings.ReplaceAll(strings.ReplaceAll(p.Message, key.Secret, "[key]"), key.ID, "[key]")
	if strings.TrimSpace(text) == "" || strings.Contains(text, key.Secret) || strings.Contains(text, key.ID) {
		return "Alpaca refused the order and gave no readable reason."
	}
	if runes := []rune(text); len(runes) > 300 {
		text = string(runes[:300])
	}
	return text
}

func readPositions(ctx context.Context, key Key, network http.RoundTripper) ([]Position, error) {
	var list []Position
	err := read(ctx, key, network, "/v2/positions", maxList, &list)
	if err == nil && (list == nil || slices.ContainsFunc(list, func(p Position) bool { return p.Qty == "" })) {
		err = ErrUnreachable
	}
	return list, err
}
