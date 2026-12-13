package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
)

// count returns the single integer a portable query selects.
func count(t *testing.T, s *Store, q string, args ...any) int {
	t.Helper()
	var n int
	must(t, s.DB.QueryRowContext(context.Background(), q, args...).Scan(&n))
	return n
}

func TestIngestIsIdempotentAndScoped(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	other := agent("a2")
	other.Granularity = "M1"
	must(t, s.UpsertAgent(ctx, other))
	off := agent("a3")
	off.Enabled = false
	must(t, s.UpsertAgent(ctx, off))

	in := IngestInput{IdemKey: "same", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: payload()}
	r1, err := s.Ingest(ctx, in)
	must(t, err)
	// an agent that starts matching after the first delivery gets no run from a replay
	off.Enabled = true
	must(t, s.UpsertAgent(ctx, off))
	r2, err := s.Ingest(ctx, in)
	must(t, err)
	if len(r1.Runs) != 1 || r1.Runs[0].AgentID != "a1" || !r1.Runs[0].Created {
		t.Fatalf("first ingest: %+v", r1)
	}
	if r2.NewSnap || len(r2.Runs) != 1 || r2.Runs[0].Created || r2.Runs[0].RunID != r1.Runs[0].RunID {
		t.Fatalf("replay must return the original run: %+v", r2)
	}
	if n := count(t, s, `SELECT count(*) FROM runs`); n != 1 {
		t.Fatalf("expected 1 run, got %d", n)
	}
}

