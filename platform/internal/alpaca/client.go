// Package alpaca reads the test account of Alpaca. Its client reaches only the address of the test system.
package alpaca

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// address is the only address of this client. The program holds no address for real orders.
const address = "https://paper-api.alpaca.markets"

const maxBody = 64 << 10

// The two errors of a request. Their texts are fixed, because an error of the network or of the decoder can hold the key.
var (
	ErrKeyRefused  = errors.New("Alpaca refused the key. Create a key in the test account.")
	ErrUnreachable = errors.New("Alpaca gave no usable answer. Try again later.")
)

type Key struct{ ID, Secret string }

// Account holds the facts of the test account as Alpaca sent them. Number, Currency and Value can be empty.
type Account struct {
	ID       string `json:"id"`
	Number   string `json:"account_number"`
	Status   string `json:"status"`
	Currency string `json:"currency"`
	Value    string `json:"equity"`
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
		(a.Currency == "" || wordForm.MatchString(a.Currency)) && (a.Value == "" || valueForm.MatchString(a.Value))
}

// repeats reports whether a field holds the key ID or the secret. A key can have the form of a number or a status.
func (a Account) repeats(k Key) bool {
	all := strings.Join([]string{a.ID, a.Number, a.Status, a.Currency, a.Value}, " ")
	return strings.Contains(all, k.ID) || strings.Contains(all, k.Secret)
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
var ownNetwork = &http.Transport{IdleConnTimeout: time.Minute}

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

// ReadAccount returns the account of key, ErrKeyRefused or ErrUnreachable. network replaces the network behind the
// address guard in tests, and nil is the real one.
func ReadAccount(ctx context.Context, key Key, network http.RoundTripper) (Account, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/v2/account", nil)
	if err != nil {
		return Account{}, ErrUnreachable
	}
	req.Header.Set("APCA-API-KEY-ID", key.ID)
	req.Header.Set("APCA-API-SECRET-KEY", key.Secret)
	res, err := newClient(network).Do(req)
	if err != nil {
		return Account{}, ErrUnreachable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return Account{}, ErrKeyRefused
	default:
		return Account{}, ErrUnreachable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	var a Account
	if err != nil || len(data) > maxBody || json.Unmarshal(data, &a) != nil || !a.valid() || a.repeats(key) {
		return Account{}, ErrUnreachable
	}
	return a, nil
}
