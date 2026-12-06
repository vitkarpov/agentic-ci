package dispatch_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vitkarpov/agentic-ci/internal/dispatch"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

// TestDispatcher runs on MemoryStore. The same tests on Postgres are in
// dispatch_postgres_test.go, behind the integration build tag.
func TestDispatcher(t *testing.T) {
	testDispatcher(t, func(*testing.T) run.Store { return run.NewMemoryStore() })
}

func testDispatcher(t *testing.T, newStore func(t *testing.T) run.Store) {
	t.Run("records what the executor returns", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		// The executor's verdict comes from the commit.
		verdicts := map[string]struct {
			status run.Status
			err    error
			want   run.Status
		}{
			"ok":      {run.StatusSucceeded, nil, run.StatusSucceeded},
			"fail":    {run.StatusFailed, nil, run.StatusFailed},
			"error":   {"", errors.New("boom"), run.StatusFailed},
			"invalid": {run.StatusCancelled, nil, run.StatusFailed},
		}
		ids := make(map[string]string)
		for commit := range verdicts {
			r := newRun()
			r.Commit = commit
			ids[commit] = create(t, s, r).ID
		}

		exec := dispatch.ExecutorFunc(func(_ context.Context, r run.Run) (run.Status, error) {
			v := verdicts[r.Commit]
			return v.status, v.err
		})
		d := newDispatcher(s, exec)
		// All runs are queued before it starts: it must take them one after
		// another, polling only once the queue is empty.
		d.Poll = time.Hour
		start(t, d)

		for commit, v := range verdicts {
			waitStatus(t, s, ids[commit], v.want)
		}
	})

	t.Run("an executor error is retried, a verdict or a permanent error isn't", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		type outcome struct {
			status run.Status
			err    error
		}
		// What the executor does on each attempt of a run, by commit.
		script := map[string][]outcome{
			"flaky":     {{"", errors.New("api down")}, {run.StatusSucceeded, nil}},
			"down":      {{"", errors.New("api down")}, {"", errors.New("api down")}, {"", errors.New("api down")}},
			"invalid":   {{"", dispatch.Permanent(errors.New("invalid job"))}, {run.StatusSucceeded, nil}},
			"tests":     {{run.StatusFailed, nil}, {run.StatusSucceeded, nil}},
			"bad-state": {{run.StatusCancelled, nil}, {run.StatusSucceeded, nil}},
		}
		want := map[string]struct {
			status   run.Status
			class    run.FailureClass
			attempts int // executions
		}{
			"flaky":     {run.StatusSucceeded, "", 2},
			"down":      {run.StatusFailed, run.ClassInfraError, 3},
			"invalid":   {run.StatusFailed, run.ClassInfraError, 1},
			"tests":     {run.StatusFailed, run.ClassTestFailed, 1},
			"bad-state": {run.StatusFailed, run.ClassInfraError, 1},
		}
		ids := make(map[string]string)
		for commit := range script {
			r := newRun()
			r.Commit = commit
			ids[commit] = create(t, s, r).ID
		}

		var mu sync.Mutex
		seen := make(map[string][]int)
		exec := dispatch.ExecutorFunc(func(_ context.Context, r run.Run) (run.Status, error) {
			mu.Lock()
			defer mu.Unlock()
			n := len(seen[r.Commit])
			seen[r.Commit] = append(seen[r.Commit], r.Attempt)
			o := script[r.Commit][n]
			return o.status, o.err
		})
		d := newDispatcher(s, exec)
		d.Retry = run.RetryPolicy{MaxAttempts: 3}
		start(t, d)

		for commit, w := range want {
			waitStatus(t, s, ids[commit], w.status)
		}
		mu.Lock()
		defer mu.Unlock()
		for commit, w := range want {
			got, err := s.GetByID(t.Context(), ids[commit])
			if err != nil {
				t.Fatal(err)
			}
			if got.Class != w.class || len(seen[commit]) != w.attempts {
				t.Errorf("%s: class %q after %d executions, want %q after %d", commit, got.Class, len(seen[commit]), w.class, w.attempts)
			}
			// Each execution is of the next attempt: a Job of its own.
			for i, a := range seen[commit] {
				if a != i {
					t.Errorf("%s: execution %d was of attempt %d", commit, i, a)
				}
			}
		}
	})

	t.Run("several dispatchers execute each run once", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		const runs, dispatchers = 30, 4
		var mu sync.Mutex
		executed := make(map[string]int)
		exec := dispatch.ExecutorFunc(func(_ context.Context, r run.Run) (run.Status, error) {
			mu.Lock()
			executed[r.ID]++
			mu.Unlock()
			return run.StatusSucceeded, nil
		})
		for range dispatchers {
			start(t, newDispatcher(s, exec))
		}

		// Queued while the dispatchers are already polling, like webhooks
		// arriving at a running service.
		var ids []string
		for range runs {
			ids = append(ids, create(t, s, newRun()).ID)
		}
		for _, id := range ids {
			waitStatus(t, s, id, run.StatusSucceeded)
		}

		mu.Lock()
		defer mu.Unlock()
		for _, id := range ids {
			if executed[id] != 1 {
				t.Errorf("run %s executed %d times, want once", id, executed[id])
			}
		}
	})

	t.Run("stop waits for the run being executed", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := create(t, s, newRun())

		started, release := make(chan struct{}), make(chan struct{})
		exec := dispatch.ExecutorFunc(func(ctx context.Context, _ run.Run) (run.Status, error) {
			close(started)
			select {
			case <-release:
				return run.StatusSucceeded, nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		})
		stop := start(t, newDispatcher(s, exec))
		<-started

		stopped := make(chan struct{})
		go func() {
			stop()
			close(stopped)
		}()
		select {
		case <-stopped:
			t.Fatal("Run returned while a run was being executed")
		case <-time.After(100 * time.Millisecond):
		}

		close(release)
		<-stopped
		waitStatus(t, s, r.ID, run.StatusSucceeded)
	})

	t.Run("stop when idle", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		d := newDispatcher(s, dispatch.Stub{})
		d.Poll = time.Hour // must not wait it out

		stop := start(t, d)
		done := make(chan struct{})
		go func() {
			stop()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Run didn't return after ctx was cancelled")
		}
	})

	t.Run("expired lease leaves the run running", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := create(t, s, newRun())

		executed := make(chan struct{})
		d := newDispatcher(s, dispatch.ExecutorFunc(func(ctx context.Context, _ run.Run) (run.Status, error) {
			defer close(executed)
			if _, ok := ctx.Deadline(); !ok {
				t.Error("Execute ctx has no deadline, want the lease's")
			}
			<-ctx.Done()
			return run.StatusSucceeded, nil // too late: ignored
		}))
		d.Lease = 50 * time.Millisecond
		stop := start(t, d)

		<-executed
		stop() // the result, if any, is recorded before Run returns
		waitStatus(t, s, r.ID, run.StatusRunning)
	})

	t.Run("started run is left running", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		a, b := create(t, s, newRun()), create(t, s, newRun())

		// A Job executor: starts the run and returns, the result comes
		// later from elsewhere. The dispatcher must not wait for it, nor
		// finish the run: it goes on to the next one.
		started := make(chan string, 2)
		d := newDispatcher(s, dispatch.ExecutorFunc(func(_ context.Context, r run.Run) (run.Status, error) {
			started <- r.ID
			return run.StatusRunning, nil
		}))
		d.Poll = time.Hour
		stop := start(t, d)

		<-started
		<-started
		stop()
		waitStatus(t, s, a.ID, run.StatusRunning)
		waitStatus(t, s, b.ID, run.StatusRunning)
	})

	t.Run("run cancelled while executing stays cancelled", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := create(t, s, newRun())

		// The user cancels while the checks run; the worker then reports
		// success, which must not overwrite the cancel.
		d := newDispatcher(s, dispatch.ExecutorFunc(func(ctx context.Context, r run.Run) (run.Status, error) {
			if err := s.Transition(ctx, r.ID, run.StatusRunning, run.StatusCancelled); err != nil {
				t.Errorf("Transition(running -> cancelled) error = %v", err)
			}
			return run.StatusSucceeded, nil
		}))
		stop := start(t, d)

		waitStatus(t, s, r.ID, run.StatusCancelled)
		stop()
		waitStatus(t, s, r.ID, run.StatusCancelled)
	})
}

