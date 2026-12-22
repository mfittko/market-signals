package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/memory"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

func TestBotHealthSurvivesEngineTimeout(t *testing.T) {
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer eng.Close()
	st, _, _, _ := paperSetup(t, false)
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromOperator, map[string]any{"jobOwner.bot": "go"}, nil); err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(New(Config{EngineURL: eng.URL}, st, slog.Default()).Handler())
	defer hs.Close()
	code, h := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
	if code != 200 || h["bots"] == nil || h["engine"].(map[string]any)["reachable"] != false {
		t.Fatal(code, h)
	}
}

func TestResetHaltOnlyThroughTheOperatorRoute(t *testing.T) {
	pool := testutil.DB(t)
	hs := httptest.NewServer(New(Config{OperatorToken: "op"}, queue.NewDB(pool), slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(hs.Close)
	url := hs.URL + "/api/v1/operator/paper/reset-halt"
	ctx, at := t.Context(), time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	account := func() (halted bool, peak *float64, resets int) {
		t.Helper()
		if err := pool.QueryRowContext(ctx, `SELECT halted, peak_equity, (SELECT count(*) FROM ledger_journal WHERE action='reset')
			FROM ledger_account`).Scan(&halted, &peak, &resets); err != nil {
			t.Fatal(err)
		}
		return halted, peak, resets
	}
	unauthorized := func() {
		t.Helper()
		for _, token := range []string{"", "wrong"} {
			if code, _ := call(t, "POST", url, token, "", nil); code != http.StatusUnauthorized {
				t.Fatalf("token %q: got %d, want 401", token, code)
			}
		}
	}
	// The token check comes before the account check.
	unauthorized()
	if code, out := call(t, "POST", url, "op", "", nil); code != http.StatusServiceUnavailable {
		t.Fatal("reset without an account:", code, out)
	}
	if err := ledger.Seed(ctx, pool, 1000, at); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Open(ctx, pool, "open", ledger.OpenInput{Instrument: "WTI", Side: "long", Notional: 200, Price: 100,
		Leverage: 2, Stop: 95}, at); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Halt(ctx, pool, "stop", "test", at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE ledger_account SET peak_equity = 1200`); err != nil {
		t.Fatal(err)
	}
	unauthorized()
	if halted, _, resets := account(); !halted || resets != 0 {
		t.Fatal("a refused request reset the halt")
	}
	if code, out := call(t, "POST", url, "op", "", nil); code != http.StatusOK || out["ok"] != true {
		t.Fatal(code, out)
	}
	// The halt closed the position at its entry, so the new peak is the cash.
	if halted, peak, resets := account(); halted || peak == nil || *peak != 1000 || resets != 1 {
		t.Fatalf("after reset: halted %t, peak %v, resets %d", halted, peak, resets)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE ledger_account SET peak_equity = 1100`); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, "POST", url, "op", "", nil); code != http.StatusOK {
		t.Fatal(code, out)
	}
	if halted, peak, resets := account(); halted || *peak != 1100 || resets != 1 {
		t.Fatalf("a healthy account changed: halted %t, peak %v, resets %d", halted, *peak, resets)
	}
}

func TestResetBalanceRefusals(t *testing.T) {
	d, dir := testutil.DB(t), t.TempDir()
	hs := httptest.NewServer(New(Config{OperatorToken: "op", BackupDir: dir}, queue.NewDB(d), slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(hs.Close)
	ctx, at := t.Context(), time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	book := func() (s string) {
		t.Helper()
		check(d.QueryRowContext(ctx, `SELECT json_array((SELECT json_array(cash,peak_equity,halted) FROM ledger_account),
			(SELECT count(*) FROM ledger_positions WHERE closed_at IS NULL), (SELECT count(*) FROM ledger_trades),
			(SELECT count(*) FROM ledger_journal), (SELECT count(*) FROM ledger_requests))`).Scan(&s))
		return s
	}
	post := func(token string, want int, message string) {
		t.Helper()
		before := book()
		code, out := call(t, "POST", hs.URL+"/api/v1/operator/paper/reset-balance", token, "", nil)
		text, _ := out["error"].(string)
		if code != want || !strings.Contains(text, message) || (code == 200) != (out["ok"] == true) {
			t.Fatalf("got %d %v, want %d with %q", code, out, want, message)
		}
		if code != 200 && book() != before {
			t.Fatalf("a refused reset changed the book: %s, was %s", book(), before)
		}
	}
	backup := func(age time.Duration, marked bool) {
		t.Helper()
		folder := filepath.Join(dir, time.Now().Add(-age).Format(backupStamp))
		check(os.Mkdir(folder, 0o700))
		if marked {
			check(os.WriteFile(filepath.Join(folder, ".ms-backup"), nil, 0o600))
		}
	}
	owner := func(o string) {
		t.Helper()
		_, _, err := settings.Write(ctx, d, settings.FromOperator, map[string]any{"jobOwner.bot": o}, nil)
		check(err)
	}

	post("", 401, "unauthorized")
	post("wrong", 401, "unauthorized")
	post("op", 409, "live switch") // an unset owner reads as Node
	owner("go")
	post("op", 409, "platform/scripts/backup.sh") // no backup at all
	backup(27*time.Hour, true)
	backup(2*time.Hour, false)
	post("op", 409, "platform/scripts/backup.sh") // the marked one is stale, the fresh one is unmarked
	backup(time.Hour, true)
	post("op", 503, "paper account not seeded")

	check(ledger.Seed(ctx, d, 1000, at))
	in := ledger.OpenInput{Instrument: "WTI", Side: "long", Notional: 200, Price: 100, Leverage: 2, Stop: 95}
	_, err := ledger.Open(ctx, d, "open", in, at)
	check(err)
	post("", 401, "unauthorized")
	owner("node")
	post("op", 409, "live switch")
	owner("go")
	check(os.RemoveAll(dir))
	post("op", 409, "platform/scripts/backup.sh")
	check(os.Mkdir(dir, 0o700))
	backup(-48*time.Hour, true)
	post("op", 409, "platform/scripts/backup.sh") // a folder dated in the future proves no backup
	backup(time.Hour, true)
	post("op", 200, "") // and it does not hide the fresh one
	if got := book(); !strings.HasPrefix(got, "[[1000.0,1000.0,0],0,1,") {
		t.Fatalf("after the reset: %s", got)
	}
	// Each call is a new reset.
	_, err = ledger.Open(ctx, d, "again", in, at)
	check(err)
	post("op", 200, "")
	if got := book(); !strings.HasPrefix(got, "[[1000.0,1000.0,0],0,2,") {
		t.Fatalf("after the second reset: %s", got)
	}
}

func TestBotPauseRoutes(t *testing.T) {
	ctx, at := t.Context(), time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	st, s, _ := goOwned(t)
	hs := httptest.NewServer(s.Handler())
	defer hs.Close()
	defer s.StopStreams()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(ledger.Seed(ctx, st.DB, 1000, at))
	trades := 0
	// pause books a loss of 100, over the limit of 66.67, and settles the next bar.
	pause := func() {
		t.Helper()
		trades++
		key, m5 := fmt.Sprint("t", trades), "M5"
		id, err := ledger.Open(ctx, st.DB, key, ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m5, Side: "long", Notional: 1000,
			Price: 100, Leverage: 10, Stop: 1}, at)
		check(err)
		check(ledger.Close(ctx, st.DB, key+":close", id, 90, "exit", at))
		bar := at.Add(time.Duration(trades) * 5 * time.Minute)
		_, err = ledger.MarkCombo(ctx, st.DB, key+":mark", "WTICO/USD", m5, 100, 20, 3, bar, bar.Add(5*time.Minute))
		check(err)
	}
	// health returns the pause per listed combo.
	health := func() map[string]any {
		t.Helper()
		code, h := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil)
		if code != 200 {
			t.Fatal(code, h)
		}
		out := map[string]any{}
		for _, b := range h["bots"].([]any) {
			row := b.(map[string]any)
			p, ok := row["pause"]
			if !ok {
				t.Fatal("no pause field:", row)
			}
			out[row["combo"].(string)] = p
		}
		return out
	}
	current := func() string {
		t.Helper()
		p, _ := health()["WTICO/USD|M5"].(map[string]any)
		if p == nil {
			t.Fatal("the bot is not paused")
		}
		return fmt.Sprint(int64(p["id"].(float64)))
	}
	post := func(id string, hdr map[string]string) (int, map[string]any) {
		t.Helper()
		return call(t, "POST", hs.URL+"/api/v1/bot-pauses/"+id+"/resume", "", "", hdr)
	}
	resume := func(id string, want, resumes int) {
		t.Helper()
		code, out := post(id, nil)
		var n int
		check(st.DB.QueryRow("SELECT count(*) FROM ledger_journal WHERE action='resume'").Scan(&n))
		if msg, _ := out["error"].(string); code != want || n != resumes || (code == 200) != (out["ok"] == true) || (code == 200) == (msg != "") {
			t.Fatalf("resume %s: %d %v with %d resume rows, want %d with %d", id, code, out, n, want, resumes)
		}
	}
	write := func(bot map[string]any) {
		t.Helper()
		_, _, err := settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5,WTICO/USD|M1", "bot": bot}, nil)
		check(err)
	}

	// The old single-bot settings have no entries, so only a paused pair is listed.
	write(map[string]any{"enabled": true})
	if h := health(); len(h) != 0 {
		t.Fatal(h)
	}
	pause()
	first := current()
	want := map[string]any{"id": json.Number(first), "at": "2026-01-05T10:10:00Z", "reason": "closed trades lost 100.00, limit 66.67",
		"loss": 100, "limit": 200.0 / 3, "startingBalance": 1000}
	if h := health(); len(h) != 1 || !sameValue(h["WTICO/USD|M5"], want) {
		t.Fatalf("health %v, want %v", h, want)
	}
	write(map[string]any{"bots": map[string]any{"WTICO/USD | M5": map[string]any{"enabled": true}, "WTICO/USD|M1": map[string]any{"enabled": true}}})
	if h := health(); len(h) != 2 || !sameValue(h["WTICO/USD|M5"], want) || h["WTICO/USD|M1"] != nil {
		t.Fatalf("health %v", h)
	}

	if code, _ := post(first, map[string]string{"Origin": "http://evil.example"}); code != 403 {
		t.Fatal("cross-origin resume:", code)
	}
	resume("x", 400, 0)
	resume("999999", 404, 0)
	resume(first, 200, 1)
	resume(first, 200, 1)
	if h := health(); h["WTICO/USD|M5"] != nil {
		t.Fatal(h)
	}
	pause()
	second := current()
	resume(first, 409, 1)
	check(ledger.ResetBalance(ctx, st.DB, "reset", at.Add(time.Hour)))
	if h := health(); h["WTICO/USD|M5"] != nil {
		t.Fatal("the reset kept the pause:", h)
	}
	resume(second, 409, 1)
	pause()
	resume(second, 409, 1)
	resume(current(), 200, 2)

	_, err := st.DB.Exec("ALTER TABLE ledger_journal RENAME TO away")
	check(err)
	if code, _ := post(first, nil); code != 500 {
		t.Fatal("resume without a journal:", code)
	}
	if code, _ := call(t, "GET", hs.URL+"/api/v1/health", "", "", nil); code != 500 {
		t.Fatal("health without a journal:", code)
	}
}

func TestPortfolioFollowsOwnerWithEngineOnline(t *testing.T) {
	hs, st := setup(t)
	url := hs.URL + "/api/v1/engine/portfolio"
	for _, step := range []struct {
		owner string
		code  int
	}{{"", 200}, {"go", 503}, {"node", 200}} {
		if step.owner != "" {
			_, _, err := settings.Write(t.Context(), st.DB, settings.FromOperator, map[string]any{"jobOwner.bot": step.owner}, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		code, out := call(t, "GET", url, "", "", nil)
		if code != step.code || code == 200 && out["portfolio"].(map[string]any)["cash"] != 900.0 {
			t.Fatalf("owner %q: %d %v", step.owner, code, out)
		}
		if step.owner == "go" {
			if _, err := st.DB.Exec("ALTER TABLE ledger_account RENAME TO missing_account"); err != nil {
				t.Fatal(err)
			}
			if code, _ := call(t, "GET", url, "", "", nil); code != 500 {
				t.Fatalf("ledger error fell through to engine: %d", code)
			}
		}
	}
}

// goOwned returns a store on which Go owns the bot and the alerts, a server whose engine counts every request and
// would answer each one, and that count.
func goOwned(t *testing.T) (*queue.Store, *Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	eng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"portfolio":{"equity":7,"cash":7},"traderMemories":"from the engine","indicators":{"atr14":7},"signals":[]}`)
	}))
	t.Cleanup(eng.Close)
	down := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(down.Close)
	st := queue.NewDB(testutil.DB(t))
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromOperator, map[string]any{"jobOwner.bot": "go", "jobOwner.alerts": "go"}, nil); err != nil {
		t.Fatal(err)
	}
	return st, New(Config{EngineURL: eng.URL, PricingURL: down.URL, CandlesURL: down.URL}, st, slog.New(slog.DiscardHandler)), &calls
}

// An operator run stores the Go paper account and the Go rules. It fails without a run while the account or the flag
// cannot be read, and a failed rules read omits only the rules. Only a failed engine read hints at the engine.
func TestOperatorRunReadsTheGoBook(t *testing.T) {
	ctx := t.Context()
	st, s, calls := goOwned(t)
	hs := httptest.NewServer(s.Handler())
	defer hs.Close()
	defer s.StopStreams()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string) {
		t.Helper()
		_, err := st.DB.Exec(q)
		check(err)
	}
	storeBars(t, st, 300, time.Now().UTC().Truncate(5*time.Minute))
	check(st.UpsertAgent(ctx, queue.Agent{ID: "a1", Name: "a1", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: []string{"get_snapshot"}, Enabled: true}))
	stored := func() (n int) {
		t.Helper()
		check(st.DB.QueryRow("SELECT count(*) FROM snapshots").Scan(&n))
		return n
	}
	fails := func(status int, want string, hint any) {
		t.Helper()
		before := stored()
		code, out := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1"}`, nil)
		if msg, _ := out["error"].(string); code != status || !strings.Contains(msg, want) || out["hint"] != hint || stored() != before {
			t.Fatalf("want %d %q, hint %v and no snapshot: %d %v", status, want, hint, code, out)
		}
	}
	run := func() map[string]any {
		t.Helper()
		if code, out := call(t, "POST", hs.URL+"/api/v1/runs", "", `{"agentId":"a1"}`, nil); code != 202 {
			t.Fatalf("%d %v", code, out)
		}
		var raw string
		check(st.DB.QueryRow("SELECT payload FROM snapshots ORDER BY id DESC LIMIT 1").Scan(&raw))
		var p map[string]any
		check(json.Unmarshal([]byte(raw), &p))
		return p
	}

	fails(502, "paper account not seeded", nil)
	at := time.Now().UTC()
	check(ledger.Seed(ctx, st.DB, 1000, at))
	if p := run(); p["traderMemories"] != nil || !sameValue(p["portfolio"], map[string]any{"cash": 1000, "equity": 1000, "halted": false, "positions": []any{}}) {
		t.Fatalf("a flat account without rules: %v %v", p["portfolio"], p["traderMemories"])
	}
	m5 := "M5"
	_, err := ledger.Open(ctx, st.DB, "open", ledger.OpenInput{Instrument: "WTICO/USD", Granularity: &m5, Side: "long", Notional: 200, Price: 100, Leverage: 2, Stop: 95}, at)
	check(err)
	check(ledger.Mark(ctx, st.DB, "mark", map[string]float64{"WTICO/USD": 103}, at))
	exec("UPDATE ledger_account SET halted=1") // ledger.Halt would also close the position
	_, err = memory.Save(ctx, st.DB, "keep stops wide", nil, nil)
	check(err)
	book, err := ledger.PaperPortfolio(ctx, st.DB)
	check(err)
	matches := func(rules any) {
		t.Helper()
		p := run()
		pf := p["portfolio"].(map[string]any)
		if pf["equity"] != 1006.0 || pf["cash"] != 900.0 || pf["halted"] != true || !sameValue(pf, book) || p["traderMemories"] != rules {
			t.Fatalf("snapshot book %v rules %v, want %v %v", pf, p["traderMemories"], book, rules)
		}
	}
	matches("- [w3] keep stops wide")
	exec("ALTER TABLE ledger_account RENAME TO away")
	fails(502, "ledger_account", nil)
	exec("ALTER TABLE away RENAME TO ledger_account")
	matches("- [w3] keep stops wide")
	exec("ALTER TABLE settings RENAME TO away")
	fails(502, "settings", nil)
	exec("ALTER TABLE away RENAME TO settings")
	matches("- [w3] keep stops wide")
	exec("ALTER TABLE standing_rules RENAME TO away")
	matches(nil)
	exec("ALTER TABLE away RENAME TO standing_rules")
	if n := calls.Load(); n != 0 {
		t.Fatalf("the engine got %d requests while Go owns the bot and the alerts", n)
	}
	_, _, err = settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{"jobOwner.bot": "node"}, nil)
	check(err)
	s.eng = tools.NewEngine("")
	fails(502, "engine URL is not configured", "start the engine or trigger a demo run")
}