func TestSnapshotsAreImmutable(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	if _, err := s.DB.ExecContext(ctx, `UPDATE snapshots SET payload='{}'`); err == nil {
		t.Fatal("snapshot update must fail")
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM snapshots`); err == nil {
		t.Fatal("snapshot delete must fail")
	}
}

func TestConcurrentClaimsNeverDuplicate(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	const runs = 12
	for i := 0; i < runs; i++ {
		ingest(t, s, ctx)
	}
	if c, err := s.Claim(ctx, "none", nil); c != nil || err != nil {
		t.Fatalf("a worker without runtimes claims nothing: %+v %v", c, err)
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	fences := map[int64]bool{}
	var wg sync.WaitGroup
	for w := 0; w < 24; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			c, err := s.Claim(ctx, fmt.Sprintf("w%d", w), []string{"mock"})
			if err != nil {
				t.Error(err) // a busy error fails here too
				return
			}
			if c != nil {
				mu.Lock()
				seen[c.Run.ID]++
				fences[c.Attempt.Fence] = true
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()
	if len(seen) != runs || len(fences) != runs {
		t.Fatalf("expected %d distinct claimed runs and fences, got %d runs and %d fences", runs, len(seen), len(fences))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("run %d claimed %d times", id, n)
		}
	}
}

func TestClaimMatchesRuntimeAndTakesTheOldestRunAfterFirst(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	first := ingest(t, s, ctx).Runs[0].RunID
	second := ingest(t, s, ctx).Runs[0].RunID
	if c, err := s.Claim(ctx, "w1", []string{"llm"}); c != nil || err != nil {
		t.Fatalf("a worker without the agent's runtime claims nothing: %+v %v", c, err)
	}
	// the later-ingested run is due earlier, so it is claimed first
	exec(t, s, `UPDATE runs SET run_after=$2 WHERE id=$1`, first, ago(time.Minute))
	exec(t, s, `UPDATE runs SET run_after=$2 WHERE id=$1`, second, ago(2*time.Minute))
	if c := claim(t, s, ctx, "w1"); c == nil || c.Run.ID != second {
		t.Fatalf("expected run %d with the oldest run_after, got %+v", second, c)
	}
	if c := claim(t, s, ctx, "w2"); c == nil || c.Run.ID != first {
		t.Fatalf("expected run %d next, got %+v", first, c)
	}
}

func TestStaleWorkerCannotResurrectAReassignedRun(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	a := claim(t, s, ctx, "worker-a")
	expireLease(t, s, a.Attempt.ID)
	res, err := s.Reap(ctx)
	must(t, err)
	if res.Expired != 1 {
		t.Fatalf("reap: %+v", res)
	}
	if _, err := s.Heartbeat(ctx, a.Attempt.ID, a.Attempt.Fence); !errors.Is(err, ErrStale) {
		t.Fatalf("stale heartbeat must be rejected, got %v", err)
	}
	exec(t, s, `UPDATE runs SET run_after=$1`, ago(0))
	b := claim(t, s, ctx, "worker-b")
	if b == nil || b.Run.ID != a.Run.ID || b.Attempt.Fence <= a.Attempt.Fence {
		t.Fatalf("expected reassignment with a higher fence: %+v", b)
	}
	if _, err := s.Complete(ctx, a.Attempt.ID, a.Attempt.Fence, CompleteInput{Proposal: hold()}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale completion must be rejected, got %v", err)
	}
	if _, err := s.Complete(ctx, b.Attempt.ID, a.Attempt.Fence, CompleteInput{Proposal: hold()}); !errors.Is(err, ErrStale) {
		t.Fatalf("wrong fence must be rejected, got %v", err)
	}
	if _, err := s.Complete(ctx, b.Attempt.ID, b.Attempt.Fence, CompleteInput{Proposal: hold()}); err != nil {
		t.Fatal(err)
	}
	if st, _ := runStatus(t, s, a.Run.ID); st != "succeeded" {
		t.Fatalf("status %s", st)
	}
}

func TestDuplicateCompletionIsIdempotent(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	o1, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold(), Usage: map[string]float64{"tokens": 10}})
	must(t, err)
	o2, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold(), Usage: map[string]float64{"tokens": 10}})
	must(t, err)
	if o1.Duplicate || !o2.Duplicate {
		t.Fatalf("second delivery must be flagged duplicate: %+v %+v", o1, o2)
	}
	var usage []byte
	must(t, s.DB.QueryRowContext(ctx, `SELECT usage FROM runs WHERE id=$1`, c.Run.ID).Scan(&usage))
	var got map[string]float64
	if err := json.Unmarshal(usage, &got); err != nil || !reflect.DeepEqual(got, map[string]float64{"tokens": 10}) {
		t.Fatalf("usage counted twice: %s", usage)
	}
}

func TestCancelWhileRunningDiscardsTheProposal(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	out, err := s.Cancel(ctx, c.Run.ID)
	must(t, err)
	if out != "cancel_requested" {
		t.Fatal(out)
	}
	cancel, err := s.Heartbeat(ctx, c.Attempt.ID, c.Attempt.Fence)
	must(t, err)
	if !cancel {
		t.Fatal("heartbeat must report the cancellation")
	}
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); !errors.Is(err, ErrCancelled) {
		t.Fatalf("tools must stop after cancel, got %v", err)
	}
	// the race: the worker finished just as the operator cancelled
	if _, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()}); !errors.Is(err, ErrCancelled) {
		t.Fatalf("completion after cancel must be refused, got %v", err)
	}
	st, prop := runStatus(t, s, c.Run.ID)
	if st != "cancelled" || prop != nil {
		t.Fatalf("cancelled run must hold no proposal: %s %v", st, prop)
	}
}

func TestCancelQueuedAndTerminal(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	r := ingest(t, s, ctx)
	out, err := s.Cancel(ctx, r.Runs[0].RunID)
	must(t, err)
	if out != "cancelled" {
		t.Fatal(out)
	}
	if c := claim(t, s, ctx, "w"); c != nil {
		t.Fatal("a cancelled run must not be claimable")
	}
	if _, err := s.Cancel(ctx, r.Runs[0].RunID); !errors.Is(err, ErrTerminal) {
		t.Fatalf("got %v", err)
	}
}

func TestCancelOfARunningAttemptIsAcknowledgedByTheWorker(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	runID := ingest(t, s, ctx).Runs[0].RunID
	c := claim(t, s, ctx, "w1")

	if status, err := s.Cancel(ctx, runID); err != nil || status != "cancel_requested" {
		t.Fatalf("cancel: %v %s", err, status)
	}
	if cancel, err := s.AppendEvent(ctx, c.Attempt.ID, c.Attempt.Fence, "note", json.RawMessage(`{}`)); err != nil || !cancel {
		t.Fatalf("the worker must be told to stop: %v cancel=%v", err, cancel)
	}
	must(t, s.AckCancel(ctx, c.Attempt.ID, c.Attempt.Fence))
	must(t, s.AckCancel(ctx, c.Attempt.ID, c.Attempt.Fence)) // a duplicate ack changes nothing
	if status, _ := runStatus(t, s, runID); status != "cancelled" {
		t.Fatalf("run must end cancelled, got %s", status)
	}
	if err := s.AckCancel(ctx, c.Attempt.ID, c.Attempt.Fence+99); err == nil {
		t.Fatal("a wrong fence must be refused")
	}
}

func TestToolAllowlistAndBudgetAreEnforcedAtExecution(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1", "get_snapshot")
	a.Budgets.MaxToolCalls = 2
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_portfolio", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("undeclared tool must be forbidden, got %v", err)
	}
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "exec_shell", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); !errors.Is(err, ErrBudget) {
		t.Fatalf("budget must stop the third call, got %v", err)
	}
	if denied := count(t, s, `SELECT count(*) FROM run_events WHERE kind='tool_denied'`); denied != 3 {
		t.Fatalf("every denial must be audited, got %d", denied)
	}
}

// retry expires the attempt's lease, reaps it and claims the requeued run.
func retry(t *testing.T, s *Store, ctx context.Context, c *Claim) *Claim {
	t.Helper()
	expireLease(t, s, c.Attempt.ID)
	_, err := s.Reap(ctx)
	must(t, err)
	exec(t, s, `UPDATE runs SET run_after=$1`, ago(0))
	next := claim(t, s, ctx, "w")
	if next == nil || next.Run.ID != c.Run.ID {
		t.Fatalf("expected a retry of run %d: %+v", c.Run.ID, next)
	}
	return next
}

func useTools(t *testing.T, s *Store, ctx context.Context, c *Claim, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
}

func TestRetryGetsOnlyTheRemainingToolBudget(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1", "get_snapshot")
	a.Budgets.MaxToolCalls = 3
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	useTools(t, s, ctx, c, 2)
	c = retry(t, s, ctx, c)
	useTools(t, s, ctx, c, 1)
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); !errors.Is(err, ErrBudget) {
		t.Fatalf("the retry must get only the remainder, got %v", err)
	}
}

func TestFollowupWakeGetsTheFullToolBudget(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1", "get_snapshot")
	a.Budgets.MaxToolCalls = 2
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	useTools(t, s, ctx, c, 2)
	must(t, s.SetPendingWait(ctx, c.Attempt.ID, c.Attempt.Fence, 30, "check the next bar"))
	if _, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()}); err != nil {
		t.Fatal(err)
	}
	exec(t, s, `UPDATE runs SET wait_until=$1`, ago(time.Second))
	_, err := s.Reap(ctx)
	must(t, err)
	c = claim(t, s, ctx, "w")
	useTools(t, s, ctx, c, 2)
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); !errors.Is(err, ErrBudget) {
		t.Fatalf("the woken attempt keeps the bound, got %v", err)
	}
}

func TestLostClaimResponseNeverLowersTheToolCount(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1", "get_snapshot")
	a.Budgets.MaxToolCalls = 3
	a.Budgets.MaxAttempts = 3
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	useTools(t, s, ctx, c, 2)
	lost := retry(t, s, ctx, c) // the worker never receives this claim
	c = retry(t, s, ctx, lost)
	if _, err := s.AuthorizeTool(ctx, lost.Attempt.ID, lost.Attempt.Fence, "get_snapshot", nil); !errors.Is(err, ErrStale) {
		t.Fatalf("a reaped lost claim must be refused as stale, got %v", err)
	}
	useTools(t, s, ctx, c, 1)
	if _, err := s.AuthorizeTool(ctx, c.Attempt.ID, c.Attempt.Fence, "get_snapshot", nil); !errors.Is(err, ErrBudget) {
		t.Fatalf("a lost claim must not refill the budget, got %v", err)
	}
}

func TestExhaustedAttemptsEndInARecordedHold(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1")
	a.Budgets.MaxAttempts = 2
	must(t, s.UpsertAgent(ctx, a))
	r := ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	st, err := s.Fail(ctx, c.Attempt.ID, c.Attempt.Fence, "provider timeout", true)
	must(t, err)
	if st != "queued" {
		t.Fatalf("first failure must retry, got %s", st)
	}
	if claim(t, s, ctx, "w") != nil {
		t.Fatal("retry must wait for its backoff")
	}
	exec(t, s, `UPDATE runs SET run_after=$1`, ago(0))
	c = claim(t, s, ctx, "w")
	st, err = s.Fail(ctx, c.Attempt.ID, c.Attempt.Fence, "provider timeout", true)
	must(t, err)
	if st != "failed" {
		t.Fatalf("attempts exhausted must fail, got %s", st)
	}
	status, prop := runStatus(t, s, r.Runs[0].RunID)
	if status != "failed" || prop == nil {
		t.Fatalf("a failed run records a hold: %s %v", status, prop)
	}
	var p domain.Decision
	must(t, json.Unmarshal([]byte(*prop), &p))
	if p.Action != "hold" {
		t.Fatalf("failure must never produce a trade: %+v", p)
	}
}

func TestFollowupWaitsReleasesTheWorkerAndResumes(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	r := ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	must(t, s.SetPendingWait(ctx, c.Attempt.ID, c.Attempt.Fence, 30, "check the next bar"))
	out, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()})
	must(t, err)
	if out.Status != "waiting_for_event" {
		t.Fatalf("got %s", out.Status)
	}
	if claim(t, s, ctx, "w") != nil {
		t.Fatal("a waiting run must not be claimable before its deadline")
	}
	exec(t, s, `UPDATE runs SET wait_until=$1`, ago(time.Second))
	res, err := s.Reap(ctx)
	must(t, err)
	if res.Woken != 1 {
		t.Fatalf("reap: %+v", res)
	}
	c2 := claim(t, s, ctx, "w2")
	if c2 == nil || c2.Attempt.AttemptNo != 2 || c2.Run.ID != r.Runs[0].RunID {
		t.Fatalf("resumption must be a fresh second attempt: %+v", c2)
	}
	if string(c2.Notes) == "[]" {
		t.Fatal("the session must carry the earlier attempt's note")
	}
	out, err = s.Complete(ctx, c2.Attempt.ID, c2.Attempt.Fence, CompleteInput{Proposal: hold()})
	must(t, err)
	if out.Status != "succeeded" {
		t.Fatalf("got %s", out.Status)
	}
}

// A valid engine entry opens a shadow position; wakes then replace its tripwires and close it.
func TestCompleteOpensAPositionThatWakesCanChangeAndClose(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	runAs(t, s, ctx, "engine", entryPayload, openDecision())
	var id int64
	must(t, s.DB.QueryRowContext(ctx, `SELECT id FROM shadow_positions WHERE status='open'`).Scan(&id))
	runAs(t, s, ctx, "monitor", wakePayload(id, 98), domain.Decision{Action: "set_tripwires", PositionID: id, Tripwires: []domain.Tripwire{{Kind: "opposite_flip"}}})
	var raw []byte
	must(t, s.DB.QueryRowContext(ctx, `SELECT plan FROM shadow_positions WHERE id=$1`, id).Scan(&raw))
	var plan struct {
		MaxBars      int               `json:"maxBars"`
		Tripwires    []domain.Tripwire `json:"tripwires"`
		TripwiresRev int               `json:"tripwiresRev"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil || plan.MaxBars != 30 || len(plan.Tripwires) != 1 || plan.Tripwires[0].Kind != "opposite_flip" || plan.TripwiresRev != 1 {
		t.Fatalf("plan after set_tripwires: %s %v", raw, err)
	}
	runAs(t, s, ctx, "monitor", wakePayload(id, 98), domain.Decision{Action: "close", PositionID: id})
	var status, reason string
	var realized float64
	must(t, s.DB.QueryRowContext(ctx, `SELECT status, exit_reason, realized FROM shadow_positions WHERE id=$1`, id).Scan(&status, &reason, &realized))
	if status != "closed" || reason != "agent_close" || realized != 10 {
		t.Fatalf("close: %s %s %v", status, reason, realized)
	}
	for _, kind := range []string{"opened", "tripwires", "exit"} {
		if n := count(t, s, `SELECT count(*) FROM position_events WHERE position_id=$1 AND kind=$2`, id, kind); n != 1 {
			t.Fatalf("%s events: %d", kind, n)
		}
	}
}

// A stored plan that is not a JSON object fails the wake instead of losing plan keys.
func TestSetTripwiresRefusesANullStoredPlan(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	runAs(t, s, ctx, "engine", entryPayload, openDecision())
	var id int64
	must(t, s.DB.QueryRowContext(ctx, `SELECT id FROM shadow_positions WHERE status='open'`).Scan(&id))
	exec(t, s, `UPDATE shadow_positions SET plan='null' WHERE id=$1`, id)
	_, err := s.Ingest(ctx, IngestInput{IdemKey: "null-plan", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "monitor", Trigger: "test", Payload: json.RawMessage(wakePayload(id, 98)), AgentID: "a1"})
	must(t, err)
	c := claim(t, s, ctx, "w")
	d := domain.Decision{Action: "set_tripwires", PositionID: id, Tripwires: []domain.Tripwire{{Kind: "opposite_flip"}}}
	if _, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: &d}); err == nil || !strings.Contains(err.Error(), "position plan") {
		t.Fatalf("a null plan must fail the wake: %v", err)
	}
}

