package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alpaca"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/migrations"
)

const (
	alpacaID     = "11111111-2222-3333-4444-555555555555"
	alpacaOther  = "99999999-2222-3333-4444-555555555555"
	alpacaFull   = `{"id":"` + alpacaID + `","account_number":"TEST12345","status":"ACTIVE","currency":"USD","equity":"100000.12"}`
	alpacaCheck  = `{"keyId":" invented-key-id ","secret":"invented-secret\n"}`
	alpacaStore  = `{"keyId":"invented-key-id","secret":"invented-secret","accountId":"` + alpacaID + `"}`
	alpacaRoute  = "/api/v1/operator/alpaca/key"
	alpacaCreate = "Create a key in the test account."
	alpacaLater  = "Try again later."
)

// alpacaFake is the network behind the address guard. It counts the requests.
type alpacaFake struct {
	calls, status int
	body          string
	err           error
	during        func() // runs while the request is under way
}

func (f *alpacaFake) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls++
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: f.status, Header: http.Header{"Location": {"https://other.invalid/"}}, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func alpacaServer(d *sql.DB) (*Server, *alpacaFake, *bytes.Buffer) {
	log := &bytes.Buffer{}
	s := New(Config{OperatorToken: "op"}, queue.NewDB(d), slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	f := &alpacaFake{status: 200, body: alpacaFull}
	s.alpacaNetwork = f
	return s, f, log
}

func sendKey(s *Server, method, body string) *httptest.ResponseRecorder {
	return send(s, method, alpacaRoute, body, "Authorization", "Bearer op")
}

func storedSettings(t *testing.T, d *sql.DB) settings.Snapshot {
	t.Helper()
	snap, err := settings.Load(t.Context(), d)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func alpacaValues(id, number string) map[string]any {
	return map[string]any{settings.AlpacaKeyID: "invented-key-id", settings.AlpacaSecret: "invented-secret", settings.AlpacaAccount: map[string]any{"id": id, "number": number}}
}

// refused checks the code, the recovery in the text and that the settings stay equal to want.
func refused(t *testing.T, name string, d *sql.DB, w *httptest.ResponseRecorder, code, recovery string, want settings.Snapshot) {
	t.Helper()
	if answer(w) != code || !strings.Contains(w.Body.String(), recovery) {
		t.Errorf("%s: got %d %s, want %s with %q", name, w.Code, w.Body, code, recovery)
	}
	if got := storedSettings(t, d); !reflect.DeepEqual(got, want) {
		t.Errorf("%s changed the settings: %v, want %v", name, got, want)
	}
}

func TestAlpacaKeyNeedsAnAcceptedAnswer(t *testing.T) {
	d := testutil.DB(t)
	s, f, _ := alpacaServer(d)
	if w := send(s, "PATCH", "/api/v1/settings", `{"port":8787}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	before := storedSettings(t, d)
	with := func(old, new string) string { return strings.Replace(alpacaFull, old, new, 1) }
	for name, c := range map[string]struct {
		status         int
		body           string
		err            error
		code, recovery string
	}{
		"401":                {401, "{}", nil, "422 alpaca_key_refused", alpacaCreate},
		"403":                {403, "{}", nil, "422 alpaca_key_refused", alpacaCreate},
		"429":                {429, "{}", nil, "502 alpaca_unreachable", alpacaLater},
		"500":                {500, alpacaFull, nil, "502 alpaca_unreachable", alpacaLater},
		"redirect":           {307, alpacaFull, nil, "502 alpaca_unreachable", alpacaLater},
		"timeout":            {0, "", context.DeadlineExceeded, "502 alpaca_unreachable", alpacaLater},
		"empty object":       {200, "{}", nil, "502 alpaca_unreachable", alpacaLater},
		"empty id":           {200, with(alpacaID, ""), nil, "502 alpaca_unreachable", alpacaLater},
		"id in another form": {200, with(alpacaID, "account-1"), nil, "502 alpaca_unreachable", alpacaLater},
		"broken JSON":        {200, `{"id":`, nil, "502 alpaca_unreachable", alpacaLater},
		"above 64 KB":        {200, alpacaFull + strings.Repeat(" ", 64<<10), nil, "502 alpaca_unreachable", alpacaLater},
		"invalid status":     {200, with("ACTIVE", "A B"), nil, "502 alpaca_unreachable", alpacaLater},
		"invalid currency":   {200, with("USD", "$"), nil, "502 alpaca_unreachable", alpacaLater},
		"invalid value":      {200, with("100000.12", "1e9"), nil, "502 alpaca_unreachable", alpacaLater},
		"invalid number":     {200, with("TEST12345", "TEST 1"), nil, "502 alpaca_unreachable", alpacaLater},
	} {
		f.status, f.body, f.err = c.status, c.body, c.err
		for _, body := range []string{alpacaCheck, alpacaStore} {
			f.calls = 0
			refused(t, name, d, sendKey(s, "PUT", body), c.code, c.recovery, before)
			if f.calls != 1 {
				t.Errorf("%s: %d requests", name, f.calls)
			}
		}
	}
}

func TestTheAlpacaKeyIsNotStoredWithoutTheCheck(t *testing.T) {
	d := testutil.DB(t)
	s, f, _ := alpacaServer(d)
	for _, body := range []string{`{"ALPACA_PAPER_KEY_ID":"invented-key-id"}`, `{"ALPACA_PAPER_SECRET":"invented-secret"}`, `{"ALPACA_PAPER_SECRET":null}`,
		`{"ALPACA_PAPER_ACCOUNT":{"id":"` + alpacaID + `","number":""}}`, `{"port":8787,"ALPACA_PAPER_KEY_ID":"invented-key-id"}`} {
		refused(t, body, d, send(s, "PATCH", "/api/v1/settings", body), "400 invalid_setting", "only through its operator route", settings.Snapshot{Values: map[string]any{}})
	}
	if w := sendKey(s, "PUT", alpacaCheck); w.Code != 200 || f.calls != 1 {
		t.Fatal(w.Code, w.Body, f.calls)
	}
	if got := storedSettings(t, d); got.Revision != 0 || len(got.Values) != 0 {
		t.Fatal("the first form stored", got)
	}
}

func TestAMalformedAlpacaKeySendsNoRequest(t *testing.T) {
	d := testutil.DB(t)
	s, f, _ := alpacaServer(d)
	bodies := []string{`{}`, `{"keyId":`, `{"keyId":1,"secret":"invented-secret"}`,
		`{"keyId":"invented-key-id","secret":"invented-secret","accountId":""}`, `{"keyId":"invented-key-id","secret":"invented-secret","accountId":"account-1"}`,
		alpacaStore[:1] + strings.Repeat(" ", 4<<10) + alpacaStore[1:]}
	for _, value := range []string{``, ` `, `invented key`, `invented\nkey`, `invented\u0000key`, `invented-schlüssel`, strings.Repeat("a", 201)} {
		bodies = append(bodies, `{"keyId":"`+value+`","secret":"invented-secret"}`, `{"keyId":"invented-key-id","secret":"`+value+`"}`,
			`{"keyId":"`+value+`","secret":"invented-secret","accountId":"`+alpacaID+`"}`)
	}
	for _, body := range bodies {
		refused(t, body, d, sendKey(s, "PUT", body), "400 invalid_setting", "Copy the key again.", settings.Snapshot{Values: map[string]any{}})
	}
	for _, token := range []string{"", "Bearer wrong"} {
		if w := send(s, "PUT", alpacaRoute, alpacaStore, "Authorization", token); w.Code != 401 {
			t.Errorf("token %q answers %d", token, w.Code)
		}
	}
	if f.calls != 0 {
		t.Fatalf("%d requests left", f.calls)
	}
	if w := sendKey(s, "PUT", `{"keyId":"`+strings.Repeat("a", 200)+`","secret":"!~"}`); w.Code != 200 {
		t.Fatal("a key of 200 characters:", w.Code, w.Body)
	}
}

func TestTheOperatorConfirmsTheAlpacaAccount(t *testing.T) {
	for _, c := range []struct{ body, first, number, end string }{
		{alpacaFull, `{"account":{"currency":"USD","id":"` + alpacaID + `","number":"TEST12345","status":"ACTIVE","value":"100000.12"}}`, "TEST12345", "2345"},
		{`{"id":"` + alpacaID + `","status":"PAPER_ONLY"}`, `{"account":{"currency":"","id":"` + alpacaID + `","number":"","status":"PAPER_ONLY","value":""}}`, "", ""},
		{strings.Replace(alpacaFull, "TEST12345", "1234", 1), `{"account":{"currency":"USD","id":"` + alpacaID + `","number":"1234","status":"ACTIVE","value":"100000.12"}}`, "1234", ""},
	} {
		d := testutil.DB(t)
		s, f, _ := alpacaServer(d)
		state := func(want string) {
			t.Helper()
			if w := send(s, "GET", "/api/v1/alpaca", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
				t.Fatalf("the state is %d %s, want %s", w.Code, w.Body, want)
			}
		}
		f.body = c.body
		w := sendKey(s, "PUT", alpacaCheck)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != c.first || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code, w.Body, w.Header())
		}
		state(`{"connected":false,"numberEnd":""}`)

		f.body = strings.Replace(c.body, alpacaID, alpacaOther, 1)
		refused(t, "another account", d, sendKey(s, "PUT", alpacaStore), "409 alpaca_account_changed", "Check the key again.", settings.Snapshot{Values: map[string]any{}})

		f.body, f.calls = c.body, 0
		w = sendKey(s, "PUT", alpacaStore)
		if want := `{"changed":["ALPACA_PAPER_ACCOUNT","ALPACA_PAPER_KEY_ID","ALPACA_PAPER_SECRET"],"ok":true,"revision":1}`; w.Code != 200 || strings.TrimSpace(w.Body.String()) != want || f.calls != 1 {
			t.Fatal(w.Code, w.Body, f.calls)
		}
		if got, want := storedSettings(t, d), (settings.Snapshot{Revision: 1, Values: alpacaValues(alpacaID, c.number)}); !reflect.DeepEqual(got, want) {
			t.Fatalf("stored %v, want %v", got, want)
		}
		state(`{"cash":"","connected":true,"failure":"","lastRound":null,"numberEnd":"` + c.end + `","order":null,"positions":[],"stop":null,"value":""}`)
		if f.calls != 1 {
			t.Fatal("the state sent a request")
		}
	}
}

func TestAConnectedAlpacaAccountIsNotReplaced(t *testing.T) {
	d := testutil.DB(t)
	s, f, _ := alpacaServer(d)
	connect := func() {
		if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, alpacaValues(alpacaOther, "OTHER999"), nil); err != nil {
			t.Error(err)
		}
	}
	// another request connects its account between the read and the write
	f.during = connect
	w := sendKey(s, "PUT", alpacaStore)
	want := settings.Snapshot{Revision: 1, Values: alpacaValues(alpacaOther, "OTHER999")}
	refused(t, "connected during the request", d, w, "409 alpaca_connected", "Disconnect first.", want)
	f.calls = 0
	for _, body := range []string{alpacaCheck, alpacaStore} {
		refused(t, body, d, sendKey(s, "PUT", body), "409 alpaca_connected", "Disconnect first.", want)
	}
	if f.calls != 0 {
		t.Fatalf("%d requests left while an account is connected", f.calls)
	}
}

func TestAnAlpacaConnectionThatEndsInTheMiddleStoresNothing(t *testing.T) {
	d := testutil.DB(t)
	s, _, _ := alpacaServer(d)
	if _, err := d.Exec(`CREATE TRIGGER refuse_secret BEFORE INSERT ON settings WHEN NEW.key = 'ALPACA_PAPER_SECRET' BEGIN SELECT RAISE(ABORT, 'store refused'); END`); err != nil {
		t.Fatal(err)
	}
	refused(t, "a refused last write", d, sendKey(s, "PUT", alpacaStore), "500", "internal error", settings.Snapshot{Values: map[string]any{}})
	if _, err := d.Exec(`DROP TRIGGER refuse_secret`); err != nil {
		t.Fatal(err)
	}
	if w := sendKey(s, "PUT", alpacaStore); w.Code != 200 || storedSettings(t, d).Revision != 1 {
		t.Fatal("the recovery:", w.Code, w.Body)
	}
}

func TestTheAlpacaConnectionSurvivesEachStartUntilItIsRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ms.db")
	start := func(files fs.FS) (*Server, *sql.DB) {
		t.Helper()
		d, err := db.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		if err := db.MigrateSQLite(t.Context(), d, files); err != nil {
			t.Fatal(err)
		}
		s, _, _ := alpacaServer(d)
		return s, d
	}
	names, err := fs.Glob(migrations.SQLite, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	later := fstest.MapFS{fmt.Sprintf("%03d_later.sql", len(names)+1): {Data: []byte("CREATE TABLE later (x INTEGER);")}}
	for _, name := range names {
		data, err := fs.ReadFile(migrations.SQLite, name)
		if err != nil {
			t.Fatal(err)
		}
		later[name] = &fstest.MapFile{Data: data}
	}

	s, d := start(migrations.SQLite)
	if w := sendKey(s, "PUT", alpacaStore); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	want := settings.Snapshot{Revision: 1, Values: alpacaValues(alpacaID, "TEST12345")}
	for _, step := range []struct {
		name  string
		files fs.FS
	}{{"a second start", migrations.SQLite}, {"a rebuild", migrations.SQLite}, {"a later version", later}} {
		d.Close()
		s, d = start(step.files)
		if got := storedSettings(t, d); !reflect.DeepEqual(got, want) {
			t.Fatalf("after %s: %v, want %v", step.name, got, want)
		}
	}

	w := sendKey(s, "DELETE", "")
	if want := `{"changed":["ALPACA_PAPER_ACCOUNT","ALPACA_PAPER_KEY_ID","ALPACA_PAPER_SECRET"],"ok":true,"revision":2}`; w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatal(w.Code, w.Body)
	}
	// without a connection, nothing changes
	w = sendKey(s, "DELETE", "")
	if want := `{"changed":[],"ok":true,"revision":2}`; w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Fatal(w.Code, w.Body)
	}
	if got := storedSettings(t, d); got.Revision != 2 || len(got.Values) != 0 {
		t.Fatal("after the removal:", got)
	}
	if w := sendKey(s, "PUT", alpacaStore); w.Code != 200 {
		t.Fatal("a new connection:", w.Code, w.Body)
	}
}

const (
	alpacaOrder    = `{"id":"` + alpacaOther + `","client_order_id":"ms-invented","symbol":"SPY","side":"buy","qty":"1","type":"market","time_in_force":"day","status":"new","filled_qty":"0","filled_avg_price":null,"filled_at":null}`
	alpacaNoAnswer = "Alpaca gave no usable answer. The program tries again."
)

// alpacaLists is a fake service for the loop. An answer by path is a body with the status 200, or a status alone.
type alpacaLists struct {
	mu     sync.Mutex
	answer map[string]any
	err    error
}

func (f *alpacaLists) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if status, ok := f.answer[r.URL.Path].(int); ok {
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(f.answer[r.URL.Path].(string)))}, nil
}

// watchedAlpaca is a server with a connected account and a stored order that Alpaca knows.
func watchedAlpaca(t *testing.T) (*Server, *alpacaLists, *sql.DB, *bytes.Buffer) {
	t.Helper()
	d := testutil.DB(t)
	s, _, log := alpacaServer(d)
	f := &alpacaLists{answer: map[string]any{"/v2/account": strings.Replace(alpacaFull, `"equity"`, `"cash":"99999.123456789","equity"`, 1),
		"/v2/orders": `[` + alpacaOrder + `]`, "/v2/positions": `[]`}}
	s.alpacaNetwork = f
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, alpacaValues(alpacaID, "TEST12345"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO alpaca_orders (id, account_id, kind, symbol, side, quantity, type, time_in_force, state, sent_at, send_until)
		VALUES ('ms-invented', ?, 'test', 'SPY', 'buy', '1', 'market', 'day', 'known', '2026-01-05T15:30:00.000000Z', '2026-01-05T15:32:00.000000Z')`, alpacaID); err != nil {
		t.Fatal(err)
	}
	return s, f, d, log
}

// runAlpaca starts the loop of s. The returned function ends it.
func runAlpaca(s *Server) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.RunAlpaca(ctx) }()
	return func() { cancel(); <-done }
}

func readJSON(t *testing.T, s *Server, path string) map[string]any {
	t.Helper()
	w := send(s, "GET", path, "")
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body, err)
	}
	return out
}

