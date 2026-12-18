package api_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/runtoken"
)

// stopper records the runs whose Jobs the server asked to stop.
type stopper struct {
	mu      sync.Mutex
	stopped []run.Run
	err     error
}

func (s *stopper) Stop(_ context.Context, r run.Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = append(s.stopped, r)
	return s.err
}

func (s *stopper) ids() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.stopped))
	for i, r := range s.stopped {
		out[i] = r.ID
	}
	return out
}

func serverWithJobs(store run.Store, jobs api.JobStopper) http.Handler {
	return api.NewServer(store, slog.New(slog.DiscardHandler), testSecret, testRunTokenKey, jobs).Routes()
}

func postCancel(srv http.Handler, id string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/runs/"+id+"/cancel", nil))
	return rec
}

func TestCancelRun(t *testing.T) {
	t.Run("a queued run", func(t *testing.T) {
		store, jobs := run.NewMemoryStore(), &stopper{}
		r := newRun(t, store)

		rec := postCancel(serverWithJobs(store, jobs), r.ID)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
		}
		if got := decodeRun(t, rec); got.ID != r.ID || got.Status != run.StatusCancelled || got.Reason != run.ReasonCancelled {
			t.Errorf("body = %+v, want the cancelled run", got)
		}
		if got, _ := store.GetByID(t.Context(), r.ID); got.Status != run.StatusCancelled {
			t.Errorf("run status = %s, want cancelled", got.Status)
		}
		// Nobody will claim it now.
		if _, ok, err := store.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Errorf("Claim() = %t, %v, want no run", ok, err)
		}
	})

	t.Run("a running run, and its Jobs", func(t *testing.T) {
		store, jobs := run.NewMemoryStore(), &stopper{}
		r := runningRun(t, store)
		srv := serverWithJobs(store, jobs)

		if rec := postCancel(srv, r.ID); rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
		}
		if got := jobs.ids(); !slices.Equal(got, []string{r.ID}) {
			t.Fatalf("jobs stopped for %v, want %s", got, r.ID)
		}
		if got, _ := store.GetByID(t.Context(), r.ID); got.Status != run.StatusCancelled {
			t.Errorf("run status = %s, want cancelled", got.Status)
		}
		// The worker, on its way down, reports what it has: too late.
		rec := postResult(t, store, r.ID, runtoken.New(testRunTokenKey, r.ID, 0), `{"status":"passed","steps":[]}`)
		if rec.Code != http.StatusConflict {
			t.Errorf("report after cancel: status = %d, want 409", rec.Code)
		}
		if got, _ := store.GetByID(t.Context(), r.ID); got.Status != run.StatusCancelled || got.Result != nil {
			t.Errorf("after the late report: run = %+v, want cancelled, no result", got)
		}
	})

	t.Run("again: same answer, and the Jobs are stopped again", func(t *testing.T) {
		store := run.NewMemoryStore()
		// The first delete fails, e.g. the cluster API is down.
		jobs := &stopper{err: errors.New("connection refused")}
		r := runningRun(t, store)
		srv := serverWithJobs(store, jobs)

		// Cancelled all the same: the run's state doesn't depend on the cluster.
		if rec := postCancel(srv, r.ID); rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
		}
		rec := postCancel(srv, r.ID)
		if rec.Code != http.StatusOK {
			t.Fatalf("second cancel: status = %d, want 200; body: %s", rec.Code, rec.Body)
		}
		if got := decodeRun(t, rec); got.Status != run.StatusCancelled || got.Reason != run.ReasonCancelled {
			t.Errorf("second cancel: body = %+v, want the cancelled run", got)
		}
		if got := jobs.ids(); !slices.Equal(got, []string{r.ID, r.ID}) {
			t.Errorf("jobs stopped for %v, want %s twice", got, r.ID)
		}
	})

	t.Run("a run that ended", func(t *testing.T) {
		store, jobs := run.NewMemoryStore(), &stopper{}
		r := runningRun(t, store)
		if err := store.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded}); err != nil {
			t.Fatal(err)
		}

		rec := postCancel(serverWithJobs(store, jobs), r.ID)
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409; body: %s", rec.Code, rec.Body)
		}
		assertErrorBody(t, rec)
		if got, _ := store.GetByID(t.Context(), r.ID); got.Status != run.StatusSucceeded {
			t.Errorf("run status = %s, want succeeded", got.Status)
		}
		// Its Job finished on its own and keeps its logs until the TTL.
		if got := jobs.ids(); len(got) != 0 {
			t.Errorf("jobs stopped for %v, want none", got)
		}
	})

	t.Run("no such run", func(t *testing.T) {
		srv := serverWithJobs(run.NewMemoryStore(), &stopper{})
		for _, id := range []string{uuid.NewString(), "not-a-uuid"} {
			rec := postCancel(srv, id)
			if rec.Code != http.StatusNotFound {
				t.Errorf("cancel %s: status = %d, want 404", id, rec.Code)
			}
			assertErrorBody(t, rec)
		}
	})

	t.Run("without jobs to stop", func(t *testing.T) {
		store := run.NewMemoryStore()
		r := runningRun(t, store)
		if rec := postCancel(newTestServer(t, store), r.ID); rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
		}
	})
}

