package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/queue"
)

var activeDecisions sync.Map // stack and bar -> closed when the owner finishes

// RunDecision replays a committed combo and bar regardless of the caller key.
// Only the model has the short deadline. A crash, cancellation or rollback
// before commit leaves no durable claim, so a retry may call the model again.
func (l *LLM) RunDecision(ctx context.Context, store *queue.Store, _ string, snapshot json.RawMessage, timeout time.Duration) (queue.IngestResult, error) {
	in, err := queue.PreparePaperDecision(snapshot)
	if err != nil {
		return queue.IngestResult{}, err
	}
	key := struct {
		db  *sql.DB
		bar string
	}{store.DB, in.IdemKey}
	done := make(chan struct{})
	for {
		owner, busy := activeDecisions.LoadOrStore(key, done)
		if !busy {
			break
		}
		select {
		case <-ctx.Done():
			return queue.IngestResult{}, ctx.Err()
		case <-owner.(chan struct{}):
		}
	}
	defer close(done)
	defer activeDecisions.Delete(key)
	if res, err := store.LookupDecision(ctx, in); err != nil || res.SnapshotID != 0 {
		return res, err
	}

	claim := &queue.Claim{Snapshot: queue.Snapshot{Payload: in.Payload}}
	claim.Agent.Budgets.MaxRounds = 1
	modelCtx, cancel := context.WithTimeout(ctx, timeout)
	out, err := l.Run(modelCtx, Input{Claim: claim, Emit: func(string, any) {}})
	timedOut := modelCtx.Err() == context.DeadlineExceeded
	cancel()
	if ctx.Err() != nil {
		return queue.IngestResult{}, ctx.Err()
	}

	// Never journal provider diagnostics or parse errors containing model text.
	d := domain.Hold("missing decision")
	switch {
	case timedOut || hasReason(err, ReasonTimeout) || errors.Is(err, context.DeadlineExceeded):
		d = domain.Hold("model timeout")
	case err != nil:
		d = domain.Hold("provider error")
	case out.StopReason == "completed":
		switch out.Proposal.Action {
		case "open", "close", "hold":
			d = *out.Proposal
		default:
			d = domain.Hold("malformed decision") // wake actions are not paper decisions
		}
	case out.StopReason == "model refusal", out.StopReason == "malformed decision", out.StopReason == "empty model reply":
		d = domain.Hold(out.StopReason)
	}
	return store.RecordDecision(ctx, in.IdemKey, in.Payload, d)
}
