package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestRequestCountsCoverConcurrentAndFailedRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/counted-failure" {
			http.Error(w, "down", 500)
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var out any
	before := RequestCounts()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			var out any
			_ = NewEngine(srv.URL).Get(context.Background(), "/counted", nil, &out)
			RequestCounts()
		})
	}
	wg.Wait()
	if err := NewEngine(srv.URL).Get(context.Background(), "/counted-failure", nil, &out); err == nil {
		t.Error("a failing engine must surface the error")
	}
	if err := NewEngine("").Get(context.Background(), "/counted-unset", nil, &out); err == nil { // sends nothing
		t.Error("an unconfigured engine must be an error")
	}
	after := RequestCounts()
	for path, want := range map[string]int{"/counted": 20, "/counted-failure": 1, "/counted-unset": 0} {
		if n := after["GET "+path] - before["GET "+path]; n != want {
			t.Errorf("%s: counted %d, want %d", path, n, want)
		}
	}
}
