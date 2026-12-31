package alpaca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	ownID  = "ms-invented-order"
	thatID = "77777777-2222-3333-4444-555555555555" // secret-scan:allow an invented id
	noFill = `{"id":"` + thatID + `","client_order_id":"` + ownID + `","symbol":"SPY","side":"buy","qty":"1","type":"market","time_in_force":"day","status":"new","filled_qty":"0","filled_avg_price":null,"filled_at":null}`
	spy    = `{"symbol":"SPY","side":"long","qty":"1"}`
)

var filled = strings.NewReplacer(`"new"`, `"filled"`, `"filled_qty":"0"`, `"filled_qty":"1"`, `"filled_avg_price":null`, `"filled_avg_price":"512.123456789"`,
	`"filled_at":null`, `"filled_at":"2026-01-05T15:30:00.123456789Z"`).Replace(noFill)

const notFound = `{"code":40410000,"message":"order not found"}`

// service is the fake service. It answers like the documentation and records the requests. It accepts every order, also
// a second one with the same ID, so only the rule of the program prevents a double order.
type service struct {
	account, orders, positions string
	status                     int
	calls                      []string
	during                     func(path string) // runs while a request is under way
	accepted                   int
	hidden                     bool // the service shows no order yet
	// post replaces the answer to an order. accept accepts the order and returns the usual answer.
	post func(accept func() *http.Response) (*http.Response, error)
}

func (s *service) RoundTrip(r *http.Request) (*http.Response, error) {
	s.calls = append(s.calls, r.Method+" "+r.URL.RequestURI())
	if s.during != nil {
		s.during(r.URL.Path)
	}
	orders := s.orders
	if s.hidden {
		orders = "[]"
	}
	if s.status != 200 {
		return reply(s.status, "", nil), nil
	}
	if r.Method == http.MethodPost {
		accept := func() *http.Response { return reply(200, s.accept(r), nil) }
		if s.post != nil {
			return s.post(accept)
		}
		return accept(), nil
	}
	if r.URL.Path == "/v2/orders:by_client_order_id" {
		var list []json.RawMessage
		if err := json.Unmarshal([]byte(orders), &list); err != nil {
			return nil, err
		}
		for _, data := range list {
			var o struct {
				ID string `json:"client_order_id"`
			}
			if json.Unmarshal(data, &o) == nil && o.ID == r.URL.Query().Get("client_order_id") {
				return reply(200, string(data), nil), nil
			}
		}
		return reply(404, notFound, nil), nil
	}
	return reply(200, map[string]string{"/v2/account": s.account, "/v2/orders": orders, "/v2/positions": s.positions}[r.URL.Path], nil), nil
}

// accept adds the sent order to the orders of the service and returns it.
func (s *service) accept(r *http.Request) string {
	s.accepted++
	var o map[string]any
	if err := json.NewDecoder(r.Body).Decode(&o); err != nil {
		panic(err)
	}
	o["id"], o["status"], o["filled_qty"] = fmt.Sprintf("%08d-2222-3333-4444-555555555555", s.accepted), "new", "0"
	data, err := json.Marshal(o)
	if err != nil {
		panic(err)
	}
	s.orders = strings.Replace(strings.TrimSuffix(s.orders, "]")+","+string(data)+"]", "[,", "[", 1)
	return string(data)
}

func newService() *service {
	return &service{account: strings.Replace(full, `"equity"`, `"cash":"-5.000000001","equity"`, 1), orders: "[]", positions: "[]", status: 200}
}

func knownOrder() *Record {
	return &Record{ID: ownID, Symbol: "SPY", Side: "buy", Qty: "1", Type: "market", TimeInForce: "day", State: "known", FilledQty: "0"}
}

func oneRound(s *service, ours *Record) (Account, []Position, *order, string, error) {
	l := Loop{Network: s, conn: Connection{key, accountID}}
	return l.round(context.Background(), ours, nil)
}

func TestARoundKeepsEveryDigit(t *testing.T) {
	s := newService()
	s.orders, s.positions = `[`+strings.Replace(filled, `"1"`, `"1.000000000"`, 1)+`]`, `[{"symbol":"SPY","side":"long","qty":"1.000000000"},{"symbol":"BTC/USD","side":"short","qty":"-0.123456789"}]`
	account, positions, match, difference, err := oneRound(s, knownOrder())
	if err != nil || account.Value != "100000.12" || account.Cash != "-5.000000001" {
		t.Fatalf("%+v, %v", account, err)
	}
	if want := []Position{{"SPY", "long", "1.000000000"}, {"BTC/USD", "short", "-0.123456789"}}; !reflect.DeepEqual(positions, want) {
		t.Fatalf("positions %v, want %v", positions, want)
	}
	if match == nil || match.AveragePrice != "512.123456789" || !match.FilledAt.Equal(time.Date(2026, 1, 5, 15, 30, 0, 123456789, time.UTC)) {
		t.Fatalf("order %+v", match)
	}
	if difference != "position BTC/USD: none in our record, short -0.123456789 at Alpaca" {
		t.Fatal(difference)
	}
	if want := []string{"GET /v2/account", "GET /v2/orders?status=all&limit=500", "GET /v2/positions"}; !slices.Equal(s.calls, want) {
		t.Fatalf("requests %v, want %v", s.calls, want)
	}
}

