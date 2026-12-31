package alpaca

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/migrations"
)

func waitingOrder(sent bool) *Record {
	r := knownOrder()
	r.State = "waiting"
	if sent {
		r.SentAt = &time.Time{}
	}
	return r
}

// The expected text comes from: printf 'test\n<account id>' | shasum -a 256
func TestTheOrderIDIsFixedForAnAccount(t *testing.T) {
	if got := orderID(accountID); got != "ms-1b06259f965979b98aa02dd4a77054cb" || got == orderID(thatID) {
		t.Fatal(got)
	}
}

// The list holds the methods, paths, queries and fields of the public documentation. Another part fails the test.
func TestEachRequestHoldsOnlyDocumentedParts(t *testing.T) {
	ours := knownOrder()
	ours.ID = orderID(accountID)
	type parts = map[string]string
	allowed := map[string]struct{ query, body parts }{
		"GET /v2/account":                   {parts{}, nil},
		"GET /v2/orders":                    {parts{"status": "all", "limit": "500"}, nil},
		"GET /v2/positions":                 {parts{}, nil},
		"GET /v2/orders:by_client_order_id": {parts{"client_order_id": ours.ID}, nil},
		"POST /v2/orders": {parts{}, parts{"symbol": "SPY", "qty": "1", "side": "buy", "type": "market", "time_in_force": "day",
			"client_order_id": ours.ID}},
	}
	seen := map[string]int{}
	service := network(func(r *http.Request) (*http.Response, error) {
		name := r.Method + " " + r.URL.Path
		seen[name]++
		want, ok := allowed[name]
		query := parts{}
		for field, values := range r.URL.Query() {
			query[field] = strings.Join(values, ",")
		}
		headers := http.Header{"Apca-Api-Key-Id": {key.ID}, "Apca-Api-Secret-Key": {key.Secret}}
		data, err := io.ReadAll(r.Body)
		var body parts
		if want.body != nil {
			headers["Content-Type"] = []string{"application/json"}
			err = errors.Join(err, json.Unmarshal(data, &body))
			if r.GetBody != nil {
				t.Errorf("%s can be repeated by the network", name)
			}
		} else if len(data) > 0 {
			t.Errorf("%s has the body %s", name, data)
		}
		if err != nil || !ok || !reflect.DeepEqual(query, want.query) || !reflect.DeepEqual(body, want.body) || !reflect.DeepEqual(r.Header, headers) {
			t.Errorf("%s with query %v, body %v and %d headers, %v", name, query, body, len(r.Header), err)
		}
		return reply(500, "", nil), nil
	})
	ctx := t.Context()
	_, _ = ReadAccount(ctx, key, service)
	_, _ = readOrders(ctx, key, service)
	_, _ = readPositions(ctx, key, service)
	_, _ = findOrder(ctx, key, service, ours.ID)
	_, _, _ = placeOrder(ctx, key, service, ours)
	for name := range allowed {
		if seen[name] != 1 {
			t.Errorf("%s was sent %d times", name, seen[name])
		}
	}
	if len(ours.ID) > 128 {
		t.Error("the ID is longer than the documentation allows")
	}
}

func TestOnlyADocumentedErrorMeansThatAlpacaDoesNotKnowTheOrder(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		found  bool
		want   error
	}{
		"found":               {200, noFill, true, nil},
		"not found":           {404, notFound, false, nil},
		"empty 404":           {404, "", false, ErrUnreachable},
		"HTML 404":            {404, "<html>404</html>", false, ErrUnreachable},
		"404 without a code":  {404, `{"message":"Not Found"}`, false, ErrUnreachable},
		"404 of another code": {404, `{"code":42210000,"message":"order not found"}`, false, ErrUnreachable},
		"code 404 with 500":   {500, notFound, false, ErrUnreachable},
		"code 404 with 200":   {200, notFound, false, ErrUnreachable},
		"401":                 {401, "", false, ErrKeyRefused},
		"403":                 {403, "", false, ErrKeyRefused},
		"429":                 {429, "", false, ErrTooManyRequests},
		"500":                 {500, "", false, ErrUnreachable},
		"redirect":            {302, noFill, false, ErrUnreachable},
		"broken JSON":         {200, `{"id":`, false, ErrUnreachable},
		"null":                {200, `null`, false, ErrUnreachable},
		"another order":       {200, strings.Replace(noFill, ownID, "ms-other", 1), false, ErrUnreachable},
	} {
		got, err := findOrder(t.Context(), key, network(func(*http.Request) (*http.Response, error) { return reply(c.status, c.body, nil), nil }), ownID)
		if err != c.want || (got != nil) != c.found {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if got, err := findOrder(t.Context(), key, network(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded }), ownID); got != nil || err != ErrUnreachable {
		t.Errorf("no answer: %+v, %v", got, err)
	}
}

