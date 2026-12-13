package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/queue"
)

func TestCoverageBarsStartLimit(t *testing.T) {
	first := time.Date(2026, 1, 2, 3, 5, 0, 0, time.UTC)
	now := first.Add(time.Hour)
	query := "instrument=WTICO%2FUSD&granularity=M5&cadence=1&afterClose=0&first=" + first.Format(time.RFC3339) + "&through="
	// Both endpoints count, even when multiple starts project to the same bar.
	if _, ok := coverageBars(query+first.Add(1999*time.Second).Format(time.RFC3339), now); !ok {
		t.Fatal("rejected 2,000 starts")
	}
	if _, ok := coverageBars(query+first.Add(2000*time.Second).Format(time.RFC3339), now); ok {
		t.Fatal("accepted 2,001 starts")
	}
}

func TestDecisionCoverage(t *testing.T) {
	hs, st := setup(t)
	if err := st.UpsertAgent(t.Context(), queue.Agent{ID: "second", Name: "second", Instrument: "WTICO/USD",
		Granularity: "M5", Runtime: "mock", AllowedTools: []string{}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.DB.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, 1, 2, 3, 5, 0, 0, time.UTC)
	delays := []time.Duration{-time.Second, time.Microsecond, time.Minute, 0, 0}
	for i, d := range []domain.Decision{
		{Action: "open", Side: "long", Notional: 100, Stop: 95},
		{Action: "close", PositionID: 1}, domain.Hold("private failure"), {}, domain.Hold("private legacy"),
	} {
		if d.Action == "" {
			continue
		}
		closeAt := start.Add(time.Duration(i) * 5 * time.Minute)
		at := closeAt.Add(-5 * time.Minute)
		key := queue.PaperDecisionKey("WTICO/USD", "M5", at)
		snap := json.RawMessage(fmt.Sprintf(`{"instrument":"WTICO/USD","granularity":"M5","event":"flip","envelopeVersion":1,"contextStatus":"missing","asOf":%q,"prompt":"private prompt"}`, at.Format(time.RFC3339)))
		outcome := ledger.DecisionSuccessful
		if i == 2 {
			outcome = ledger.DecisionFailed
		}
		if _, err := st.RecordDecisionOutcome(t.Context(), key, snap, d, outcome); err != nil {
			t.Fatal(err)
		}
		exec("UPDATE ledger_journal SET at=$1 WHERE idempotency_key=$2", db.TS(closeAt.Add(delays[i])), key)
		if i == 4 {
			exec("UPDATE ledger_journal SET context=json_remove(context,'$.outcome') WHERE idempotency_key=$1", key)
		}
	}
	base := hs.URL + "/api/v1/decision-coverage?"
	query := "instrument=WTICO%2FUSD&granularity=M5&first=2026-01-02T03:05:00Z&through=2026-01-02T03:25:00Z&cadence=60&afterClose=0"
	get := func(q string, want int) map[string]any {
		t.Helper()
		code, body := call(t, http.MethodGet, base+q, "", "", nil)
		raw := mustJSON(t, body)
		if code != want || strings.Contains(raw, "private") || strings.Contains(raw, "reason") || strings.Contains(raw, "prompt") {
			t.Fatalf("status %d: %s", code, raw)
		}
		return body
	}
	for _, bad := range []string{"instrument=!", "granularity=M0", "first=bad", "through=bad",
		"first=2026-01-02T04:05:00Z", "through=2026-02-02T03:25:00Z", "cadence=0", "afterClose=-1"} {
		field, _, _ := strings.Cut(bad, "=")
		parts := strings.Split(query, "&")
		for i, p := range parts {
			if strings.HasPrefix(p, field+"=") {
				parts[i] = bad
			}
		}
		get(strings.Join(parts, "&"), 400)
	}
	get(query+"&cadence=300", 400)
	for _, instant := range []string{"0001-01-01T00:01:00Z", "0001-01-01T00:05:00Z"} {
		get("instrument=WTICO%2FUSD&granularity=M5&first="+instant+"&through="+instant+"&cadence=60&afterClose=0", 400)
	}
	if empty := get(strings.ReplaceAll(query, "2026-", "9999-"), 200); empty["expected"] != 0.0 || mustJSON(t, empty["rows"]) != "[]" {
		t.Fatal(empty)
	}
	grace := get(strings.Replace(query, "afterClose=0", "afterClose=60", 1), 200)
	failure := grace["rows"].([]any)[2].(map[string]any)
	if grace["late"] != 0.0 || failure["deadline"] != "2026-01-02T03:16:00Z" ||
		failure["delay"] != "0s" || failure["late"] != false || failure["outcome"] != "failed" {
		t.Fatal(grace)
	}
	for _, expired := range []float64{0, 2} {
		if expired > 0 {
			exec(`INSERT INTO snapshots(idem_key,instrument,granularity,event,source,payload,digest)
				SELECT 'receiver',instrument,granularity,event,source,json_set(payload,'$.late',json('true')),'other' FROM snapshots LIMIT 1`)
			exec("UPDATE runs SET status='expired', comparison='differ', stop_reason='private expiry'")
		}
		got := get(query, 200)
		if got["expected"] != 5.0 || got["successful"] != 2.0 || got["failed"] != 1.0 || got["missing"] != 1.0 || got["unknown"] != 1.0 || got["late"] != 2.0 {
			t.Fatal(got)
		}
		rows := got["rows"].([]any)
		if len(rows) != 5 {
			t.Fatal(rows)
		}
		for i, want := range []string{"successful", "successful", "failed", "missing", "unknown"} {
			row := rows[i].(map[string]any)
			deadline := start.Add(time.Duration(i) * 5 * time.Minute)
			if row["outcome"] != want || row["deadline"] != deadline.Format(time.RFC3339) || row["late"] != (delays[i] > 0) {
				t.Fatal(row)
			}
			if i == 3 {
				if row["journalAt"] != nil || row["delay"] != nil || row["snapshotId"] != nil || row["expiredRuns"] != 0.0 {
					t.Fatal(row)
				}
			} else if row["expiredRuns"] != expired || row["snapshotId"] == nil || row["delay"] != delays[i].String() || row["journalAt"] != deadline.Add(delays[i]).Format(time.RFC3339Nano) {
				t.Fatal(row)
			}
		}
	}
	// Opt in to a short-lived loopback fixture for the console check.
	if os.Getenv("MS_COVERAGE_E2E") == "1" {
		t.Logf("MS_API_URL=%s", hs.URL)
		<-time.After(3 * time.Minute)
	}
	exec("DELETE FROM ledger_journal WHERE action='decision'")
	if got := get(query, 500); got["error"] != "internal error" {
		t.Fatal(got)
	}
}