func TestABrokenListIsRefused(t *testing.T) {
	bad := []string{`"1e9"`, `""`, `1`, `" 1"`, `"0x1"`, `"` + strings.Repeat("1", 41) + `"`}
	orders := []string{`null`, `{}`, `[`, `[` + strings.Replace(noFill, ownID, key.Secret, 1) + `]`, `[` + strings.Replace(noFill, "SPY", "x "+key.ID, 1) + `]`,
		`[` + strings.Replace(filled, "2026-01-05T", "yesterday", 1) + `]`, `[]` + strings.Repeat(" ", maxList),
		// our own order without a usable status, ID or filled quantity
		`[` + strings.Replace(noFill, `"new"`, `"<b>"`, 1) + `]`, `[` + strings.Replace(noFill, thatID, "7", 1) + `]`, `[` + strings.Replace(noFill, `"filled_qty":"0"`, `"filled_qty":null`, 1) + `]`}
	positions := []string{`null`, `[null]`, `[{"symbol":"SPY","side":"long"}]`, `[` + strings.Replace(spy, "SPY", key.Secret, 1) + `]`}
	for _, value := range bad {
		orders = append(orders, `[`+strings.Replace(noFill, `"qty":"1"`, `"qty":`+value, 1)+`]`, `[`+strings.Replace(filled, `"512.123456789"`, value, 1)+`]`)
		positions = append(positions, `[`+strings.Replace(spy, `"1"`, value, 1)+`]`)
		s := newService()
		s.account = strings.Replace(s.account, `"-5.000000001"`, value, 1)
		if _, _, _, _, err := oneRound(s, nil); (err == nil) != (value == `""`) { // an empty text means that cash is not given
			t.Errorf("cash %s: %v", value, err)
		}
	}
	for _, body := range orders {
		s := newService()
		s.orders = body
		if _, _, _, _, err := oneRound(s, knownOrder()); err != ErrUnreachable {
			t.Errorf("orders %.300s: %v", body, err)
		}
	}
	for _, body := range positions {
		s := newService()
		s.positions = body
		if _, _, _, _, err := oneRound(s, nil); err != ErrUnreachable {
			t.Errorf("positions %.300s: %v", body, err)
		}
	}
}

func TestARoundEndsAtItsFirstError(t *testing.T) {
	for status, want := range map[int]error{401: ErrKeyRefused, 403: ErrKeyRefused, 429: ErrTooManyRequests, 500: ErrUnreachable, 302: ErrUnreachable} {
		for i, path := range []string{"/v2/account", "/v2/orders", "/v2/positions"} {
			s := newService()
			s.during = func(at string) {
				if at == path {
					s.status = status
				}
			}
			if _, _, _, _, err := oneRound(s, nil); err != want || len(s.calls) != i+1 {
				t.Errorf("%d at %s: %v after %d requests", status, path, err, len(s.calls))
			}
		}
	}
	s := newService()
	s.account = strings.Replace(s.account, accountID, thatID, 1)
	if _, _, _, _, err := oneRound(s, nil); !errors.Is(err, errOtherAccount) || len(s.calls) != 1 {
		t.Errorf("another account: %v after %d requests", err, len(s.calls))
	}
}