func TestTheAlpacaRouteShowsEachStateOfTheOrder(t *testing.T) {
	for _, c := range []struct {
		status, qty, price string
		reason             string // of our record
		open               bool
	}{
		{"filled", "1", "512.123456789", "", false},
		{"partially_filled", "0.4", "512.1", "", true},
		{"canceled", "0", "", "", false},
		{"expired", "0", "", "", false},
		{"rejected", "0", "", "an invented reason", false},
		{"held_for_moon", "0", "", "", true}, // an invented status
	} {
		synctest.Test(t, func(t *testing.T) {
			s, f, d, log := watchedAlpaca(t)
			if _, err := d.Exec(`UPDATE alpaca_orders SET reason = ?`, c.reason); err != nil {
				t.Fatal(err)
			}
			order, positions, filledAt := strings.Replace(alpacaOrder, `"new"`, `"`+c.status+`"`, 1), []any{}, any(nil)
			if c.price != "" {
				order = strings.NewReplacer(`"filled_qty":"0"`, `"filled_qty":"`+c.qty+`"`, `"filled_avg_price":null`, `"filled_avg_price":"`+c.price+`"`,
					`"filled_at":null`, `"filled_at":"2026-01-05T15:30:01Z"`).Replace(order)
				f.answer["/v2/positions"] = `[{"symbol":"SPY","side":"long","qty":"` + c.qty + `"}]`
				positions, filledAt = []any{map[string]any{"symbol": "SPY", "side": "long", "qty": c.qty}}, "2026-01-05T15:30:01Z"
			}
			f.answer["/v2/orders"] = `[` + order + `]`
			last := time.Now()
			end := runAlpaca(s)
			time.Sleep(9 * time.Second)
			end()
			got := readJSON(t, s, "/api/v1/alpaca")
			if c.open { // it is read every 5 seconds, and a final one every 60 seconds
				last = last.Add(5 * time.Second)
			}
			want := map[string]any{"connected": true, "numberEnd": "2345", "value": "100000.12", "cash": "99999.123456789", "positions": positions, "stop": nil, "failure": "",
				"lastRound": last.UTC().Format(time.RFC3339Nano), "order": map[string]any{"symbol": "SPY", "side": "buy", "qty": "1", "type": "market", "timeInForce": "day", "state": "known",
					"sentAt": "2026-01-05T15:30:00Z", "status": c.status, "filledQty": c.qty, "averagePrice": c.price, "filledAt": filledAt, "reason": c.reason}}
			if !reflect.DeepEqual(got, want) || log.Len() != 0 {
				t.Errorf("%s:\n got %v\nwant %v\nlog %q", c.status, got, want, log)
			}
		})
	}
}