// Stored session notes that are not a JSON array fail the completion instead of being replaced.
func TestCompleteRefusesNonArraySessionNotes(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	exec(t, s, `UPDATE sessions SET notes='{}'`)
	if _, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()}); err == nil || !strings.Contains(err.Error(), "session notes") {
		t.Fatalf("object notes must fail the completion: %v", err)
	}
}

// A nil list binds SQL NULL, so the NOT NULL columns still refuse it.
func TestNilListsAreRefused(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1")
	a.AllowedTools = nil
	for _, err := range []error{s.UpsertAgent(ctx, a), s.RegisterWorker(ctx, "w1", nil, nil)} {
		if err == nil || !strings.Contains(err.Error(), "NOT NULL") {
			t.Fatalf("nil tools and nil runtimes must hit NOT NULL, got %v", err)
		}
	}
	// an empty list is a value, not a missing one
	must(t, s.RegisterWorker(ctx, "w2", []string{}, nil))
	var runtimes string
	must(t, s.DB.QueryRowContext(ctx, `SELECT runtimes FROM workers WHERE id='w2'`).Scan(&runtimes))
	if runtimes != "[]" {
		t.Fatalf("empty runtimes stored as %q, want []", runtimes)
	}
}

func TestFollowupPastTheFreshnessBudgetIsRefused(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1")
	a.Budgets.FreshnessSeconds = 120
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	// 120 s budget minus the 60 s margin leaves about 60 s for the delay
	err := s.SetPendingWait(ctx, c.Attempt.ID, c.Attempt.Fence, 90, "wait for the next bar")
	if err == nil {
		t.Fatal("a delay past the freshness budget must be refused")
	}
	// the limit shrinks as the snapshot ages, so accept a few seconds of test runtime
	var limit int
	_, after, _ := strings.Cut(err.Error(), "over the limit of ")
	if _, serr := fmt.Sscanf(after, "%d seconds", &limit); serr != nil || limit < 50 || limit > 60 {
		t.Fatalf("the refusal must name a limit near 60 seconds: %v", err)
	}
	must(t, s.SetPendingWait(ctx, c.Attempt.ID, c.Attempt.Fence, 30, "check the close"))
	out, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()})
	must(t, err)
	if out.Status != "waiting_for_event" {
		t.Fatalf("a delay inside the budget must still wait: %s", out.Status)
	}
}

