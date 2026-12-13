package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/queue"
)

// RunDecision asks once about the prepared paper snapshot, without tools.
// Only the model has the short deadline. RecordDecision opens the transaction
// after the call and still honors cancellation of the whole cycle.
func (l *LLM) RunDecision(ctx context.Context, store *queue.Store, key string, snapshot json.RawMessage, timeout time.Duration) (queue.IngestResult, error) {
	claim := &queue.Claim{Snapshot: queue.Snapshot{Payload: snapshot}}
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
	return store.RecordDecision(ctx, key, snapshot, d)
}