func TestAFailedAlpacaRoundKeepsTheLastValues(t *testing.T) {
	for name, c := range map[string]struct {
		path   string
		answer any
		err    error
		want   string
	}{
		"refused key":         {"/v2/account", 401, nil, "Alpaca refused the key. Disconnect, and connect the account with a new key."},
		"429":                 {"/v2/orders", 429, nil, "Alpaca got too many requests. The program tries again after one minute."},
		"server error":        {"/v2/positions", 500, nil, alpacaNoAnswer},
		"timeout":             {"/v2/account", 200, context.DeadlineExceeded, alpacaNoAnswer},
		"broken list":         {"/v2/orders", `[{"qty":1}]`, nil, alpacaNoAnswer},
		"a list with the key": {"/v2/positions", `[{"symbol":"invented-secret","side":"long","qty":"1"}]`, nil, alpacaNoAnswer},
		"another account": {"/v2/account", strings.Replace(alpacaFull, alpacaID, alpacaOther, 1), nil,
			"The key now belongs to another account. Disconnect, and connect the account again."},
	} {
		synctest.Test(t, func(t *testing.T) {
			s, f, d, log := watchedAlpaca(t)
			if _, err := d.Exec(`INSERT INTO alpaca_stops (account_id, started_at, difference) VALUES (?, '2026-01-05T15:31:00.000000Z', 'an invented difference')`, alpacaID); err != nil {
				t.Fatal(err)
			}
			set := func(answer any, err error) any {
				f.mu.Lock()
				defer f.mu.Unlock()
				old := f.answer[c.path]
				f.answer[c.path], f.err = answer, err
				return old
			}
			end := runAlpaca(s)
			defer end()
			time.Sleep(time.Second)
			want := readJSON(t, s, "/api/v1/alpaca")
			if stop, _ := want["stop"].(map[string]any); want["lastRound"] == nil || want["failure"] != "" || stop["difference"] != "an invented difference" ||
				stop["startedAt"] != "2026-01-05T15:31:00Z" || stop["recovery"] != "Look at both sides, disconnect, and connect a new test account." {
				t.Fatalf("%s: before the failure %v", name, want)
			}
			good := set(c.answer, c.err)
			time.Sleep(5 * time.Second)
			want["failure"] = c.want
			if got := readJSON(t, s, "/api/v1/alpaca"); !reflect.DeepEqual(got, want) {
				t.Errorf("%s:\n got %v\nwant %v", name, got, want)
			}
			set(good, nil)
			time.Sleep(65 * time.Second)
			if got := readJSON(t, s, "/api/v1/alpaca"); got["failure"] != "" || got["lastRound"] == want["lastRound"] {
				t.Errorf("%s: after the recovery %v", name, got)
			}
			end()
			if log.Len() != 0 {
				t.Errorf("%s: log %q", name, log)
			}
		})
	}
}

