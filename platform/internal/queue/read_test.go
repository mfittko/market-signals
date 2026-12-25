package queue

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestAgentsCanBeListedFetchedAndSwitched(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	must(t, s.UpsertAgent(ctx, agent("a2", "get_snapshot")))
	list, err := s.ListAgents(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %d", err, len(list))
	}
	if !reflect.DeepEqual(list[1].AllowedTools, []string{"get_snapshot"}) {
		t.Fatalf("listed tools: %+v", list[1].AllowedTools)
	}
	a, err := s.GetAgent(ctx, "a1")
	if err != nil || a.ID != "a1" || !a.Enabled || !reflect.DeepEqual(a.AllowedTools, []string{"get_snapshot", "get_portfolio"}) {
		t.Fatalf("get: %v %+v", err, a)
	}
	must(t, s.SetEnabled(ctx, "a1", false))
	if a, _ = s.GetAgent(ctx, "a1"); a.Enabled {
		t.Fatal("the agent must be switched off")
	}
	if _, err := s.GetAgent(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown agent must be ErrNotFound: %v", err)
	}
	if err := s.SetEnabled(ctx, "nope", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("switching an unknown agent must be ErrNotFound: %v", err)
	}
}

func TestRunListDetailEventsAndStatsFollowARunThroughItsLife(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	must(t, s.RegisterWorker(ctx, "w1", []string{"mock"}, json.RawMessage(`{"tools":true}`)))
	r := ingest(t, s, ctx)
	runID := r.Runs[0].RunID

	rows, err := s.ListRuns(ctx, RunFilter{Status: "queued", AgentID: "a1", Limit: 5})
	if err != nil || len(rows) != 1 || rows[0].ID != runID || rows[0].Instrument != "WTICO/USD" {
		t.Fatalf("queued list: %v %+v", err, rows)
	}
	if rows, _ = s.ListRuns(ctx, RunFilter{Status: "succeeded"}); len(rows) != 0 {
		t.Fatalf("filter must exclude other statuses: %+v", rows)
	}

	c := claim(t, s, ctx, "w1")
	if c == nil {
		t.Fatal("expected a claim")
	}
	cancel, err := s.AppendEvent(ctx, c.Attempt.ID, c.Attempt.Fence, "note", json.RawMessage(`{"n":1}`))
	if err != nil || cancel {
		t.Fatalf("append: %v cancel=%v", err, cancel)
	}

	d, err := s.GetRun(ctx, runID)
	if err != nil || d.Run.Status != "running" || len(d.Attempts) != 1 || len(d.Events) == 0 {
		t.Fatalf("detail: %v %+v", err, d)
	}
	if _, err := s.GetRun(ctx, 99999); err == nil {
		t.Fatal("an unknown run must be an error")
	}

	after, err := s.EventsAfter(ctx, 0, 100)
	if err != nil || len(after) == 0 {
		t.Fatalf("events: %v %d", err, len(after))
	}
	if rest, _ := s.EventsAfter(ctx, after[len(after)-1].ID, 100); len(rest) != 0 {
		t.Fatalf("nothing is newer than the last event: %d", len(rest))
	}

	// a stored JSON false counts as an invalid proposal; true does not
	exec(t, s, `UPDATE runs SET validation='{"valid":false}' WHERE id=$1`, runID)
	exec(t, s, `UPDATE runs SET validation='{"valid":true}' WHERE id=$1`, ingest(t, s, ctx).Runs[0].RunID)
	// a worker silent for a minute is offline and keeps its runtimes
	must(t, s.RegisterWorker(ctx, "w2", []string{"mock", "llm"}, nil))
	exec(t, s, `UPDATE workers SET last_seen=$1 WHERE id='w2'`, ago(time.Minute))

	st, err := s.Stats(ctx)
	if err != nil || st.ByStatus["running"] != 1 || len(st.Workers) != 2 || !st.Workers[0].Online || st.LatestEvt == 0 {
		t.Fatalf("stats: %v %+v", err, st)
	}
	if st.Invalid != 1 {
		t.Fatalf("invalidProposals %d, want 1", st.Invalid)
	}
	if w := st.Workers[1]; w.ID != "w2" || w.Online || !reflect.DeepEqual(w.Runtimes, []string{"mock", "llm"}) {
		t.Fatalf("offline worker: %+v", w)
	}
}