func TestFollowupPastTheFollowupBudgetIsRefused(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1")
	a.Budgets.MaxFollowups = 1
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	exec(t, s, `UPDATE runs SET followups_used=1 WHERE id=$1`, c.Run.ID)
	err := s.SetPendingWait(ctx, c.Attempt.ID, c.Attempt.Fence, 30, "one more look")
	if err == nil || !strings.Contains(err.Error(), "follow-up budget") {
		t.Fatalf("a spent follow-up budget must refuse the request: %v", err)
	}
	out, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()})
	must(t, err)
	if out.Status != "succeeded" {
		t.Fatalf("got %s", out.Status)
	}
}

func TestInvalidProposalIsRecordedNeverCommitted(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	bad := &domain.Decision{Action: "open", Side: "long", Notional: 100, Stop: 105} // stop above entry 100
	out, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: bad})
	must(t, err)
	if out.Validation.Valid || out.Validation.Committed {
		t.Fatalf("wrong-side stop must be invalid and uncommitted: %+v", out.Validation)
	}
	if count(t, s, `SELECT count(*) FROM run_events WHERE kind='proposal_rejected'`) != 1 {
		t.Fatal("rejection must be audited")
	}
}

func TestShadowComparisonInEitherArrivalOrder(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	engine := func(key string) IngestResult {
		r, err := s.Ingest(ctx, IngestInput{IdemKey: key, Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: payload()})
		must(t, err)
		return r
	}
	cmp := func(id int64) string {
		var v string
		must(t, s.DB.QueryRowContext(ctx, `SELECT comparison FROM runs WHERE id=$1`, id).Scan(&v))
		return v
	}
	// legacy arrives after the agent finished
	r1 := engine("e1")
	c := claim(t, s, ctx, "w")
	_, err := s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()})
	must(t, err)
	if cmp(r1.Runs[0].RunID) != "pending" {
		t.Fatal("engine snapshot without a legacy decision stays pending")
	}
	_, err = s.SetLegacy(ctx, "e1", json.RawMessage(`{"decision":{"action":"hold"}}`))
	must(t, err)
	if cmp(r1.Runs[0].RunID) != "agree" {
		t.Fatal("hold vs hold must agree")
	}
	// legacy arrives first
	r2 := engine("e2")
	_, err = s.SetLegacy(ctx, "e2", json.RawMessage(`{"decision":{"action":"open","side":"long"}}`))
	must(t, err)
	c = claim(t, s, ctx, "w")
	_, err = s.Complete(ctx, c.Attempt.ID, c.Attempt.Fence, CompleteInput{Proposal: hold()})
	must(t, err)
	if cmp(r2.Runs[0].RunID) != "differ" {
		t.Fatal("hold vs open must differ")
	}
}