// While Go owns the bot, or the owner flag cannot be read, a wake or an engine event that the store cannot serve is
// labelled missing without an engine request. With node the engine answers again.
func TestIndicatorFallbackFollowsTheBotOwner(t *testing.T) {
	st, s, calls := goOwned(t)
	label := func(source string, requests int32) {
		t.Helper()
		calls.Store(0)
		wake, err := s.WakeEnricher()(t.Context(), queue.Agent{Instrument: "WTICO/USD", Granularity: "M5"}, json.RawMessage(`{"event":"tripwire","close":1}`))
		if err != nil {
			t.Fatal(err)
		}
		event := s.withIndicators(t.Context(), "WTICO/USD", "M5", json.RawMessage(`{"asOf":"2026-03-02T14:00:00Z","close":1}`), true)
		for _, out := range []json.RawMessage{wake, event} {
			if l := readLabelled(t, out); l.Source != source || (l.Indicators == nil) != (source == "missing") || source == "missing" && l.Status != "missing" {
				t.Fatalf("want %s: %s", source, out)
			}
		}
		if n := calls.Load(); n != requests {
			t.Fatalf("%d engine requests, want %d", n, requests)
		}
	}
	label("missing", 0)
	for _, q := range []string{"ALTER TABLE settings RENAME TO away", "ALTER TABLE away RENAME TO settings"} {
		if _, err := st.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
		label("missing", 0)
	}
	if _, _, err := settings.Write(t.Context(), st.DB, settings.FromOperator, map[string]any{"jobOwner.bot": "node"}, nil); err != nil {
		t.Fatal(err)
	}
	label("engine-current", 2)
}

