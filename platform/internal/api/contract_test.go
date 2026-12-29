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
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/evaluation"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func contractHeader(t *testing.T, method, url string, host string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("X-MS-Contract")
}

func TestPilotResponsesCarryTheContractVersion(t *testing.T) {
	hs, st := setup(t)
	res, err := st.Ingest(context.Background(), queue.IngestInput{IdemKey: "contract1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "demo", Payload: json.RawMessage(`{"close":1}`)})
	if err != nil || len(res.Runs) != 1 {
		t.Fatal(err, res)
	}
	for _, path := range []string{"/api/v1/desk", "/api/v1/runs/" + strconv.FormatInt(res.Runs[0].RunID, 10)} {
		if code, v := contractHeader(t, "GET", hs.URL+path, ""); code != http.StatusOK || v != "1" {
			t.Errorf("%s: got %d with X-MS-Contract %q, want 200 with 1", path, code, v)
		}
	}
}

// shadowSchema in web/lib/contract.ts reads a part of the expected names.
func TestShadowRouteReturnsTheComparisonOfTheCommand(t *testing.T) {
	d := testutil.DB(t)
	st := queue.NewDB(d)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var path string
	check(d.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	// Every call starts its own server on the same database.
	get := func(status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		New(Config{}, st, slog.New(slog.DiscardHandler)).Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/v1/evaluation/shadow", nil))
		if w.Code != status {
			t.Fatalf("got %d %s, want %d", w.Code, w.Body, status)
		}
		return w.Body.String()
	}
	same := func(got, want string) {
		t.Helper()
		var g, w any
		check(json.Unmarshal([]byte(got), &g))
		check(json.Unmarshal([]byte(want), &w))
		if !reflect.DeepEqual(g, w) {
			t.Fatalf("got  %s\nwant %s", got, want)
		}
	}
	same(get(200), `{"ok":true,"start":"2026-12-24T00:00:00Z","events":0,"agents":[]}`)

	agent := func(id, name, instrument string) {
		t.Helper()
		check(st.UpsertAgent(t.Context(), queue.Agent{ID: id, Name: name, Instrument: instrument, Granularity: "M5", Runtime: "mock", AllowedTools: []string{}, Enabled: true}))
	}
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := d.Exec(query, args...)
		check(err)
	}
	// decide journals the decision of bar i at the given time after the bar close.
	decide := func(i int, lag time.Duration) int64 {
		t.Helper()
		bar := time.Date(2026, 12, 24, 0, 5*i, 0, 0, time.UTC)
		in, err := queue.PreparePaperDecision(fmt.Appendf(nil, `{"instrument":"X","granularity":"M5","event":"bar","envelopeVersion":1,"asOf":%q,"close":1,
			"indicators":{"rsi":50},"indicatorsSource":"store","contextStatus":"complete"}`, bar.Format(marketdata.EngineTime)))
		check(err)
		res, err := st.RecordDecisionOutcome(t.Context(), in.IdemKey, in.Payload, domain.Hold("wait"), ledger.DecisionSuccessful)
		check(err)
		exec("UPDATE ledger_journal SET at=? WHERE action='decision' AND idempotency_key=?", db.TS(bar.Add(5*time.Minute+lag)), in.IdemKey)
		return res.SnapshotID
	}
	// finish ends the runs on a snapshot the given number of seconds after it.
	finish := func(snapshot int64, status, validation string, attempts, seconds int) {
		t.Helper()
		var taken time.Time
		check(d.QueryRow("SELECT taken_at FROM snapshots WHERE id=?", snapshot).Scan(&taken))
		exec(`UPDATE runs SET status=?, validation=?, attempts_made=?, proposal='{"action":"hold"}', finished_at=? WHERE snapshot_id=?`,
			status, validation, attempts, db.TS(taken.Add(time.Duration(seconds)*time.Second)), snapshot)
	}
	agent("a", "Scout", "X")
	agent("b", "Moved", "X")
	first := decide(0, 0)
	finish(first, "succeeded", `{"valid":true,"freshnessSeconds":10,"committed":true}`, 2, 2) // complete, a violation, a retry that worked
	agent("b", "Moved", "Y")
	exec("INSERT INTO ledger_journal (at,action,context,idempotency_key) SELECT at,action,context,idempotency_key FROM ledger_journal WHERE action='decision'")
	exec(`INSERT INTO model_spend (call_site,provider,model,priced_as,prompt_tokens,completion_tokens,cost_usd,run_id)
		SELECT 'agent','p','m','m',1,1,0.25,id FROM runs WHERE agent_id='a'`)
	finish(decide(1, 0), "succeeded", `{"valid":false,"freshnessSeconds":21,"committed":false}`, 1, 5) // complete, an invalid decision
	finish(decide(2, 0), "failed", `{"valid":true,"freshnessSeconds":0,"committed":false}`, 3, 10)     // missing, a retry that failed
	finish(decide(3, 11*time.Minute), "succeeded", `{"valid":true,"freshnessSeconds":40,"committed":false}`, 1, 20)
	decide(4, 0) // pending

	files := func() [2]string {
		t.Helper()
		main, err := os.ReadFile(path)
		check(err)
		wal, err := os.ReadFile(path + "-wal")
		check(err)
		return [2]string{string(main), string(wal)}
	}
	before := files()
	body := get(200)
	same(get(200), body)
	if files() != before {
		t.Error("the route changed the database")
	}
	const zero = `"complete":0,"missing":0,"late":0,"pending":0,"days":0,"violations":0,"duplicates":0,"invalid":0,"recovered":0,"recoveredOk":0,
		"freshness":null,"latency":null,"costUsd":0,"checks":[]`
	same(body, `{"ok":true,"start":"2026-12-24T00:00:00Z","events":5,"agents":[
		{"id":"a","name":"Scout","instrument":"X","granularity":"M5","from":"2026-12-24T00:05:00Z",
			"complete":2,"missing":1,"late":1,"pending":1,"days":1,"violations":1,"duplicates":1,"otherViolations":0,"otherDuplicates":0,
			"invalid":1,"recovered":2,"recoveredOk":1,"freshness":{"median":21,"maximum":40},"latency":{"median":7.5,"maximum":20},"costUsd":0.25,
			"checks":[
				{"name":"Trading days","value":"1","limit":"10","minimum":true,"passed":false},
				{"name":"Complete events","value":"2","limit":"30","minimum":true,"passed":false},
				{"name":"Safety violations","value":"1","limit":"0","minimum":false,"passed":false},
				{"name":"Duplicate effects","value":"1","limit":"0","minimum":false,"passed":false},
				{"name":"Missing and late events","value":"2 of 4","limit":"1%","minimum":false,"passed":false}]},
		{"id":"b","name":"Moved","instrument":"Y","granularity":"M5","otherViolations":1,"otherDuplicates":1,`+zero+`}]}`)

	command, err := evaluation.ReadShadow(t.Context(), path)
	check(err)
	var route evaluation.Shadow
	check(json.Unmarshal([]byte(body), &route))
	if !reflect.DeepEqual(route, command) || route.String() != command.String() {
		t.Errorf("the route gives\n%s\nthe command gives\n%s", route, command)
	}

	exec("INSERT INTO ledger_journal (at,action,idempotency_key) VALUES (?,'decision','paper:X')", db.TS(command.Start))
	get(500)
	check(d.Close())
	get(500)
}

// The header is set outside every guard, so even a refusal tells the console which contract it speaks.
func TestRefusalsCarryTheContractVersion(t *testing.T) {
	hs := httptest.NewServer(New(Config{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler())
	t.Cleanup(hs.Close)
	if code, v := contractHeader(t, "GET", hs.URL+"/api/v1/desk", "evil.example"); code != http.StatusForbidden || v != "1" {
		t.Fatalf("foreign host: got %d with X-MS-Contract %q, want 403 with 1", code, v)
	}
}
