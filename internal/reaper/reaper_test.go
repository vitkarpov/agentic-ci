package reaper_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vitkarpov/agentic-ci/internal/dispatch"
	"github.com/vitkarpov/agentic-ci/internal/reaper"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// A worker that hangs: the executor never returns until its lease is over,
// and nothing else will ever finish the run. The reaper times it out, with
// a reason that says so.
func TestHungWorkerTimesOut(t *testing.T) {
	s := run.NewMemoryStore()
	r := create(t, s)

	hang := dispatch.ExecutorFunc(func(ctx context.Context, _ run.Run) (run.Status, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	d := &dispatch.Dispatcher{Store: s, Executor: hang, Logger: discard, Lease: 50 * time.Millisecond, Poll: 5 * time.Millisecond}
	rp := &reaper.Reaper{Store: s, Logger: discard, Interval: 5 * time.Millisecond}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 2)
	go func() { d.Run(ctx); done <- struct{}{} }()
	go func() { rp.Run(ctx); done <- struct{}{} }()
	t.Cleanup(func() {
		cancel()
		<-done
		<-done
	})

	got := waitFor(t, s, r.ID, func(r run.Run) bool { return r.Status.Terminal() })
	if got.Status != run.StatusTimedOut || got.Reason != run.ReasonLeaseExpired {
		t.Errorf("run = %s, reason %q, want timed_out, %q", got.Status, got.Reason, run.ReasonLeaseExpired)
	}
}

// The first worker hangs, its lease expires, the run goes back to the queue
// and the second attempt finishes it: the retry is a whole other attempt, run
// by the same dispatcher.
func TestHungWorkerIsRetried(t *testing.T) {
	s := run.NewMemoryStore()
	r := create(t, s)

	var attempts []int
	exec := dispatch.ExecutorFunc(func(ctx context.Context, r run.Run) (run.Status, error) {
		attempts = append(attempts, r.Attempt)
		if r.Attempt == 0 {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return run.StatusSucceeded, nil
	})
	policy := run.RetryPolicy{MaxAttempts: 2}
	d := &dispatch.Dispatcher{Store: s, Executor: exec, Logger: discard, Lease: 50 * time.Millisecond, Poll: 5 * time.Millisecond, Retry: policy}
	rp := &reaper.Reaper{Store: s, Logger: discard, Interval: 5 * time.Millisecond, Retry: policy}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 2)
	go func() { d.Run(ctx); done <- struct{}{} }()
	go func() { rp.Run(ctx); done <- struct{}{} }()

	got := waitFor(t, s, r.ID, func(r run.Run) bool { return r.Status.Terminal() })
	cancel()
	<-done
	<-done

	if got.Status != run.StatusSucceeded || got.Attempt != 1 || got.Class != "" || got.Reason != "" {
		t.Errorf("run = %s on attempt %d, class %q, reason %q, want succeeded on attempt 1, nothing left of the first", got.Status, got.Attempt, got.Class, got.Reason)
	}
	if len(attempts) != 2 || attempts[0] != 0 || attempts[1] != 1 {
		t.Errorf("executed attempts %v, want [0 1]", attempts)
	}
}

// A run whose lease is still good is left to its worker, however many times
// the reaper looks.
func TestSweepLeavesLiveRuns(t *testing.T) {
	s := run.NewMemoryStore()
	r := create(t, s)
	if _, ok, err := s.Claim(t.Context(), time.Hour); err != nil || !ok {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	rp := &reaper.Reaper{Store: s, Logger: discard, Interval: time.Hour}

	for range 3 {
		rp.Sweep(t.Context())
	}
	if got, _ := s.GetByID(t.Context(), r.ID); got.Status != run.StatusRunning {
		t.Errorf("status = %s, want running", got.Status)
	}
}

// Run sweeps at once, not after the first Interval: a control plane that
// starts up finds expired runs right away.
func TestRunSweepsAtStart(t *testing.T) {
	s := run.NewMemoryStore()
	r := create(t, s)
	if _, ok, err := s.Claim(t.Context(), time.Millisecond); err != nil || !ok {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	time.Sleep(10 * time.Millisecond)

	rp := &reaper.Reaper{Store: s, Logger: discard, Interval: time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { rp.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, s, r.ID, func(r run.Run) bool { return r.Status == run.StatusTimedOut })
}

func create(t *testing.T, s run.Store) run.Run {
	t.Helper()
	r, err := s.Create(t.Context(), run.Run{
		ID:        uuid.Must(uuid.NewV7()).String(),
		Repo:      "acme/app",
		Commit:    "abc",
		Status:    run.StatusQueued,
		CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return r
}

// waitFor polls the run until ok(run) or a few seconds pass, and returns it.
func waitFor(t *testing.T, s run.Store, id string, ok func(run.Run) bool) run.Run {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, err := s.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", id, err)
		}
		if ok(r) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s is still %s after 5s", id, r.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
