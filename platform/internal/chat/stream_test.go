package chat

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func newTurn(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	ctx, d := t.Context(), testutil.DB(t)
	thread, err := CreateThread(ctx, d, "Oil", "WTICO/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	user, err := AppendMessage(ctx, d, thread, "user", "price?", nil)
	if err != nil {
		t.Fatal(err)
	}
	return d, thread, user
}

func TestStreamReply(t *testing.T) {
	ctx := t.Context()
	d, thread, user := newTurn(t)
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
	err := StreamReply(ctx, d, thread, user, slices.Values([]Step{source}), func(event Event) error {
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
	for _, stage := range []string{"source", "delta", "cancel", "cancelBeforeDelta", "cancelAfterDelta", "empty", "store", "done"} {
		t.Run(stage, func(t *testing.T) {
			d, key, user := newTurn(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			failure := errors.New(stage)
			if stage == "store" {
				if _, err := d.Exec("CREATE TRIGGER reject BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(FAIL, 'store'); END"); err != nil {
					t.Fatal(err)
				}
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
					if stage == "cancelAfterDelta" {
						cancel()
					}
					if (stage == "cancel" || stage == "delta") && (more || callCtx.Err() != context.Canceled) {
						t.Fatal("source did not receive cancellation")
					}
					if more && stage == "source" {
						yield("", failure)
					}
				}
			}
			var events []string
			err := StreamReply(ctx, d, key, user, slices.Values([]Step{source}), func(event Event) error {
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
			rows := 1
			switch stage {
			case "empty":
				want = nil
			case "done":
				want = append(want, "done")
				rows = 2
			case "cancel", "cancelAfterDelta":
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

func TestStreamReplyDispatch(t *testing.T) {
	for _, stop := range []string{"before", "round1", "tool1", "tool2", ""} {
		t.Run("cancelAfter_"+stop, func(t *testing.T) {
			d, thread, user := newTurn(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if stop == "before" {
				cancel()
			}
			names := []string{"round1", "tool1", "tool2", "round2"}
			var calls []string
			var steps []Step
			for _, name := range names {
				steps = append(steps, func(context.Context) iter.Seq2[string, error] {
					calls = append(calls, name)
					return func(yield func(string, error) bool) {
						if name == stop {
							cancel()
						}
						if name == "round2" {
							yield("answer", nil)
						}
					}
				})
			}
			var events []string
			err := StreamReply(ctx, d, thread, user, slices.Values(steps), func(e Event) error {
				events = append(events, e.Type)
				return nil
			})
			if stop == "" {
				if err != nil || !slices.Equal(calls, names) || !slices.Equal(events, []string{"delta", "done"}) {
					t.Fatalf("calls %v events %v error %v", calls, events, err)
				}
				return
			}
			if !errors.Is(err, context.Canceled) || !slices.Equal(calls, names[:slices.Index(names, stop)+1]) || len(events) != 0 {
				t.Fatalf("calls %v events %v error %v", calls, events, err)
			}
			if history, err := Messages(t.Context(), d, thread); err != nil || len(history) != 1 {
				t.Fatalf("history: %+v %v", history, err)
			}
		})
	}
}

func TestStreamReplySuperseded(t *testing.T) {
	ctx := t.Context()
	d, thread, user := newTurn(t)
	reply := func(key, text string, send func(Event) error) error {
		step := func(context.Context) iter.Seq2[string, error] {
			return func(yield func(string, error) bool) { yield(text, nil) }
		}
		return StreamReply(ctx, d, thread, key, slices.Values([]Step{step}), send)
	}
	err := reply(user, "obsolete", func(e Event) error {
		if e.Type == "done" {
			t.Fatal("sent stale completion")
		}
		if _, err := d.Exec("DELETE FROM chat_messages WHERE source_key=?", user); err != nil {
			t.Fatal(err)
		}
		next, err := AppendMessage(ctx, d, thread, "user", "replacement", nil)
		if err != nil {
			t.Fatal(err)
		}
		return reply(next, "current", func(Event) error { return nil })
	})
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("superseded reply: %v", err)
	}
	history, err := Messages(ctx, d, thread)
	if err != nil || len(history) != 2 || history[0].Content != "replacement" || history[1].Content != "current" {
		t.Fatalf("history: %+v %v", history, err)
	}

	other, err := CreateThread(ctx, d, "Other", "WTICO/USD", "M5")
	if err != nil {
		t.Fatal(err)
	}
	otherUser, err := AppendMessage(ctx, d, other, "user", "another question", nil)
	if err != nil {
		t.Fatal(err)
	}
	otherHistory, err := Messages(ctx, d, other)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{otherUser, history[1].Key} {
		err := reply(key, "misdirected", func(e Event) error {
			if e.Type == "done" {
				t.Errorf("sent completion for invalid user key %q", key)
			}
			return nil
		})
		if !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("reply to invalid user key %q: %v", key, err)
		}
		for id, want := range map[string][]Message{thread: history, other: otherHistory} {
			if got, err := Messages(ctx, d, id); err != nil || !slices.Equal(got, want) {
				t.Fatalf("history for %q after reply to %q: %+v %v", id, key, got, err)
			}
		}
	}
}

func TestStreamReplyStopsClaudeCode(t *testing.T) {
	d, thread, user := newTurn(t)
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho $$ >> \"$0.pid\"\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	model := runtime.NewClaudeCode(bin, nil, nil)
	model.Deadline = 10 * time.Second
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	step := func(callCtx context.Context) iter.Seq2[string, error] {
		return func(yield func(string, error) bool) {
			_, _, err := model.Chat(callCtx, map[string]any{"messages": []map[string]any{{"role": "user", "content": "price?"}}})
			yield("", err)
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- StreamReply(ctx, d, thread, user, slices.Values([]Step{step, step}), func(e Event) error {
			t.Errorf("unexpected event: %+v", e)
			return nil
		})
	}()
	var pid int
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		raw, err := os.ReadFile(bin + ".pid")
		if err == nil && strings.HasSuffix(string(raw), "\n") {
			pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		t.Fatal("stub did not start")
	}
	end := time.Now().Add(2 * time.Second)
	cancel()
	select {
	case err := <-done:
		if err == nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) || time.Now().After(end) {
			t.Fatalf("child %d or stream did not stop on cancellation: %v", pid, err)
		}
	case <-time.After(time.Until(end)):
		t.Error("stream did not return within two seconds")
		// Let the adapter reap its child under its own deadline.
		select {
		case <-done:
		case <-time.After(model.Deadline):
			t.Fatal("stream still running after model deadline")
		}
	}
	if raw, err := os.ReadFile(bin + ".pid"); err != nil || string(raw) != strconv.Itoa(pid)+"\n" {
		t.Fatalf("unexpected starts: %q %v", raw, err)
	}
	if history, err := Messages(t.Context(), d, thread); err != nil || len(history) != 1 {
		t.Fatalf("history: %+v %v", history, err)
	}
}

// streamedModel answers each round with the next list of chunks.
func streamedModel(t *testing.T, rounds ...[]string) *runtime.Gateway {
	g := scriptedModel(t, nil)
	g.Record = func(context.Context, runtime.SpendCall) error { return nil }
	g.HTTP.Transport = modelTransport(func(*http.Request) (*http.Response, error) {
		if len(rounds) == 0 {
			t.Fatal("one more round")
		}
		body := strings.Join(rounds[0], "\n\n")
		rounds = rounds[1:]
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return g
}

var (
	lookFirst = []string{`data: {"choices":[{"delta":{"content":"Let me "}}]}`, `data: {"choices":[{"delta":{"content":"look."}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"1","function":{"name":"price_distance","arguments":"{\"from\":1,"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"to\":2}"}}]},"finish_reason":"tool_calls"}]}`, "data: [DONE]"}
	thenAnswer = []string{`data: {"choices":[{"delta":{"content":"It is "}}]}`, `data: {"choices":[{"delta":{"content":"1."},"finish_reason":"stop"}]}`, "data: [DONE]"}
	brokenText = []string{`data: {"choices":[{"delta":{"content":"It is "}}]}`}
)

func TestStreamedTextBeforeACallIsNotStored(t *testing.T) {
	d, thread, user := newTurn(t)
	err := StreamReply(t.Context(), d, thread, user, ModelSteps(streamedModel(t, lookFirst, thenAnswer), &ToolGateway{}, "", ""), func(Event) error { return nil })
	if rows, readErr := Messages(t.Context(), d, thread); err != nil || readErr != nil || len(rows) != 2 || rows[1].Content != "It is 1." {
		t.Fatalf("messages: %+v read=%v err=%v", rows, readErr, err)
	}
}

func TestABrokenStreamStoresNothing(t *testing.T) {
	d, thread, user := newTurn(t)
	err := StreamReply(t.Context(), d, thread, user, ModelSteps(streamedModel(t, lookFirst, brokenText), &ToolGateway{}, "", ""), func(Event) error { return nil })
	if rows, readErr := Messages(t.Context(), d, thread); err == nil || readErr != nil || len(rows) != 1 {
		t.Fatalf("messages: %+v read=%v err=%v", rows, readErr, err)
	}
}

// Without a database, an attempt to store the answer would end the test.
func TestFailedStreamedRoundsSendEachPartOnce(t *testing.T) {
	looked := []string{"delta Let me ", "delta look.", "price_distance running", "price_distance done"}
	for name, c := range map[string]struct {
		rounds [][]string
		stopAt string // the event whose send fails
		want   []string
	}{
		"broken answer":  {[][]string{lookFirst, brokenText}, "", append(slices.Clone(looked), "delta It is ")},
		"broken call":    {[][]string{lookFirst[:3]}, "", looked[:2]},
		"refused answer": {[][]string{{`data: {"choices":[{"delta":{"content":"No"}}]}`, `data: {"choices":[{"delta":{"refusal":"no"},"finish_reason":"stop"}]}`}}, "", []string{"delta No"}},
		"stop":           {[][]string{lookFirst}, looked[0], looked[:1]},
		"stop later":     {[][]string{lookFirst, thenAnswer}, "delta It is ", append(slices.Clone(looked), "delta It is ")},
	} {
		t.Run(name, func(t *testing.T) {
			var events []string
			note := func(event string) error {
				if events = append(events, event); event == c.stopAt {
					return errors.New("connection closed")
				}
				return nil
			}
			g := &ToolGateway{Progress: func(name, state string) error { return note(name + " " + state) }}
			err := StreamReply(t.Context(), nil, "", "", ModelSteps(streamedModel(t, c.rounds...), g, "", ""), func(e Event) error { return note(e.Type + " " + e.Text) })
			if err == nil || (c.stopAt != "") != (err.Error() == "connection closed") || !slices.Equal(events, c.want) {
				t.Errorf("events %q, err %v", events, err)
			}
		})
	}
}