func TestCompareNamesBothSides(t *testing.T) {
	const own, foreign = "buy 1 SPY market day", `{"id":"1","symbol":"AAPL","side":"sell","qty":"2","type":"limit","time_in_force":"gtc","status":"new","filled_qty":"0"}`
	state := func(state string) *Record { r := knownOrder(); r.State = state; return r }
	stored := func(id, qty string) *Record { r := knownOrder(); r.AlpacaID, r.FilledQty = id, qty; return r }
	for name, c := range map[string]struct {
		ours              *Record
		orders, positions string
		want              string
		match             bool
	}{
		"empty account":                  {nil, ``, ``, "", false},
		"our open order":                 {knownOrder(), noFill, ``, "", true},
		"our filled order":               {knownOrder(), filled, spy, "", true},
		"equal numbers in another form":  {knownOrder(), strings.Replace(filled, `"qty":"1"`, `"qty":"1.0"`, 1), strings.Replace(spy, `"1"`, `"1.00"`, 1), "", true},
		"unknown order":                  {nil, foreign, ``, "order: none in our record, sell 2 AAPL limit gtc at Alpaca", false},
		"unknown order beside our order": {knownOrder(), noFill + `,` + foreign, ``, "order: none in our record, sell 2 AAPL limit gtc at Alpaca", true},
		"an order by amount without a readable symbol": {nil, `{"qty":null,"symbol":"<b>","side":"buy","type":"market","time_in_force":"day","status":"?"}`, ``,
			"order: none in our record, buy unknown quantity unknown symbol market day at Alpaca", false},
		"an empty order":               {nil, `{}`, ``, "order: none in our record, unknown side unknown quantity unknown symbol unknown type unknown time in force at Alpaca", false},
		"missing order":                {knownOrder(), ``, ``, "order: " + own + " in our record, none at Alpaca", false},
		"missing order with its share": {stored(thatID, "1"), ``, spy, "order: " + own + " in our record, none at Alpaca", false},
		"other symbol":                 {knownOrder(), strings.Replace(noFill, "SPY", "QQQ", 1), ``, "order: " + own + " in our record, buy 1 QQQ market day at Alpaca", false},
		"other side":                   {knownOrder(), strings.Replace(noFill, "buy", "sell", 1), ``, "order: " + own + " in our record, sell 1 SPY market day at Alpaca", false},
		"other quantity":               {knownOrder(), strings.Replace(noFill, `"qty":"1"`, `"qty":"2"`, 1), ``, "order: " + own + " in our record, buy 2 SPY market day at Alpaca", false},
		"other type":                   {knownOrder(), strings.Replace(noFill, "market", "limit", 1), ``, "order: " + own + " in our record, buy 1 SPY limit day at Alpaca", false},
		"other time in force":          {knownOrder(), strings.Replace(noFill, `"day"`, `"gtc"`, 1), ``, "order: " + own + " in our record, buy 1 SPY market gtc at Alpaca", false},
		"two orders with our ID":       {knownOrder(), noFill + `,` + noFill, ``, "order: none in our record, " + own + " at Alpaca", true},
		"our ID on another order": {stored("1", "0"), noFill, ``,
			"order: " + own + " in our record, none at Alpaca; order: none in our record, " + own + " at Alpaca", false},
		"waiting order at Alpaca":  {state("waiting"), noFill, ``, "order: none in our record, " + own + " at Alpaca", false},
		"refused order at Alpaca":  {state("refused"), noFill, ``, "order: none in our record, " + own + " at Alpaca", false},
		"expired order at Alpaca":  {state("expired"), noFill, ``, "order: none in our record, " + own + " at Alpaca", false},
		"a refused order alone":    {state("refused"), ``, ``, "", false},
		"unknown position":         {knownOrder(), filled, spy + `,{"symbol":"AAPL","side":"long","qty":"5"}`, "position AAPL: none in our record, long 5 at Alpaca", true},
		"position without order":   {nil, ``, spy, "position SPY: none in our record, long 1 at Alpaca", false},
		"other position quantity":  {knownOrder(), filled, strings.Replace(spy, `"1"`, `"3"`, 1), "position SPY: long 1 in our record, long 3 at Alpaca", true},
		"missing position":         {knownOrder(), filled, ``, "position SPY: long 1 in our record, none at Alpaca", true},
		"short position":           {knownOrder(), filled, strings.Replace(spy, "long", "short", 1), "position SPY: long 1 in our record, short 1 at Alpaca", true},
		"a second position of SPY": {knownOrder(), filled, spy + `,` + spy, "position SPY: none in our record, long 1 at Alpaca", true},
	} {
		s := newService()
		s.orders, s.positions = `[`+c.orders+`]`, `[`+c.positions+`]`
		_, _, match, got, err := oneRound(s, c.ours)
		if err != nil || got != c.want || (match != nil) != c.match {
			t.Errorf("%s: %q, match %v, %v; want %q, match %v", name, got, match, err, c.want, c.match)
		}
	}
}

// The order of the lists can change between two rounds, and a used account can hold hundreds of orders.
func TestTheDifferenceIsShortAndDoesNotDependOnTheOrderOfTheLists(t *testing.T) {
	var orders []order
	for i := range 500 {
		orders = append(orders, order{Symbol: strings.Repeat("A", i%30+1), Side: strings.Repeat("s", 40), Qty: "1", Type: "market", TimeInForce: "day"})
	}
	_, got, err := compare(nil, orders, nil)
	slices.Reverse(orders)
	_, again, _ := compare(nil, orders, nil)
	if err != nil || got != again || len(got) > 1000 || !strings.HasSuffix(got, "; 497 more") {
		t.Fatalf("%d characters, %v: %q, then %q", len(got), err, got, again)
	}
}