func TestClaimOnlyOverdueRollsBackOnEventFailure(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	second := ingest(t, s, ctx).Runs[0].RunID
	exec(t, s, `UPDATE runs SET run_after=$1`, ago(time.Hour))
	exec(t, s, fmt.Sprintf(`CREATE TRIGGER reject_status BEFORE INSERT ON run_events
		WHEN NEW.run_id=%d AND NEW.kind='status' BEGIN SELECT RAISE(ABORT,'event failed'); END`, second))
	if c, err := s.Claim(ctx, "w", []string{"mock"}); c != nil || err == nil || !strings.Contains(err.Error(), "event failed") {
		t.Fatalf("claim=%v err=%v", c, err)
	}
	if count(t, s, `SELECT count(*) FROM runs WHERE status='queued'`) != 2 || count(t, s, `SELECT count(*) FROM run_events WHERE kind='status'`) != 0 {
		t.Fatal("partial expiry survived rollback")
	}
	exec(t, s, `DROP TRIGGER reject_status`)
	if claim(t, s, ctx, "w") != nil || count(t, s, `SELECT count(*) FROM runs WHERE status='expired'`) != 2 || count(t, s, `SELECT count(*) FROM attempts`) != 0 {
		t.Fatal("only overdue work should expire without a claim")
	}
}