func TestTheAnswerToAnOrderIsAcceptedOrRefusedOrUnclear(t *testing.T) {
	const reason = `{"code":40310000,"message":"insufficient buying power"}`
	with := func(old, new string) string { return strings.Replace(noFill, old, new, 1) }
	for name, c := range map[string]struct {
		status  int
		body    string
		placed  bool
		refusal string
		want    error
	}{
		"accepted":            {200, noFill, true, "", nil},
		"201":                 {201, noFill, false, "", ErrUnreachable},
		"204":                 {204, "", false, "", ErrUnreachable},
		"another ID of ours":  {200, with(ownID, "ms-other"), false, "", ErrUnreachable},
		"other content":       {200, with(`"qty":"1"`, `"qty":"2"`), false, "", ErrUnreachable},
		"no ID of Alpaca":     {200, with(thatID, ""), false, "", ErrUnreachable},
		"status in two words": {200, with(`"new"`, `"new order"`), false, "", ErrUnreachable},
		"no filled quantity":  {200, with(`"filled_qty":"0"`, `"filled_qty":null`), false, "", ErrUnreachable},
		"broken JSON":         {200, `{"id":`, false, "", ErrUnreachable},
		"a repeated key":      {200, with(`"SPY"`, `"`+key.Secret+`"`), false, "", ErrUnreachable},
		"400":                 {400, reason, false, "insufficient buying power", nil},
		"403":                 {403, reason, false, "insufficient buying power", nil},
		"422":                 {422, reason, false, "insufficient buying power", nil},
		"422 without a body":  {422, "", false, "Alpaca refused the order and gave no readable reason.", nil},
		"403 above 64 KB":     {403, reason + strings.Repeat(" ", maxBody), false, "", ErrUnreachable},
		"401":                 {401, reason, false, "", ErrKeyRefused},
		"408":                 {408, reason, false, "", ErrUnreachable},
		"429":                 {429, reason, false, "", ErrTooManyRequests},
		"redirect":            {307, noFill, false, "", ErrUnreachable},
		"500":                 {500, reason, false, "", ErrUnreachable},
	} {
		calls := 0
		placed, refusal, err := placeOrder(t.Context(), key, network(func(*http.Request) (*http.Response, error) {
			calls++
			return reply(c.status, c.body, http.Header{"Location": {"/v2/orders"}}), nil
		}), waitingOrder(false))
		if (placed != nil) != c.placed || refusal != c.refusal || err != c.want || calls != 1 {
			t.Errorf("%s: %+v, %q, %v after %d requests", name, placed, refusal, err, calls)
		}
	}
}