func TestWithoutAnAlpacaAccountHealthStaysEqual(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := testutil.DB(t)
		s, f, log := alpacaServer(d)
		before := readJSON(t, s, "/api/v1/health")["degraded"]
		end := runAlpaca(s)
		time.Sleep(9 * time.Second)
		end()
		if after := readJSON(t, s, "/api/v1/health")["degraded"]; !reflect.DeepEqual(before, after) || f.calls != 0 || log.Len() != 0 {
			t.Fatalf("health %v, then %v, %d requests, log %q", before, after, f.calls, log)
		}
	})
}

func sendTestOrder(s *Server, token, query, body string) *httptest.ResponseRecorder {
	return send(s, "POST", "/api/v1/operator/alpaca/test-order"+query, body, "Authorization", "Bearer "+token)
}

// testOrder is the stored test order of the account, or nil.
func testOrder(t *testing.T, d *sql.DB) *alpaca.Record {
	t.Helper()
	order, _, err := alpaca.Stored(t.Context(), d, alpacaID)
	if err != nil {
		t.Fatal(err)
	}
	return order
}

func TestTheTestOrderNeedsATokenAnAccountAndNoStop(t *testing.T) {
	d := testutil.DB(t)
	s, f, _ := alpacaServer(d)
	refused(t, "no account", d, sendTestOrder(s, "op", "", ""), "409 alpaca_not_connected", "Connect a test account in Settings first.", storedSettings(t, d))
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, alpacaValues(alpacaID, "TEST12345"), nil); err != nil {
		t.Fatal(err)
	}
	before := storedSettings(t, d)
	refused(t, "wrong token", d, sendTestOrder(s, "wrong", "", ""), "401", "unauthorized", before)
	if _, err := d.Exec(`INSERT INTO alpaca_stops (account_id, started_at, difference) VALUES (?, '2026-01-05T15:31:00.000000Z', 'an invented difference')`, alpacaID); err != nil {
		t.Fatal(err)
	}
	refused(t, "stop", d, sendTestOrder(s, "op", "", ""), "409 alpaca_stopped", "Look at both sides, disconnect, and connect a new test account.", before)
	if _, err := d.Exec(`ALTER TABLE alpaca_stops RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	refused(t, "unread stop", d, sendTestOrder(s, "op", "", ""), "500", "", before)
	var rows int
	if err := d.QueryRow(`SELECT count(*) FROM alpaca_orders`).Scan(&rows); err != nil || rows != 0 || f.calls != 0 {
		t.Fatalf("%d orders stored, %d requests, %v", rows, f.calls, err)
	}
}

func TestNoRequestChangesTheTestOrder(t *testing.T) {
	const other = `{"symbol":"AAPL","side":"sell","qty":"100","type":"limit","id":"ms-other","account":"` + alpacaOther + `"}`
	d := testutil.DB(t)
	s, f, _ := alpacaServer(d)
	if _, _, err := settings.Write(t.Context(), d, settings.FromOperator, alpacaValues(alpacaID, "TEST12345"), nil); err != nil {
		t.Fatal(err)
	}
	settingsBefore := storedSettings(t, d)
	store := func(query, body string) *alpaca.Record {
		t.Helper()
		if w := sendTestOrder(s, "op", query, body); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"ok":true}` {
			t.Fatal(w.Code, w.Body)
		}
		return testOrder(t, d)
	}
	first := store("?symbol=AAPL&qty=100&side=sell", other)
	if first == nil || first.Symbol != "SPY" || first.Side != "buy" || first.Qty != "1" || first.Type != "market" || first.TimeInForce != "day" ||
		first.State != "waiting" || first.SentAt != nil || first.ID == "ms-other" {
		t.Fatalf("stored %+v", first)
	}
	for _, state := range []string{"waiting", "known"} {
		if _, err := d.Exec(`UPDATE alpaca_orders SET state = ?`, state); err != nil {
			t.Fatal(err)
		}
		first.State = state
		for _, body := range []string{"", other, `{"broken`} {
			if again := store("", body); !reflect.DeepEqual(again, first) {
				t.Errorf("%s with body %q: %+v, want %+v", state, body, again, first)
			}
		}
	}
	var rows int
	if err := d.QueryRow(`SELECT count(*) FROM alpaca_orders`).Scan(&rows); err != nil || rows != 1 || f.calls != 0 {
		t.Fatalf("%d orders stored, %d requests of the route, %v", rows, f.calls, err)
	}
	if got := storedSettings(t, d); !reflect.DeepEqual(got, settingsBefore) {
		t.Fatalf("the route changed the settings: %v, want %v", got, settingsBefore)
	}
}