func TestStub(t *testing.T) {
	t.Parallel()

	got, err := dispatch.Stub{Delay: time.Millisecond}.Execute(t.Context(), newRun())
	if err != nil || got != run.StatusSucceeded {
		t.Errorf("Execute() = %q, %v, want %q, nil", got, err, run.StatusSucceeded)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = dispatch.Stub{Delay: time.Hour}.Execute(ctx, newRun())
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Execute() with cancelled ctx: error = %v, want %v", err, context.Canceled)
	}
}

func newDispatcher(s run.Store, exec dispatch.Executor) *dispatch.Dispatcher {
	return &dispatch.Dispatcher{
		Store:    s,
		Executor: exec,
		Logger:   slog.New(slog.DiscardHandler),
		Lease:    time.Minute,
		Poll:     10 * time.Millisecond,
	}
}

// start runs d in the background until the returned stop is called, which
// waits for Run to return. stop is also called when t ends.
func start(t *testing.T, d *dispatch.Dispatcher) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		d.Run(ctx)
		close(done)
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

// waitStatus waits until the run has status want, or fails t after a while.
func waitStatus(t *testing.T, s run.Store, id string, want run.Status) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := s.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", id, err)
		}
		if got.Status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is %s, want %s", id, got.Status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func create(t *testing.T, s run.Store, r run.Run) run.Run {
	t.Helper()
	created, err := s.Create(t.Context(), r)
	if err != nil {
		t.Fatalf("Create(%+v) error = %v", r, err)
	}
	return created
}

func newRun() run.Run {
	return run.Run{
		ID:        uuid.Must(uuid.NewV7()).String(),
		Repo:      "acme/app",
		Commit:    "abc",
		Status:    run.StatusQueued,
		CreatedAt: time.Now().Add(-time.Minute),
		Checks:    []run.Check{{Name: "test", Status: run.StatusQueued}},
	}
}