func TestQueuedExpiryClaimAndReap(t *testing.T) {
	for _, seconds := range []int{0, 60} {
		for _, reapFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("deadline=%d/reapFirst=%t", seconds, reapFirst), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					checkQueuedExpiry(t, seconds, reapFirst)
				})
			})
		}
	}
}

func checkQueuedExpiry(t *testing.T, seconds int, reapFirst bool) {
	s, ctx := lite(t)
	a := agent("a1")
	a.Budgets.DeadlineSeconds = seconds
	must(t, s.UpsertAgent(ctx, a))
	if seconds == 0 {
		exec(t, s, `UPDATE agents SET budgets='{}'`)
		seconds = 900
	}
	enqueue := func(age time.Duration) int64 {
		id := ingest(t, s, ctx).Runs[0].RunID
		exec(t, s, `UPDATE runs SET run_after=$2 WHERE id=$1`, id, ago(age))
		return id
	}
	deadline := secs(seconds)
	old := enqueue(deadline + time.Microsecond)
	equal := enqueue(deadline)
	fresh := enqueue(deadline - time.Microsecond)
	future := enqueue(-time.Microsecond)
	cancelled := enqueue(deadline + time.Second)
	_, err := s.Cancel(ctx, cancelled)
	must(t, err)
	reap := func(want int) {
		t.Helper()
		res, err := s.Reap(ctx)
		must(t, err)
		if res != (ReapResult{Aged: want}) {
			t.Fatalf("reap: %+v, want %d aged", res, want)
		}
	}
	if reapFirst {
		reap(1)
	}
	for _, id := range []int64{equal, fresh} {
		if c := claim(t, s, ctx, "w"); c == nil || c.Run.ID != id {
			t.Fatalf("want run %d, got %+v", id, c)
		}
	}
	reap(0)
	var path string
	must(t, s.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path))
	must(t, s.DB.Close())
	d, err := db.Open(ctx, path)
	must(t, err)
	defer d.Close()
	s = NewDB(d)
	reap(0)
	if c := claim(t, s, ctx, "w"); c != nil {
		t.Fatalf("unexpected claim after reopen: %+v", c)
	}
	for id, want := range map[int64]string{future: "queued", equal: "running", fresh: "running", cancelled: "cancelled"} {
		if got, _ := runStatus(t, s, id); got != want {
			t.Fatalf("run %d: got %s, want %s", id, got, want)
		}
	}
	detail, err := s.GetRun(ctx, old)
	must(t, err)
	r := detail.Run
	var proposal domain.Decision
	must(t, json.Unmarshal(r.Proposal, &proposal))
	if r.Status != "expired" || r.StopReason != "expired in queue" || r.FinishedAt == nil || proposal.Action != "hold" ||
		r.AttemptsMade != 0 || len(detail.Attempts) != 0 || r.Comparison != "no_legacy" {
		t.Fatalf("expired run: %+v", detail)
	}
	if events := detail.Events; len(events) != 2 || events[1].Kind != "status" || events[1].AttemptID != nil ||
		!strings.Contains(string(events[1].Payload), `"status":"expired"`) {
		t.Fatalf("expiry events: %+v", events)
	}
}

