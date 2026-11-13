package worker_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/worker"
)

func TestReport(t *testing.T) {
	res := worker.Result{Status: worker.StatusPassed, Steps: []worker.Step{{Name: "test", Status: worker.StatusPassed}}}

	tests := []struct {
		name string
		// codes are the responses to successive requests; the last repeats.
		codes    []int
		wantErr  bool
		wantPost int32
	}{
		{"accepted", []int{http.StatusNoContent}, false, 1},
		{"retried after 5xx", []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusNoContent}, false, 3},
		{"4xx is final", []int{http.StatusConflict}, true, 1},
		{"gives up when ctx ends", []int{http.StatusInternalServerError}, true, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(posts.Add(1))
				if got := r.Header.Get("Authorization"); got != "Bearer tok" {
					t.Errorf("Authorization = %q, want Bearer tok", got)
				}
				var got worker.Result
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got.Status != res.Status {
					t.Errorf("body = %+v, %v, want the result", got, err)
				}
				w.WriteHeader(tt.codes[min(n, len(tt.codes))-1])
			}))
			defer srv.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			rep := &worker.Reporter{URL: srv.URL, Token: "tok", Client: srv.Client(), Backoff: time.Millisecond}
			err := rep.Report(ctx, res)
			if (err != nil) != tt.wantErr {
				t.Errorf("Report() error = %v, want error: %t", err, tt.wantErr)
			}
			if tt.wantPost >= 0 && posts.Load() != tt.wantPost {
				t.Errorf("%d posts, want %d", posts.Load(), tt.wantPost)
			}
		})
	}
}