func TestTheTestOrderGoesFromTheRouteToItsFill(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, d, log := watchedAlpaca(t)
		if _, err := d.Exec(`DELETE FROM alpaca_orders`); err != nil {
			t.Fatal(err)
		}
		f.answer["/v2/orders"] = `[]`
		var sent []map[string]any
		// it accepts every order, and the next reads show the fill
		s.alpacaNetwork = roundTrip(func(r *http.Request) (*http.Response, error) {
			reply := func(status int, body string) (*http.Response, error) {
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}
			if r.URL.Path == "/v2/orders:by_client_order_id" {
				return reply(404, `{"code":40410000,"message":"order not found"}`)
			}
			if r.Method != http.MethodPost {
				return f.RoundTrip(r)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			sent = append(sent, body)
			order := strings.Replace(alpacaOrder, "ms-invented", fmt.Sprint(body["client_order_id"]), 1)
			f.mu.Lock()
			defer f.mu.Unlock()
			f.answer["/v2/orders"] = `[` + strings.NewReplacer(`"new"`, `"filled"`, `"filled_qty":"0"`, `"filled_qty":"1"`, `"filled_avg_price":null`, `"filled_avg_price":"512.123456789"`,
				`"filled_at":null`, `"filled_at":"2026-01-05T15:30:01Z"`).Replace(order) + `]`
			f.answer["/v2/positions"] = `[{"symbol":"SPY","side":"long","qty":"1"}]`
			return reply(200, order)
		})
		end := runAlpaca(s)
		defer end()
		time.Sleep(time.Second)
		for range 2 {
			if w := sendTestOrder(s, "op", "", ""); w.Code != 200 {
				t.Fatal(w.Code, w.Body)
			}
		}
		if order, _ := readJSON(t, s, "/api/v1/alpaca")["order"].(map[string]any); order["state"] != "waiting" || order["sentAt"] != nil {
			t.Fatalf("after the route: %v", order)
		}
		time.Sleep(15 * time.Second)
		got := readJSON(t, s, "/api/v1/alpaca")
		order, _ := got["order"].(map[string]any)
		if order["sentAt"] == nil {
			t.Fatalf("no time of sending: %v", order)
		}
		delete(order, "sentAt")
		if want := map[string]any{"symbol": "SPY", "side": "buy", "qty": "1", "type": "market", "timeInForce": "day", "state": "known", "status": "filled",
			"filledQty": "1", "averagePrice": "512.123456789", "filledAt": "2026-01-05T15:30:01Z", "reason": ""}; !reflect.DeepEqual(order, want) {
			t.Errorf("order %v, want %v", order, want)
		}
		if want := []any{map[string]any{"symbol": "SPY", "side": "long", "qty": "1"}}; !reflect.DeepEqual(got["positions"], want) || got["stop"] != nil || got["failure"] != "" {
			t.Errorf("after the fill: %v", got)
		}
		if w := sendTestOrder(s, "op", "", ""); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		time.Sleep(2 * time.Minute)
		end()
		want := map[string]any{"symbol": "SPY", "side": "buy", "qty": "1", "type": "market", "time_in_force": "day", "client_order_id": testOrder(t, d).ID}
		if len(sent) != 1 || !reflect.DeepEqual(sent[0], want) || log.Len() != 0 {
			t.Errorf("sent %v, want one %v, log %q", sent, want, log)
		}
	})
}