func TestIngestRejectsAnOversizedSnapshot(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	big := json.RawMessage(`{"pad":"` + strings.Repeat("x", MaxSnapshotBytes) + `"}`)
	_, err := s.Ingest(ctx, IngestInput{IdemKey: "big", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: big})
	if err == nil {
		t.Fatal("a snapshot over the cap must be refused, not stored and later cut into invalid JSON")
	}
	if n := count(t, s, `SELECT count(*) FROM snapshots`); n != 0 {
		t.Fatalf("nothing may be stored for a refused snapshot, found %d", n)
	}
}

func TestRejectedProposalComparesAsHold(t *testing.T) {
	open := []byte(`{"action":"open","side":"long"}`)
	legacyOpen := []byte(`{"action":"open","side":"long"}`)
	legacyHold := []byte(`{"action":"hold"}`)
	rejected := []byte(`{"valid":false}`)
	if got := compareJSON(open, rejected, legacyOpen); got != "differ" {
		t.Errorf("rejected open vs engine open: %s, want differ", got)
	}
	if got := compareJSON(open, rejected, legacyHold); got != "agree" {
		t.Errorf("rejected open vs engine hold: %s, want agree", got)
	}
	if got := compareJSON(open, []byte(`{"valid":true}`), legacyOpen); got != "agree" {
		t.Errorf("valid open vs engine open: %s, want agree", got)
	}
}

func TestHeartbeatKeepsABusyWorkerOnline(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	must(t, s.RegisterWorker(ctx, "busy", []string{"mock"}, nil))
	c := claim(t, s, ctx, "busy")
	exec(t, s, `UPDATE workers SET last_seen=$1 WHERE id='busy'`, ago(time.Minute))
	if _, err := s.Heartbeat(ctx, c.Attempt.ID, c.Attempt.Fence); err != nil {
		t.Fatal(err)
	}
	var seen time.Time
	if err := s.DB.QueryRowContext(ctx, `SELECT last_seen FROM workers WHERE id='busy'`).Scan(&seen); err != nil || time.Since(seen) > 15*time.Second {
		t.Fatalf("a heartbeat must refresh the worker: %v %v", seen, err)
	}
}