// TestCancelRacesResult is the race of the day end to end: the cancel and the
// worker's report arrive together. Exactly one is accepted, the other gets
// 409, and the run is what the accepted one says, whole: a cancelled run
// keeps nothing of the report, a reported run isn't cancelled and its Job is
// left alone.
func TestCancelRacesResult(t *testing.T) {
	for round := range 50 {
		store, jobs := run.NewMemoryStore(), &stopper{}
		r := runningRun(t, store)
		srv := serverWithJobs(store, jobs)

		var cancel, result *httptest.ResponseRecorder
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			cancel = postCancel(srv, r.ID)
		})
		wg.Go(func() {
			<-start
			url := fmt.Sprintf("/runs/%s/result?attempt=0", r.ID)
			req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(failedResult))
			req.Header.Set("Authorization", "Bearer "+runtoken.New(testRunTokenKey, r.ID, 0))
			result = httptest.NewRecorder()
			srv.ServeHTTP(result, req)
		})
		close(start)
		wg.Wait()

		got, err := store.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case cancel.Code == http.StatusOK && result.Code == http.StatusConflict:
			if got.Status != run.StatusCancelled || got.Result != nil || len(got.Checks) != 0 {
				t.Fatalf("round %d: cancel won, run = %+v, want cancelled with nothing of the report", round, got)
			}
			if s := jobs.ids(); !slices.Equal(s, []string{r.ID}) {
				t.Fatalf("round %d: cancel won, jobs stopped for %v, want %s", round, s, r.ID)
			}
		case cancel.Code == http.StatusConflict && result.Code == http.StatusNoContent:
			if got.Status != run.StatusFailed || got.Result == nil || len(got.Checks) != 4 || got.Reason != "" {
				t.Fatalf("round %d: report won, run = %+v, want failed with the report", round, got)
			}
			if s := jobs.ids(); len(s) != 0 {
				t.Fatalf("round %d: report won, jobs stopped for %v, want none", round, s)
			}
		default:
			t.Fatalf("round %d: cancel = %d, result = %d, want one accepted and one 409", round, cancel.Code, result.Code)
		}
	}
}

// prEventOf is prEvent for pull request number of the repo.
func prEventOf(number int, repo, sha string) string {
	return fmt.Sprintf(`{"action":"synchronize","number":%d,"pull_request":{"head":{"sha":%q}},"repository":{"clone_url":%q}}`,
		number, sha, cloneURLOf(repo))
}

func TestGitHubHookSupersedes(t *testing.T) {
	store, jobs := run.NewMemoryStore(), &stopper{}
	srv := serverWithJobs(store, jobs)
	// push sends a push to a PR and returns the run queued for it.
	push := func(delivery string, number int, repo, sha string) run.Run {
		t.Helper()
		rec := postHook(t, srv, delivery, prEventOf(number, repo, sha))
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("delivery %s: status = %d; body: %s", delivery, rec.Code, rec.Body)
		}
		return decodeRun(t, rec)
	}
	status := func(r run.Run) run.Status {
		t.Helper()
		got, err := store.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Status
	}

	first := push("d1", 7, "acme/app", "aaa")
	if first.PR != 7 {
		t.Fatalf("run = %+v, want PR 7", first)
	}
	// The first is already running when the second push comes.
	if l, ok, err := store.Claim(t.Context(), time.Minute); err != nil || !ok || l.Run.ID != first.ID {
		t.Fatalf("Claim() = %+v, %t, %v", l.Run, ok, err)
	}
	otherPR := push("d2", 8, "acme/app", "bbb")
	otherRepo := push("d3", 7, "acme/lib", "ccc")
	second := push("d4", 7, "acme/app", "ddd")

	if got := status(first); got != run.StatusCancelled {
		t.Fatalf("first run is %s, want cancelled by the second push", got)
	}
	if got, _ := store.GetByID(t.Context(), first.ID); got.Reason != run.SupersededBy(second.ID) {
		t.Errorf("first run reason = %q, want %q", got.Reason, run.SupersededBy(second.ID))
	}
	if got := jobs.ids(); !slices.Equal(got, []string{first.ID}) {
		t.Errorf("jobs stopped for %v, want %s", got, first.ID)
	}
	for _, r := range []run.Run{otherPR, otherRepo, second} {
		if got := status(r); got != run.StatusQueued {
			t.Errorf("run %s of %s#%d is %s, want queued", r.ID, r.Repo, r.PR, got)
		}
	}

	// A third push while the second is still queued: it never starts.
	third := push("d5", 7, "acme/app", "eee")
	if got := status(second); got != run.StatusCancelled {
		t.Errorf("second run is %s, want cancelled", got)
	}
	// The first push redelivered, late: it answers with its run and takes
	// nothing newer down with it.
	if again := push("d1", 7, "acme/app", "aaa"); again.ID != first.ID {
		t.Errorf("redelivery answered with run %s, want %s", again.ID, first.ID)
	}
	if got := status(third); got != run.StatusQueued {
		t.Errorf("third run is %s after a redelivery of the first, want queued", got)
	}

	// Without a PR number nothing is superseded: there's no telling which
	// runs are of the same pull request.
	a := decodeRun(t, postHook(t, srv, "d6", prEvent("opened", "acme/tool", "fff")))
	decodeRun(t, postHook(t, srv, "d7", prEvent("synchronize", "acme/tool", "ggg")))
	if got := status(a); got != run.StatusQueued {
		t.Errorf("run without a PR is %s, want queued", got)
	}
}