func TestNoAnswerAndNoLogLineHoldsTheAlpacaKey(t *testing.T) {
	const id, secret = "MarkedKeyId", "MarkedSecret" // letters only, so a repeated key has the form of a number
	d := testutil.DB(t)
	s, f, log := alpacaServer(d)
	check := `{"keyId":"` + id + `","secret":"` + secret + `"}`
	store := check[:len(check)-1] + `,"accountId":"` + alpacaID + `"}`
	first := sendKey(s, "PUT", check)
	if !strings.Contains(first.Body.String(), "TEST12345") || !strings.Contains(first.Body.String(), alpacaID) {
		t.Fatal(first.Code, first.Body)
	}
	var seen strings.Builder
	note := func(w *httptest.ResponseRecorder) string {
		seen.WriteString(w.Body.String() + "\n")
		return answer(w)
	}
	for _, part := range []string{id, secret} {
		for _, status := range []int{200, 302, 401, 500} {
			f.status, f.body = status, strings.Replace(alpacaFull, "TEST12345", part, 1)
			for _, body := range []string{check, store} {
				if got := note(sendKey(s, "PUT", body)); !strings.HasPrefix(got, "422 ") && !strings.HasPrefix(got, "502 ") {
					t.Errorf("status %d with a repeated key answers %s", status, got)
				}
			}
		}
		f.err = errors.New("the header " + part + " was refused")
		note(sendKey(s, "PUT", check))
		f.err = nil
		note(sendKey(s, "PUT", `{"keyId":"`+part+`","secret":"`+part+" x"+`"}`))
		note(sendKey(s, "PUT", `{"keyId":"`+part+`","secret":`+part+`}`))
		note(send(s, "PATCH", "/api/v1/settings", `{"ALPACA_PAPER_SECRET":"`+part+`","port":1}`))
	}
	f.status, f.body = 200, strings.Replace(alpacaFull, alpacaID, alpacaOther, 1)
	if got := note(sendKey(s, "PUT", store)); got != "409 alpaca_account_changed" {
		t.Fatal(got)
	}
	f.body = alpacaFull
	if got := note(sendKey(s, "PUT", store)); got != "200" {
		t.Fatal(got)
	}
	note(sendKey(s, "PUT", store))
	for _, path := range []string{"/api/v1/alpaca", "/api/v1/settings", "/api/v1/health"} {
		if got := note(send(s, "GET", path, "")); got != "200" {
			t.Errorf("%s answers %s", path, got)
		}
	}
	note(send(s, "PATCH", "/api/v1/settings", `{"port":8787,"baseRevision":1}`))
	if _, err := d.Exec("ALTER TABLE settings RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	note(sendKey(s, "PUT", store))
	note(sendKey(s, "DELETE", ""))
	for _, mark := range []string{id, secret} {
		if strings.Contains(first.Body.String(), mark) {
			t.Error("the first answer holds", mark)
		}
	}
	for _, mark := range []string{id, secret, alpacaID, alpacaOther, "TEST12345"} {
		if strings.Contains(seen.String(), mark) {
			t.Errorf("an answer holds %s", mark)
		}
		if strings.Contains(log.String(), mark) {
			t.Errorf("a log line holds %s", mark)
		}
	}
	if !strings.Contains(log.String(), "request failed") {
		t.Error("the failed store is not logged, so the check of the log shows nothing")
	}
}