// leaseLeft is the attempt's remaining lease in seconds.
func leaseLeft(t *testing.T, s *Store, attemptID int64) float64 {
	t.Helper()
	var until time.Time
	must(t, s.DB.QueryRowContext(context.Background(), `SELECT lease_expires_at FROM attempts WHERE id=$1`, attemptID).Scan(&until))
	return time.Until(until).Seconds()
}

func TestClaimAndHeartbeatHonorTheAgentLease(t *testing.T) {
	s, ctx := lite(t)
	a := agent("a1")
	a.Budgets.LeaseSeconds = 10
	must(t, s.UpsertAgent(ctx, a))
	ingest(t, s, ctx)
	before := time.Now()
	c := claim(t, s, ctx, "w")
	if d := c.Attempt.LeaseUntil.Sub(c.Attempt.StartedAt); d < 9*time.Second || d > 11*time.Second {
		t.Fatalf("claim lease = %v after claim, want 10s", d)
	}
	// the stored lease reads back as the claim time plus 10 s
	var stored time.Time
	must(t, s.DB.QueryRowContext(ctx, `SELECT lease_expires_at FROM attempts WHERE id=$1`, c.Attempt.ID).Scan(&stored))
	if d := stored.Sub(before.Add(10 * time.Second)); d < -time.Second || d > time.Second {
		t.Fatalf("stored lease %v is %v from the claim time plus 10s", stored, d)
	}
	exec(t, s, `UPDATE attempts SET lease_expires_at=$2 WHERE id=$1`, c.Attempt.ID, ago(-2*time.Second))
	_, err := s.Heartbeat(ctx, c.Attempt.ID, c.Attempt.Fence)
	must(t, err)
	if left := leaseLeft(t, s, c.Attempt.ID); left < 9 || left > 10.5 {
		t.Fatalf("heartbeat lease left = %.2fs, want heartbeat time plus 10s", left)
	}
}

func TestClaimKeepsTheDefaultLeaseWithoutABudget(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	ingest(t, s, ctx)
	c := claim(t, s, ctx, "w")
	if d := c.Attempt.LeaseUntil.Sub(c.Attempt.StartedAt); d < 29*time.Second || d > 31*time.Second {
		t.Fatalf("default lease = %v after claim, want 30s", d)
	}
	// Shorten the lease first, so only a real extension passes the check below.
	exec(t, s, `UPDATE attempts SET lease_expires_at=$2 WHERE id=$1`, c.Attempt.ID, ago(-2*time.Second))
	_, err := s.Heartbeat(ctx, c.Attempt.ID, c.Attempt.Fence)
	must(t, err)
	if left := leaseLeft(t, s, c.Attempt.ID); left < 29 || left > 30.5 {
		t.Fatalf("default heartbeat lease left = %.2fs, want heartbeat time plus 30s", left)
	}
}

// The JSON list columns read back as the lists that were written.
func TestListsSurviveTheJSONColumns(t *testing.T) {
	s, ctx := lite(t)
	tools, runtimes := []string{"get_snapshot", "get_portfolio"}, []string{"mock", "llm"}
	must(t, s.UpsertAgent(ctx, agent("a1", tools...)))
	must(t, s.RegisterWorker(ctx, "w1", runtimes, nil))
	ingest(t, s, ctx)
	c, err := s.Claim(ctx, "w1", runtimes)
	must(t, err)
	if c == nil || !reflect.DeepEqual(c.Agent.AllowedTools, tools) {
		t.Fatalf("claimed agent tools: %+v", c)
	}
	var raw []byte
	must(t, s.DB.QueryRowContext(ctx, `SELECT runtimes FROM workers WHERE id='w1'`).Scan(&raw))
	var got []string
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, runtimes) {
		t.Fatalf("worker runtimes: %s %v", raw, err)
	}
	agents, err := s.ListAgents(ctx)
	must(t, err)
	if len(agents) != 1 || !reflect.DeepEqual(agents[0].AllowedTools, tools) {
		t.Fatalf("ListAgents: %+v", agents)
	}
	st, err := s.Stats(ctx)
	must(t, err)
	if len(st.Workers) != 1 || !reflect.DeepEqual(st.Workers[0].Runtimes, runtimes) {
		t.Fatalf("Stats workers: %+v", st.Workers)
	}
}