func TestSwitchedBotReads(t *testing.T) {
	ctx := t.Context()
	st, e, llm, _ := paperSetupReply(t, false, `{"action":"hold","reasoning":"wait"}`)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := st.DB.Exec(`INSERT INTO instruments (symbol,name,market) VALUES ('WTICO/USD','WTI Oil','commodities')`)
	check(err)
	rig := ruleRig{t: t, ctx: ctx, st: st}
	rig.activateTrend(1, "private rules")
	_, _, err = settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{
		"jobOwner.bot": "go",
	}, nil)
	check(err)
	_, _, err = settings.Write(ctx, st.DB, settings.FromAPI, map[string]any{
		"watchers": "WTICO/USD|M5,WTICO/USD|M1",
		"bot": map[string]any{"bots": map[string]any{
			// A padded key names the same bot as the journal's canonical combo.
			"WTICO/USD | M5": map[string]any{"enabled": true, "strategyName": "trend"},
			"WTICO/USD|M1":   map[string]any{"enabled": false},
		}},
	}, nil)
	check(err)
	// No engine, provider or scheduler. The browser uses this same disposable database.
	s := New(Config{PricingURL: "http://127.0.0.1:1", CandlesURL: "http://127.0.0.1:1"}, st, slog.Default())
	hs := httptest.NewServer(s.Handler())
	defer hs.Close()
	defer s.StopStreams()
	get := func(path string, want int) map[string]any {
		t.Helper()
		code, out := call(t, "GET", hs.URL+"/api/v1/"+path, "", "", nil)
		if code != want {
			t.Fatalf("%s: %d %v", path, code, out)
		}
		return out
	}
	get("engine/portfolio", 503)
	const chart = "instruments/wtico-usd"
	if get(chart, 200)["botState"].(map[string]any)["halted"] != nil || get("health", 200)["halted"] != nil {
		t.Fatal("unseeded account reported a halt state")
	}
	check(ledger.Seed(ctx, st.DB, 1000, e.ResolvedAt))
	in := ledger.OpenInput{Instrument: e.Instrument, Granularity: &e.Granularity, Side: "long", Notional: 200, Price: 100, Leverage: 2, Stop: 95}
	id, err := ledger.Open(ctx, st.DB, "first", in, e.ResolvedAt)
	check(err)
	check(ledger.Close(ctx, st.DB, "exit", id, 105, "decision", e.ResolvedAt))
	_, err = ledger.Open(ctx, st.DB, "second", in, e.ResolvedAt)
	check(err)
	check(ledger.Mark(ctx, st.DB, "mark", map[string]float64{e.Instrument: 103}, e.ResolvedAt))
	check(PaperHook(st, llm, e, time.Second).Run(ctx, scheduler.Cycle{Granularity: e.Granularity, Start: e.ResolvedAt}))
	p := get("engine/portfolio", 200)["portfolio"].(map[string]any)
	if p["equity"] != 1016.0 || p["cash"] != 910.0 || p["startingBalance"] != 1000.0 || p["marginLocked"] != 100.0 ||
		p["unrealized"] != 6.0 || p["realizedTotal"] != 10.0 || len(p["trades"].([]any)) != 1 || len(p["positions"].([]any)) != 1 {
		t.Fatal(p)
	}
	d := get(chart, 200)
	b := d["botState"].(map[string]any)
	if b["configured"] != true || b["enabled"] != true || b["strategyName"] != "trend v1" || b["strategyRef"] != "trend" ||
		!sameValue(b["openPosition"], map[string]any{"side": "long", "unrealized": 6}) {
		t.Fatal(b)
	}
	decisions := d["botDecisions"].(map[string]any)
	if len(decisions) != 1 || decisions["2026-01-02T11:55:00.000000000Z"].(map[string]any)["action"] != "hold" {
		t.Fatal(decisions)
	}
	other := get(chart+"?granularity=M1", 200)
	if other["botState"].(map[string]any)["openPosition"] != nil || len(other["botDecisions"].(map[string]any)) != 0 {
		t.Fatal(other)
	}
	h := get("health", 200)
	bots := h["bots"].([]any)
	last := h["llm"].(map[string]any)["lastOkAt"]
	if h["halted"] != false || last == nil || len(bots) != 2 || bots[0].(map[string]any)["lastDecisionAt"] != nil ||
		bots[1].(map[string]any)["combo"] != "WTICO/USD|M5" || bots[1].(map[string]any)["lastDecisionAt"] != last {
		t.Fatal(h)
	}
	if os.Getenv("MS_BOT_BROWSER") == "1" {
		c, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(c, "node", "e2e/bot.e2e.mjs")
		cmd.Dir = "../../web"
		cmd.Env = append(os.Environ(), "MS_API_URL="+hs.URL, "NEXT_TELEMETRY_DISABLED=1")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		check(cmd.Run())
	}
	check(ledger.Halt(ctx, st.DB, "stop", "test", e.ResolvedAt))
	if get("health", 200)["halted"] != true || get(chart, 200)["botState"].(map[string]any)["halted"] != true {
		t.Fatal("halt missing")
	}
	_, err = st.DB.Exec(`UPDATE ledger_journal SET context=json_set(context,'$.outcome','failed') WHERE action='decision'`)
	check(err)
	failed := get("health", 200)
	latest := failed["bots"].([]any)[1].(map[string]any)
	if failed["llm"].(map[string]any)["lastOkAt"] != nil || latest["lastDecisionAt"] != last || latest["ageMin"] == nil {
		t.Fatal("failed hold must count for the bot only", failed)
	}
	_, _, err = settings.Write(ctx, st.DB, settings.FromOperator, map[string]any{"jobOwner.bot": "node"}, nil)
	check(err)
	get("engine/portfolio", 502)
	if get(chart, 200)["botState"] != nil || get("health", 200)["bots"] != nil {
		t.Fatal("Go paper fields survived rollback")
	}
}
