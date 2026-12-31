package prediction

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/indicator"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func TestCurrentRechecksTheGoStoreBeforeRetry(t *testing.T) {
	for _, mode := range []string{"unchanged", "disabled", "cleared", "rotated", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, d, q := t.Context(), testutil.DB(t), sample()
			write := func(key, enabled string) {
				t.Helper()
				if _, _, err := settings.Write(ctx, d, settings.FromImport, map[string]any{"predictionEnabled": enabled, "TYPESAFE_API_KEY": key}, nil); err != nil {
					t.Fatal(err)
				}
			}
			write(q.Key, "1")
			calls := 0
			s := Service{
				Now: func() time.Time { return q.Now },
				LoadCandles: func(ctx context.Context, _, _ string) ([]indicator.Candle, error) {
					return q.LoadCandles(ctx)
				},
				Transport: transport(func(*http.Request) (*http.Response, error) {
					calls++
					if calls > 1 {
						return response(200, answer)
					}
					switch mode {
					case "disabled":
						write(q.Key, "0")
					case "cleared":
						write("", "1")
					case "rotated":
						write("rotated", "1")
					case "unreadable":
						if err := d.Close(); err != nil {
							t.Fatal(err)
						}
					}
					return response(429, "")
				}),
			}
			run, err := s.Current(ctx, d, q.Instrument, q.Granularity, false)
			if mode == "unchanged" {
				if err != nil || run == nil || calls != 2 {
					t.Fatalf("expected successful retry, got %d calls, %v", calls, err)
				}
			} else if err != ErrDisabled || run != nil || calls != 1 {
				t.Fatalf("expected refusal before retry, got %d calls, %v", calls, err)
			}
		})
	}
}

func TestSharedPredictionCancellation(t *testing.T) {
	for _, mode := range []string{"leader", "waiter", "both", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var s Service
				release := make(chan struct{})
				stopped := make(chan error, 1)
				calls := 0
				start := func() (context.CancelFunc, <-chan error) {
					ctx, cancel := context.WithCancel(t.Context())
					done := make(chan error, 1)
					go func() {
						_, err := s.share(ctx, "pair", func(shared context.Context) (*Run, error) {
							calls++
							select {
							case <-release:
								return &Run{}, nil
							case <-shared.Done():
								stopped <- shared.Err()
								return nil, shared.Err()
							}
						})
						done <- err
					}()
					synctest.Wait()
					return cancel, done
				}
				cancel, first := start()
				other, second := start()
				defer cancel()
				defer other()
				if mode == "deadline" {
					if <-first != context.DeadlineExceeded || <-second != context.DeadlineExceeded {
						t.Fatal("shared operation did not time out")
					}
					return
				}
				if mode == "waiter" {
					cancel, other, first, second = other, cancel, second, first
				}
				cancel()
				if <-first != context.Canceled {
					t.Fatal("caller could not leave")
				}
				if mode == "both" {
					other()
					if <-second != context.Canceled || <-stopped != context.Canceled {
						t.Fatal("last caller could not leave")
					}
				} else {
					close(release)
					if err := <-second; err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
				if calls != 1 || len(s.inflight) != 0 {
					t.Fatal("duplicate or orphaned prediction")
				}
			})
		})
	}
}

func TestSharedPredictionPanicReachesEachWaiter(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	synctest.Test(t, func(t *testing.T) {
		var s Service
		release := make(chan struct{})
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := s.share(t.Context(), "pair", func(context.Context) (*Run, error) {
					<-release
					panic("broken")
				})
				errs <- err
			}()
		}
		synctest.Wait()
		close(release)
		for range 2 {
			if err := <-errs; err != errPanic {
				t.Fatal(err)
			}
		}
		if want := new(Run); len(s.inflight) != 0 {
			t.Fatal("orphaned prediction")
		} else if got, err := s.share(t.Context(), "pair", func(context.Context) (*Run, error) { return want, nil }); got != want || err != nil {
			t.Fatal("no new prediction after the panic", err)
		}
	})
	if out := logs.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, "error=broken") || !strings.Contains(out, "store_test.go") {
		t.Fatal("expected one line with the stack of the panic", out)
	}
}

func TestStoredRunsSurviveReopenAndExpire(t *testing.T) {
	ctx, d, q := t.Context(), testutil.DB(t), sample()
	var path string
	if err := d.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r, err := Predict(ctx, transport(func(*http.Request) (*http.Response, error) { return response(200, answer) }), q)
		if err != nil {
			t.Fatal(err)
		}
		if err := save(ctx, d, r); err != nil || r.ID != int64(i+1) {
			t.Fatal(r, err)
		}
		q.Now = q.Now.Add(time.Minute)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	runs, err := List(ctx, d, q.Instrument, q.Granularity, 20, false, q.Now.Add(3*time.Minute))
	if err != nil || len(runs) != 2 || runs[0].ID != 2 || !runs[0].Valid || runs[1].Valid || runs[1].ID != 1 ||
		runs[1].Model == nil || *runs[1].Model != "jev-test" || runs[1].ExpiresAt != "2026-01-01T16:42:30.000Z" {
		t.Fatal(runs, err)
	}
}
