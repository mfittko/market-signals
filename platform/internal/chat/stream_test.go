package chat

import (
	"context"
	"errors"
	"iter"
	"slices"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestStreamReply(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	thread, err := CreateThread(ctx, d, "Oil", "WTICO/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AppendMessage(ctx, d, thread, "user", "price?", nil); err != nil {
		t.Fatal(err)
	}
	var events []Event
	source := func(ctx context.Context) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			for i, text := range []string{"€", "80", " ", "80", "\n"} {
				if !yield(text, nil) {
					return
				}
				if len(events) != i+1 || events[i] != (Event{Type: "delta", Text: text}) {
					t.Fatalf("delta %d was not delivered immediately: %+v", i, events)
				}
				if history, err := Messages(ctx, d, thread); err != nil || len(history) != 1 {
					t.Fatalf("partial history: %+v %v", history, err)
				}
			}
		}
	}
	const reply = "€80 80\n"
	err = StreamReply(ctx, d, thread, source, func(event Event) error {
		events = append(events, event)
		if event.Type == "done" {
			history, err := Messages(ctx, d, thread)
			if err != nil || len(history) != 2 || history[0].Content != "price?" ||
				history[1].Role != "assistant" || history[1].Content != reply {
				t.Fatalf("history at completion: %+v %v", history, err)
			}
		}
		return nil
	})
	if err != nil || len(events) != 6 || events[5] != (Event{Type: "done", Reply: reply}) {
		t.Fatalf("events: %+v %v", events, err)
	}
	if history, err := Messages(ctx, d, thread); err != nil || len(history) != 2 {
		t.Fatalf("final history: %+v %v", history, err)
	}
}

func TestStreamReplyFailure(t *testing.T) {
	for _, stage := range []string{"source", "delta", "cancel", "cancelBeforeDelta", "empty", "store", "done"} {
		t.Run(stage, func(t *testing.T) {
			d := testutil.DB(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failure := errors.New(stage)
			key, err := CreateThread(ctx, d, "Oil", "WTICO/USD", "M5")
			if err != nil {
				t.Fatal(err)
			}
			if stage == "store" {
				key = "missing"
			}
			source := func(callCtx context.Context) iter.Seq2[string, error] {
				return func(yield func(string, error) bool) {
					if stage == "empty" {
						return
					}
					if stage == "cancelBeforeDelta" {
						cancel()
					}
					more := yield("text", nil)
					if stage == "cancel" && (more || callCtx.Err() != context.Canceled) {
						t.Fatal("source did not receive cancellation")
					}
					if more && stage == "source" {
						yield("", failure)
					}
				}
			}
			var events []string
			err = StreamReply(ctx, d, key, source, func(event Event) error {
				events = append(events, event.Type)
				if stage == "cancel" {
					cancel()
				}
				if event.Type == stage {
					return failure
				}
				return nil
			})
			want := []string{"delta"}
			rows := 0
			switch stage {
			case "empty":
				want = nil
			case "done":
				want = append(want, "done")
				rows = 1
			case "cancel":
				failure = context.Canceled
			case "cancelBeforeDelta":
				want = nil
				failure = context.Canceled
			}
			if err == nil || (stage != "empty" && stage != "store" && !errors.Is(err, failure)) || !slices.Equal(events, want) {
				t.Fatalf("events: %v error: %v", events, err)
			}
			if history, err := Messages(t.Context(), d, key); err != nil || len(history) != rows {
				t.Fatalf("history: %+v %v", history, err)
			}
		})
	}
}