func TestTheReasonOfARefusalIsShortAndHoldsNoKey(t *testing.T) {
	const none = "Alpaca refused the order and gave no readable reason."
	overlap := Key{ID: "ab", Secret: "xaby"}
	for name, c := range map[string]struct {
		key           Key
		message, want string
	}{
		"both parts":           {key, "for " + key.ID + " and " + key.Secret + ".", "for [key] and [key]."},
		"300 characters":       {key, strings.Repeat("ä", 300), strings.Repeat("ä", 300)},
		"301 characters":       {key, strings.Repeat("ä", 301), strings.Repeat("ä", 300)},
		"the key at the cut":   {key, strings.Repeat("a", 295) + key.Secret, strings.Repeat("a", 295) + "[key]"},
		"cut inside the key":   {key, strings.Repeat("a", 298) + key.Secret, strings.Repeat("a", 298) + "[k"},
		"the ID in the secret": {overlap, "x xaby ab", "x [key] [key]"},
		"a key in the word":    {Key{ID: "key", Secret: "other"}, "a key", none},
		"no text":              {key, " ", none},
	} {
		data, err := json.Marshal(map[string]any{"code": 40310000, "message": c.message})
		if err != nil {
			t.Fatal(err)
		}
		if got := refusalText(c.key, data); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := refusalText(key, []byte("<html>"+key.Secret)); got != none {
		t.Error(got)
	}
}

func TestAFoundOrderIsOursOnlyAfterWeSentIt(t *testing.T) {
	const text = "buy 1 SPY market day"
	other := strings.Replace(noFill, `"qty":"1"`, `"qty":"2"`, 1)
	for name, c := range map[string]struct {
		ours          *Record
		asked, listed string
		match         bool
		want          string
	}{
		"sent and listed":       {waitingOrder(true), noFill, noFill, true, ""},
		"sent, not listed yet":  {waitingOrder(true), noFill, ``, true, ""},
		"never sent":            {waitingOrder(false), noFill, noFill, false, "order: none in our record, " + text + " at Alpaca"},
		"never sent, no list":   {waitingOrder(false), noFill, ``, false, "order: none in our record, " + text + " at Alpaca"},
		"other content":         {waitingOrder(true), other, ``, false, "order: none in our record, buy 2 SPY market day at Alpaca"},
		"only the list has it":  {waitingOrder(true), ``, noFill, false, "order: none in our record, " + text + " at Alpaca"},
		"unknown to Alpaca":     {waitingOrder(true), ``, ``, false, ""},
		"known before the look": {knownOrder(), ``, noFill, true, ""},
	} {
		s := newService()
		l := Loop{Network: s, conn: Connection{key, accountID}}
		s.orders = `[` + c.asked + `]`
		expected, found, err := l.ask(t.Context(), c.ours)
		if err != nil || (found != nil) != (c.asked != "") || (len(s.calls) == 1) != (c.ours.State == "waiting") {
			t.Fatalf("%s: found %+v, %v, requests %v", name, found, err, s.calls)
		}
		s.orders = `[` + c.listed + `]`
		_, _, match, difference, err := l.round(t.Context(), expected, found)
		if err != nil || (match != nil) != c.match || difference != c.want {
			t.Errorf("%s: match %+v, %q, %v", name, match, difference, err)
		}
	}
}

// The tests below open a database.

func storeTestOrder(t *testing.T, d *sql.DB) {
	t.Helper()
	if err := db.Write(t.Context(), d, func(tx *sql.Tx) error { return StoreTestOrder(t.Context(), tx, accountID, time.Now()) }); err != nil {
		t.Fatal(err)
	}
}

func record(t *testing.T, d *sql.DB) *Record {
	t.Helper()
	r, _, err := Stored(t.Context(), d, accountID)
	if err != nil || r == nil {
		t.Fatalf("order %+v, %v", r, err)
	}
	return r
}

// posts counts the sent orders, also those that the service did not accept.
func (s *service) posts() (n int) {
	for _, call := range s.calls {
		if strings.HasPrefix(call, "POST ") {
			n++
		}
	}
	return n
}

// atTheLastCheck runs fn while the program reads the account directly before the order.
func (s *service) atTheLastCheck(fn func()) {
	reads := 0
	s.during = func(path string) {
		if path == "/v2/account" {
			if reads++; reads == 2 {
				fn()
			}
		}
	}
}

func TestACrashNeverDoublesOrLosesTheOrder(t *testing.T) {
	for name, c := range map[string]struct {
		crash          func(s *service, end func())
		sent, accepted bool // before the restart
	}{
		"before the time of sending is stored": {func(s *service, end func()) { s.atTheLastCheck(end) }, false, false},
		"before the request": {func(s *service, end func()) {
			s.post = func(func() *http.Response) (*http.Response, error) { end(); return nil, context.Canceled }
		}, true, false},
		"before the answer is stored": {func(s *service, end func()) {
			s.post = func(accept func() *http.Response) (*http.Response, error) { defer end(); return accept(), nil }
		}, true, true},
		"while the answer arrives": {func(s *service, end func()) {
			s.post = func(accept func() *http.Response) (*http.Response, error) {
				res := accept()
				end()
				res.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{"id":`), iotest.ErrReader(context.Canceled)))
				return res, nil
			}
		}, true, true},
	} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			storeTestOrder(t, d)
			s := newService()
			l, _ := newLoop(d, s)
			ctx, end := context.WithCancel(t.Context())
			defer end()
			c.crash(s, end)
			if err := l.look(ctx); err == nil {
				t.Errorf("%s: the program did not end", name)
			}
			if r := record(t, d); r.State != "waiting" || (r.SentAt != nil) != c.sent || (s.accepted == 1) != c.accepted {
				t.Errorf("%s: before the restart %+v with %d orders", name, r, s.accepted)
			}
			s.during, s.post = nil, nil
			l, log := newLoop(d, s)
			watch(l, 45*time.Second)
			if r := record(t, d); r.State != "known" || r.Status != "new" || r.AlpacaID == "" || r.Reason != "" || s.accepted != 1 || log.Len() != 0 {
				t.Errorf("%s: %+v with %d orders, log %q", name, r, s.accepted, log)
			}
			stored(t, name, d, 0, 0)
		})
	}
}

func TestAnOrderThatArrivesLateIsNotDoubled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeTestOrder(t, d)
		s := newService()
		s.hidden = true
		s.post = func(accept func() *http.Response) (*http.Response, error) {
			accept()
			return nil, context.DeadlineExceeded
		}
		l, _ := newLoop(d, s)
		look(t, l)
		for range 2 {
			time.Sleep(lookEvery)
			look(t, l)
			if r := record(t, d); r.State != "waiting" || r.Reason != failures[ErrUnreachable] {
				t.Fatalf("before the arrival %+v", r)
			}
		}
		s.hidden = false
		watch(l, time.Minute)
		if r := record(t, d); r.State != "known" || r.Reason != "" || s.accepted != 1 || s.posts() != 1 {
			t.Fatalf("%+v with %d orders", r, s.accepted)
		}
		stored(t, "a late order", d, 0, 0)
	})
}

// The question of a slow round is old at its end, so the 30 seconds count until the question.
func TestASlowRoundDoesNotShortenTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeTestOrder(t, d)
		s := newService()
		s.post = func(func() *http.Response) (*http.Response, error) { return reply(500, "", nil), nil }
		l, _ := newLoop(d, s)
		look(t, l)
		time.Sleep(29 * time.Second)
		s.during = func(path string) {
			if path == "/v2/positions" {
				time.Sleep(5 * time.Second)
			}
		}
		if look(t, l); s.posts() != 1 {
			t.Fatalf("%d tries after a question at 29 seconds", s.posts())
		}
		if look(t, l); s.posts() != 2 {
			t.Fatalf("%d tries after a question at 34 seconds", s.posts())
		}
	})
}

func TestOneAccountGetsOneTestOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		backups := []string{filepath.Join(t.TempDir(), "a.db"), filepath.Join(t.TempDir(), "b.db")}
		for _, path := range backups {
			if _, err := d.Exec(`VACUUM INTO ?`, path); err != nil {
				t.Fatal(err)
			}
		}
		storeTestOrder(t, d)
		first := record(t, d)
		time.Sleep(time.Second)
		storeTestOrder(t, d)
		if again := record(t, d); !reflect.DeepEqual(again, first) || first.ID != orderID(accountID) || first.text() != "buy 1 SPY market day" ||
			first.State != "waiting" || first.SentAt != nil || first.SendUntil.Sub(time.Now()) != 119*time.Second {
			t.Fatalf("stored %+v, then %+v", first, again)
		}
		s := newService()
		l, _ := newLoop(d, s)
		watch(l, 9*time.Second)
		known := record(t, d)
		storeTestOrder(t, d)
		watch(l, time.Minute)
		if again := record(t, d); known.State != "known" || !reflect.DeepEqual(again, known) || s.accepted != 1 {
			t.Fatalf("%+v, then %+v with %d orders", known, again, s.accepted)
		}
		for i, path := range backups { // from before the order
			old, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { old.Close() })
			if i == 1 {
				storeTestOrder(t, old)
			}
			l, _ := newLoop(old, s)
			watch(l, 3*time.Minute)
			stored(t, "a restored database", old, 1, 1)
			if i == 1 {
				if r := record(t, old); r.State != "waiting" || r.SentAt != nil || r.Reason != reasonStop {
					t.Errorf("the restored order %+v", r)
				}
			}
			if s.posts() != 1 {
				t.Errorf("%d orders after the restore", s.posts())
			}
		}
	})
}

func TestARefusedOrExpiredOrderCanBeTriedAgain(t *testing.T) {
	for _, state := range []string{"refused", "expired"} {
		for _, late := range []bool{false, true} { // the first order arrives after its end in our record
			synctest.Test(t, func(t *testing.T) {
				d := connected(t)
				storeTestOrder(t, d)
				s := newService()
				var arrive func() *http.Response
				status, tries, reason := 422, 1, "an invented reason"
				if state == "expired" {
					status, tries, reason = 500, 4, reasonLate+" The last cause was: Alpaca gave no usable answer."
				}
				s.post = func(accept func() *http.Response) (*http.Response, error) {
					arrive = accept
					return reply(status, `{"code":42210000,"message":"an invented reason"}`, nil), nil
				}
				l, _ := newLoop(d, s)
				watch(l, 124*time.Second)
				old := record(t, d)
				if old.State != state || old.Reason != reason || old.SentAt == nil || s.posts() != tries {
					t.Fatalf("%s: %+v after %d tries", state, old, s.posts())
				}
				s.post = nil
				if late {
					arrive()
				}
				storeTestOrder(t, d)
				if r := record(t, d); r.State != "waiting" || r.Reason != "" || r.ID != old.ID || !r.SentAt.Equal(*old.SentAt) || !r.SendUntil.After(old.SendUntil) {
					t.Fatalf("%s: waiting again as %+v", state, r)
				}
				watch(l, 45*time.Second)
				if r := record(t, d); r.State != "known" || s.accepted != 1 {
					t.Errorf("%s, late %v: %+v with %d orders", state, late, r, s.accepted)
				}
				stored(t, state, d, 0, 0)
			})
		}
	}
}

func TestNoOrderLeavesForAnotherAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeTestOrder(t, d)
		s := newService()
		own := s.account
		s.atTheLastCheck(func() { s.account = strings.Replace(own, accountID, thatID, 1) })
		l, _ := newLoop(d, s)
		look(t, l)
		check := func(when, state string) {
			t.Helper()
			r := record(t, d)
			if r.State != state || r.SentAt != nil || !strings.Contains(r.Reason, "Disconnect, and connect the account again.") || s.posts() != 0 {
				t.Fatalf("%s: %+v after %d tries", when, r, s.posts())
			}
		}
		check("changed between the check and the order", "waiting")
		s.during = nil
		l, _ = newLoop(d, s)
		watch(l, 3*time.Minute) // the other account does not know the order, which says nothing about ours
		check("after a restart", "waiting")
		s.account = own
		watch(l, time.Second)
		check("after the last time", "expired")
	})
}

func TestAnOrderWaitsForEachCondition(t *testing.T) {
	account := func(old, new string) func(*testing.T, *sql.DB, *service) {
		return func(_ *testing.T, _ *sql.DB, s *service) { s.account = strings.Replace(s.account, old, new, 1) }
	}
	for name, c := range map[string]struct {
		set    func(*testing.T, *sql.DB, *service)
		reason string
	}{
		"open stop": {func(t *testing.T, d *sql.DB, _ *service) {
			change(t, d, `INSERT INTO alpaca_stops (account_id, started_at, difference) VALUES ('`+accountID+`', '2000-01-01T00:00:00.000000Z', 'an invented difference')`)
		}, reasonStop},
		"first sight of a difference": {func(_ *testing.T, _ *sql.DB, s *service) { s.positions = `[` + spy + `]` }, reasonDifference},
		"order list missing":          {func(_ *testing.T, _ *sql.DB, s *service) { s.orders = `null` }, failures[ErrUnreachable]},
		"positions missing":           {func(_ *testing.T, _ *sql.DB, s *service) { s.positions = `null` }, failures[ErrUnreachable]},
		"refused key":                 {func(_ *testing.T, _ *sql.DB, s *service) { s.status = 401 }, failures[ErrKeyRefused]},
		"blocked account":             {account(`"status"`, `"account_blocked":true,"status"`), reasonBlocked},
		"blocked trading":             {account(`"status"`, `"trading_blocked":true,"status"`), reasonBlocked},
		"suspended by the user":       {account(`"status"`, `"trade_suspended_by_user":true,"status"`), reasonBlocked},
		"another status":              {account("ACTIVE", "ACCOUNT_UPDATED"), reasonBlocked},
	} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			storeTestOrder(t, d)
			s := newService()
			c.set(t, d, s)
			l, log := newLoop(d, s)
			look(t, l)
			if r := record(t, d); r.State != "waiting" || r.SentAt != nil || r.Reason != c.reason || s.posts() != 0 {
				t.Errorf("%s: %+v after %d tries", name, r, s.posts())
			}
			good := newService() // the cause is gone
			s.account, s.orders, s.positions, s.status = good.account, good.orders, good.positions, 200
			change(t, d, `DELETE FROM alpaca_stops`)
			time.Sleep(lookEvery)
			look(t, l)
			if r := record(t, d); r.State != "known" || r.Reason != "" || s.accepted != 1 || log.Len() != 0 {
				t.Errorf("%s: afterwards %+v with %d orders, log %q", name, r, s.accepted, log)
			}
		})
	}
}

func TestAnOrderDoesNotLeaveAfterItsLastTime(t *testing.T) {
	for name, c := range map[string]struct{ positions, reason string }{
		"complete round":    {`[]`, reasonLate},
		"positions missing": {`null`, reasonLate + " The last cause was: Alpaca gave no usable answer."},
	} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			storeTestOrder(t, d)
			s := newService()
			s.positions = c.positions
			time.Sleep(sendWithin)
			l, _ := newLoop(d, s)
			look(t, l)
			if r := record(t, d); r.State != "expired" || r.SentAt != nil || r.Reason != c.reason || s.posts() != 0 {
				t.Errorf("%s: %+v after %d tries", name, r, s.posts())
			}
		})
	}
}

// Each change happens after the last look at the account, so only the transaction before the order can see it.
func TestAChangeDirectlyBeforeTheOrderStopsIt(t *testing.T) {
	for name, set := range map[string]func(*testing.T, *sql.DB){
		"disconnected":    func(t *testing.T, d *sql.DB) { connect(t, d, nil) },
		"another account": func(t *testing.T, d *sql.DB) { connect(t, d, nil); connect(t, d, thatID) },
		"a new stop": func(t *testing.T, d *sql.DB) {
			change(t, d, `INSERT INTO alpaca_stops (account_id, started_at, difference) VALUES ('`+accountID+`', '2000-01-01T00:00:00.000000Z', 'x')`)
		},
		"last time over": func(t *testing.T, d *sql.DB) {
			change(t, d, `UPDATE alpaca_orders SET send_until = '1999-12-31T00:00:00.000000Z'`)
		},
		"no longer waiting": func(t *testing.T, d *sql.DB) { change(t, d, `UPDATE alpaca_orders SET state = 'expired'`) },
	} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			storeTestOrder(t, d)
			s := newService()
			s.atTheLastCheck(func() { set(t, d) })
			l, _ := newLoop(d, s)
			look(t, l)
			if r := record(t, d); r.SentAt != nil || s.posts() != 0 {
				t.Errorf("%s: %+v after %d tries", name, r, s.posts())
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeTestOrder(t, d)
		change(t, d, `CREATE TRIGGER refuse_sent BEFORE UPDATE OF sent_at ON alpaca_orders BEGIN SELECT RAISE(ABORT, 'store refused'); END`)
		s := newService()
		l, _ := newLoop(d, s)
		if err := l.look(t.Context()); err == nil || s.posts() != 0 {
			t.Errorf("a failed store: %v after %d tries", err, s.posts())
		}
	})
}

// A difference that is new in each round never becomes a stop, and still no order may leave.
func TestNoOrderLeavesWhileTheDifferenceChanges(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeTestOrder(t, d)
		s := newService()
		rounds := 0
		s.during = func(path string) {
			if path == "/v2/positions" {
				rounds++
				s.positions = fmt.Sprintf(`[{"symbol":"X%d","side":"long","qty":"1"}]`, rounds)
			}
		}
		l, _ := newLoop(d, s)
		watch(l, 34*time.Second)
		if r := record(t, d); rounds != 7 || r.State != "waiting" || r.SentAt != nil || r.Reason != reasonDifference || s.posts() != 0 {
			t.Fatalf("%+v after %d rounds and %d tries", r, rounds, s.posts())
		}
		stored(t, "changing differences", d, 0, 0)
	})
}

func TestTooManyRequestsPauseTheLoopAtEachStep(t *testing.T) {
	limit := func(s *service) func() { return func() { s.status = 429 } }
	for name, set := range map[string]func(*service){
		"question": func(s *service) { limit(s)() },
		"account":  func(s *service) { s.atTheLastCheck(limit(s)) },
		"order": func(s *service) {
			s.post = func(func() *http.Response) (*http.Response, error) { return reply(429, "", nil), nil }
		},
		"question after a refusal": func(s *service) {
			s.post = func(accept func() *http.Response) (*http.Response, error) {
				accept()
				s.status = 429
				return reply(422, "", nil), nil
			}
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			storeTestOrder(t, d)
			s := newService()
			set(s)
			l, _ := newLoop(d, s)
			look(t, l)
			before := len(s.calls)
			s.status, s.during, s.post = 200, nil, nil
			watch(l, 59*time.Second)
			if r := record(t, d); len(s.calls) != before || r.Reason != failures[ErrTooManyRequests] {
				t.Errorf("%s: %d requests in the pause, %+v", name, len(s.calls)-before, r)
			}
			watch(l, 6*time.Second)
			if r := record(t, d); r.State != "known" || s.accepted != 1 {
				t.Errorf("%s: after the pause %+v with %d orders", name, r, s.accepted)
			}
		})
	}
}

func TestARefusalEndsTheOrderWithoutTheKey(t *testing.T) {
	for _, status := range []int{403, 422} {
		synctest.Test(t, func(t *testing.T) {
			d := connected(t)
			storeTestOrder(t, d)
			s := newService()
			s.post = func(func() *http.Response) (*http.Response, error) {
				return reply(status, `{"code":40310000,"message":"marked refusal `+key.ID+` `+key.Secret+` `+strings.Repeat("a", 400)+`"}`, nil), nil
			}
			l, log := newLoop(d, s)
			look(t, l)
			r := record(t, d)
			if r.State != "refused" || len(r.Reason) != 300 || !strings.HasPrefix(r.Reason, "marked refusal [key] [key] aaa") {
				t.Fatalf("%d: %+v", status, r)
			}
			if want := []string{"POST /v2/orders", "GET /v2/orders:by_client_order_id?client_order_id=" + r.ID}; !slices.Equal(s.calls[len(s.calls)-2:], want) {
				t.Errorf("%d: the last requests are %v", status, s.calls)
			}
			s.positions = `[` + spy + `]` // a later stop sends a message
			watch(l, 70*time.Second)
			stored(t, "a stop after a refusal", d, 1, 1)
			var event string
			if err := d.QueryRow(`SELECT event FROM alert_deliveries`).Scan(&event); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(event, "marked refusal") || log.Len() != 0 || s.posts() != 1 {
				t.Errorf("%d: message %s, log %q, %d tries", status, event, log, s.posts())
			}
		})
	}
}

// A refusal counts only when Alpaca does not know the order.
func TestARefusedOrderThatAlpacaKnowsIsTakenOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		storeTestOrder(t, d)
		s := newService()
		s.post = func(accept func() *http.Response) (*http.Response, error) { accept(); return reply(422, "", nil), nil }
		l, _ := newLoop(d, s)
		watch(l, 9*time.Second)
		if r := record(t, d); r.State != "known" || r.Reason != "" || s.accepted != 1 {
			t.Fatalf("%+v with %d orders", r, s.accepted)
		}
		stored(t, "a known order", d, 0, 0)
	})
}

// ledger returns every row of the paper book.
func ledger(t *testing.T, d *sql.DB) (all []string) {
	t.Helper()
	for _, table := range []string{"ledger_account", "ledger_positions", "ledger_trades", "ledger_journal", "ledger_requests"} {
		rows, err := d.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		names, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values, into := make([]any, len(names)), make([]any, len(names))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			all = append(all, table+fmt.Sprint(values))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return all
}

func TestAFilledOrderDoesNotChangeThePaperBook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := connected(t)
		change(t, d, `INSERT INTO ledger_account (id, starting_balance, cash, created_at) VALUES (1, 10000, 10000, '2000-01-01T00:00:00.000000Z')`)
		before := ledger(t, d)
		storeTestOrder(t, d)
		s := newService()
		l, _ := newLoop(d, s)
		look(t, l)
		s.orders = strings.NewReplacer(`"new"`, `"filled"`, `"filled_qty":"0"`, `"filled_qty":"1","filled_avg_price":"512.12"`).Replace(s.orders)
		s.positions = `[` + spy + `]`
		watch(l, 9*time.Second)
		if r := record(t, d); r.Status != "filled" || r.FilledQty != "1" || r.AveragePrice != "512.12" {
			t.Fatalf("%+v", r)
		}
		if after := ledger(t, d); len(before) != 1 || !slices.Equal(after, before) {
			t.Fatalf("the paper book was %v and is %v", before, after)
		}
		stored(t, "a filled order", d, 0, 0)
	})
}

func TestAStartOfAnyVersionChangesNoOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		names, err := fs.Glob(migrations.SQLite, "*.sql")
		if err != nil {
			t.Fatal(err)
		}
		later := fstest.MapFS{fmt.Sprintf("%03d_later.sql", len(names)+1): {Data: []byte(`CREATE TABLE later (x INTEGER)`)}}
		for _, name := range names {
			data, err := fs.ReadFile(migrations.SQLite, name)
			if err != nil {
				t.Fatal(err)
			}
			later[name] = &fstest.MapFile{Data: data}
		}
		d := connected(t)
		storeTestOrder(t, d)
		s := newService()
		s.post = func(func() *http.Response) (*http.Response, error) { return reply(500, "", nil), nil }
		for _, state := range []string{"waiting", "known"} {
			l, _ := newLoop(d, s)
			watch(l, 31*time.Second)
			s.post = nil
			before := record(t, d)
			for name, files := range map[string]fs.FS{"the same version": migrations.SQLite, "a later version": later} {
				if err := db.MigrateSQLite(t.Context(), d, files); err != nil {
					t.Fatal(name, err)
				}
				if after := record(t, d); before.State != state || !reflect.DeepEqual(after, before) {
					t.Fatalf("%s: %+v, then %+v", name, before, after)
				}
			}
		}
		l, _ := newLoop(d, s)
		watch(l, time.Minute)
		if s.accepted != 1 {
			t.Fatalf("%d orders", s.accepted)
		}
	})
}
