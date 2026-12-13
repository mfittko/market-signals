package prediction

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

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