func TestStatsReportQueueAgeLeasesAndCancelRequests(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	var claims []*Claim
	for range 4 {
		ingest(t, s, ctx)
		c := claim(t, s, ctx, "w1")
		if c == nil {
			t.Fatal("expected a claim")
		}
		claims = append(claims, c)
	}
	for i, in := range []time.Duration{60 * time.Second, 5 * time.Second, -time.Second} {
		exec(t, s, `UPDATE attempts SET lease_expires_at=$2 WHERE id=$1`, claims[i].Attempt.ID, ago(-in))
	}
	// a pending cancel counts; an acknowledged one ends the run and no longer does
	for _, c := range claims[1:] {
		if status, err := s.Cancel(ctx, c.Attempt.RunID); err != nil || status != "cancel_requested" {
			t.Fatalf("cancel: %v %s", err, status)
		}
	}
	must(t, s.AckCancel(ctx, claims[3].Attempt.ID, claims[3].Attempt.Fence))

	due, backoff := ingest(t, s, ctx).Runs[0].RunID, ingest(t, s, ctx).Runs[0].RunID
	for id, in := range map[int64]time.Duration{due: -30 * time.Second, backoff: 60 * time.Second} {
		exec(t, s, `UPDATE runs SET run_after=$2, created_at=$3 WHERE id=$1`, id, ago(-in), ago(time.Hour))
	}

	st, err := s.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.OldestQueued < 29 || st.OldestQueued > 31 {
		t.Fatalf("oldestQueuedSeconds %v, want about 30: the run in backoff must not count", st.OldestQueued)
	}
	if want := (Leases{Running: 3, ExpiringSoon: 1, Expired: 1}); st.Leases != want {
		t.Fatalf("leases %+v, want %+v", st.Leases, want)
	}
	if st.CancelRequested != 2 {
		t.Fatalf("cancelRequested %d, want 2", st.CancelRequested)
	}

	// nothing claimable: the age is 0
	exec(t, s, `UPDATE runs SET run_after=$2 WHERE id=$1`, due, ago(-60*time.Second))
	if st, err = s.Stats(ctx); err != nil || st.OldestQueued != 0 {
		t.Fatalf("no claimable run: %v %v", err, st.OldestQueued)
	}
}

func TestStatsCompareOnlyRunsWithADecision(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	for _, r := range []struct{ status, comparison, proposal string }{
		{"succeeded", "agree", `{"action":"hold","reasoning":"no setup"}`},
		{"succeeded", "agree", `{"action":"hold","reasoning":"the last run was a fail-safe hold: wait"}`},
		{"succeeded", "differ", `{"action":"open"}`},
		{"succeeded", "differ", `{"action":"open","side":"long","reasoning":"fail-safe hold: x"}`},
		{"succeeded", "agree", `{"action":"hold","reasoning":"fail-safe hold: malformed decision"}`},
		{"failed", "agree", `{"action":"hold","reasoning":"fail-safe hold: all 3 attempts failed"}`},
		{"expired", "differ", `{"action":"hold","reasoning":"fail-safe hold: expired in the queue"}`},
	} {
		exec(t, s, `UPDATE runs SET status=$2, comparison=$3, proposal=$4 WHERE id=$1`, ingest(t, s, ctx).Runs[0].RunID, r.status, r.comparison, r.proposal)
	}
	st, err := s.Stats(ctx)
	if want := map[string]int{"agree": 2, "differ": 2}; err != nil || !reflect.DeepEqual(st.Shadow, want) {
		t.Fatalf("shadow: %v %v, want %v", err, st.Shadow, want)
	}
}

func TestStatsCountsLateEngineEventsOfTheLast24Hours(t *testing.T) {
	s, ctx := lite(t)
	for key, body := range map[string]string{"late-1": `{"late":true}`, "late-2": `{"close":1,"late":true}`, "on-time": `{"close":1}`} {
		if _, err := s.Ingest(ctx, IngestInput{IdemKey: key, Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: json.RawMessage(body)}); err != nil {
			t.Fatal(err)
		}
	}
	// a late engine event older than 24 h and a late-labelled wake do not count
	exec(t, s, `INSERT INTO snapshots (idem_key,instrument,granularity,event,source,payload,digest,taken_at) VALUES ('old','WTICO/USD','M5','flip','engine','{"late":true}','x',$1)`, ago(25*time.Hour))
	exec(t, s, `INSERT INTO snapshots (idem_key,instrument,granularity,event,source,payload,digest) VALUES ('wake','WTICO/USD','M5','tripwire','monitor','{"late":true}','x')`)
	st, err := s.Stats(ctx)
	if err != nil || st.LateEvents24h != 2 {
		t.Fatalf("lateEvents24h: %v %d, want 2", err, st.LateEvents24h)
	}
}
