package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/runtoken"
)

const failedResult = `{
  "repo": "https://github.com/google/uuid", "commit": "0f11ee6918f41a04c201eceeadf612a377bc7fbc",
  "status": "failed", "started_at": "2026-11-13T10:00:00Z", "duration_ms": 1200,
  "steps": [
    {"name": "checkout", "status": "passed", "exit_code": 0},
    {"name": "build", "status": "passed", "exit_code": 0},
    {"name": "lint", "status": "error", "exit_code": -1},
    {"name": "test", "status": "failed", "exit_code": 1, "output": "--- FAIL: TestX"}
  ]
}`

func TestRunResult(t *testing.T) {
	t.Run("records the outcome", func(t *testing.T) {
		store := run.NewMemoryStore()
		r := runningRun(t, store)

		rec := postResult(t, store, r.ID, runtoken.New(testRunTokenKey, r.ID, 0), failedResult)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204; body: %s", rec.Code, rec.Body)
		}

		got, err := store.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != run.StatusFailed {
			t.Errorf("run status = %s, want failed", got.Status)
		}
		want := []run.Check{
			{Name: "checkout", Status: run.StatusSucceeded},
			{Name: "build", Status: run.StatusSucceeded},
			{Name: "lint", Status: run.StatusFailed},
			{Name: "test", Status: run.StatusFailed},
		}
		if len(got.Checks) != len(want) {
			t.Fatalf("checks = %+v, want %+v", got.Checks, want)
		}
		for i := range want {
			if got.Checks[i] != want[i] {
				t.Errorf("check %d = %+v, want %+v", i, got.Checks[i], want[i])
			}
		}
		if !strings.Contains(string(got.Result), "--- FAIL: TestX") {
			t.Errorf("result = %s, want the worker's report", got.Result)
		}

		// Delivered twice, e.g. a retry after a lost response: the second
		// changes nothing.
		rec = postResult(t, store, r.ID, runtoken.New(testRunTokenKey, r.ID, 0), `{"status":"passed","steps":[]}`)
		if rec.Code != http.StatusConflict {
			t.Errorf("second report: status = %d, want 409", rec.Code)
		}
		if again, _ := store.GetByID(t.Context(), r.ID); again.Status != run.StatusFailed {
			t.Errorf("after second report: run status = %s, want failed", again.Status)
		}
	})

	t.Run("statuses", func(t *testing.T) {
		for worker, want := range map[string]run.Status{
			"passed":    run.StatusSucceeded,
			"failed":    run.StatusFailed,
			"error":     run.StatusFailed,
			"timed_out": run.StatusTimedOut,
		} {
			store := run.NewMemoryStore()
			r := runningRun(t, store)
			body := `{"status":"` + worker + `","steps":[{"name":"checkout","status":"skipped"}]}`
			if rec := postResult(t, store, r.ID, runtoken.New(testRunTokenKey, r.ID, 0), body); rec.Code != http.StatusNoContent {
				t.Fatalf("%s: status = %d, want 204; body: %s", worker, rec.Code, rec.Body)
			}
			got, _ := store.GetByID(t.Context(), r.ID)
			if got.Status != want {
				t.Errorf("%s: run status = %s, want %s", worker, got.Status, want)
			}
			if got.Checks[0].Status != run.StatusCancelled {
				t.Errorf("%s: skipped step is %s, want cancelled", worker, got.Checks[0].Status)
			}
		}
	})

	t.Run("rejected", func(t *testing.T) {
		store := run.NewMemoryStore()
		r := runningRun(t, store)
		other := uuid.Must(uuid.NewV7()).String()
		token := runtoken.New(testRunTokenKey, r.ID, 0)

		for _, tt := range []struct {
			name  string
			id    string
			token string
			body  string
			want  int
		}{
			{"no token", r.ID, "", failedResult, http.StatusUnauthorized},
			{"another run's token", r.ID, runtoken.New(testRunTokenKey, other, 0), failedResult, http.StatusUnauthorized},
			{"token under another key", r.ID, runtoken.New([]byte("other-key-0123456"), r.ID, 0), failedResult, http.StatusUnauthorized},
			{"not json", r.ID, token, "passed", http.StatusBadRequest},
			{"unknown status", r.ID, token, `{"status":"great","steps":[]}`, http.StatusBadRequest},
			{"unknown step status", r.ID, token, `{"status":"passed","steps":[{"name":"x","status":"meh"}]}`, http.StatusBadRequest},
			{"duplicate step", r.ID, token, `{"status":"passed","steps":[{"name":"x","status":"passed"},{"name":"x","status":"passed"}]}`, http.StatusBadRequest},
			{"no such run", other, runtoken.New(testRunTokenKey, other, 0), failedResult, http.StatusNotFound},
		} {
			rec := postResult(t, store, tt.id, tt.token, tt.body)
			if rec.Code != tt.want {
				t.Errorf("%s: status = %d, want %d; body: %s", tt.name, rec.Code, tt.want, rec.Body)
			}
		}
		if got, _ := store.GetByID(t.Context(), r.ID); got.Status != run.StatusRunning {
			t.Errorf("run status = %s, want running: no rejected report may change it", got.Status)
		}
	})

	t.Run("a worker of a past attempt can't report", func(t *testing.T) {
		store := run.NewMemoryStore()
		r := runningRun(t, store)
		// Its lease expires, the run is queued again and claimed: attempt 1.
		if _, err := store.Fail(t.Context(), r.ID, run.Failure{Class: run.ClassInfraError, Status: run.StatusFailed},
			run.RetryPolicy{MaxAttempts: 2}); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := store.Claim(t.Context(), time.Minute); err != nil || !ok {
			t.Fatalf("Claim() = %t, %v", ok, err)
		}
		old, current := runtoken.New(testRunTokenKey, r.ID, 0), runtoken.New(testRunTokenKey, r.ID, 1)

		if rec := postAttemptResult(t, store, r.ID, 0, old, `{"status":"passed","steps":[]}`); rec.Code != http.StatusConflict {
			t.Errorf("report of attempt 0: status = %d, want 409", rec.Code)
		}
		// The old token with the new attempt's number is no token at all.
		if rec := postAttemptResult(t, store, r.ID, 1, old, `{"status":"passed","steps":[]}`); rec.Code != http.StatusUnauthorized {
			t.Errorf("old token, attempt 1: status = %d, want 401", rec.Code)
		}
		if got, _ := store.GetByID(t.Context(), r.ID); got.Status != run.StatusRunning {
			t.Fatalf("run status = %s, want running: no stale report may change it", got.Status)
		}
		if rec := postAttemptResult(t, store, r.ID, 1, current, `{"status":"passed","steps":[]}`); rec.Code != http.StatusNoContent {
			t.Errorf("report of attempt 1: status = %d, want 204; body: %s", rec.Code, rec.Body)
		}
	})

	t.Run("no attempt in the URL", func(t *testing.T) {
		store := run.NewMemoryStore()
		r := runningRun(t, store)
		req := httptest.NewRequest(http.MethodPost, "/runs/"+r.ID+"/result", strings.NewReader(failedResult))
		req.Header.Set("Authorization", "Bearer "+runtoken.New(testRunTokenKey, r.ID, 0))
		rec := httptest.NewRecorder()
		newTestServer(t, store).ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("the failure class follows the worker's status", func(t *testing.T) {
		for status, want := range map[string]run.FailureClass{
			"passed": "", "failed": run.ClassTestFailed, "timed_out": run.ClassTimeout, "error": run.ClassInfraError,
		} {
			store := run.NewMemoryStore()
			r := runningRun(t, store)
			body := `{"status":"` + status + `","steps":[]}`
			if rec := postResult(t, store, r.ID, runtoken.New(testRunTokenKey, r.ID, 0), body); rec.Code != http.StatusNoContent {
				t.Fatalf("%s: status = %d, want 204", status, rec.Code)
			}
			if got, _ := store.GetByID(t.Context(), r.ID); got.Class != want {
				t.Errorf("%s: class = %q, want %q", status, got.Class, want)
			}
		}
	})

	t.Run("queued run", func(t *testing.T) {
		store := run.NewMemoryStore()
		r := newRun(t, store)
		rec := postResult(t, store, r.ID, runtoken.New(testRunTokenKey, r.ID, 0), failedResult)
		if rec.Code != http.StatusConflict {
			t.Errorf("status = %d, want 409", rec.Code)
		}
	})
}

func postResult(t *testing.T, store run.Store, id, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	return postAttemptResult(t, store, id, 0, token, body)
}

// postAttemptResult posts a report the way a worker of attempt does.
func postAttemptResult(t *testing.T, store run.Store, id string, attempt int, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	url := fmt.Sprintf("/runs/%s/result?attempt=%d", id, attempt)
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	newTestServer(t, store).ServeHTTP(rec, req)
	return rec
}

func newRun(t *testing.T, store run.Store) run.Run {
	t.Helper()
	r, err := store.Create(t.Context(), run.Run{
		ID:        uuid.Must(uuid.NewV7()).String(),
		Repo:      "https://github.com/google/uuid",
		Commit:    "0f11ee6918f41a04c201eceeadf612a377bc7fbc",
		Status:    run.StatusQueued,
		CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// runningRun stores a run and claims it, as the dispatcher does before the
// Job starts.
func runningRun(t *testing.T, store run.Store) run.Run {
	t.Helper()
	r := newRun(t, store)
	if _, ok, err := store.Claim(t.Context(), time.Minute); !ok || err != nil {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	return r
}
