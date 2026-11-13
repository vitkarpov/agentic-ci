// Package dispatch hands queued runs to an executor: it claims a run from the
// store, executes it and records the result.
package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Executor executes the checks of a claimed run.
type Executor interface {
	// Execute runs r and returns StatusSucceeded or StatusFailed. ctx ends
	// when the run's lease does: past it, the run may already be another
	// worker's. An error means the run couldn't be executed; the run is
	// marked failed, unless ctx ended, see Dispatcher.
	//
	// StatusRunning means the run was started and will be finished by
	// someone else, e.g. a Kubernetes Job reporting its result: the
	// dispatcher leaves the run as it is and moves on.
	Execute(ctx context.Context, r run.Run) (run.Status, error)
}

// ExecutorFunc adapts a function to Executor.
type ExecutorFunc func(ctx context.Context, r run.Run) (run.Status, error)

// Execute calls f(ctx, r).
func (f ExecutorFunc) Execute(ctx context.Context, r run.Run) (run.Status, error) {
	return f(ctx, r)
}

// Dispatcher claims queued runs one at a time and executes them. Several
// dispatchers, in one process or many, may share a store: Store.Claim never
// hands a run to two of them.
type Dispatcher struct {
	Store    run.Store
	Executor Executor
	Logger   *slog.Logger
	// Lease is how long a claimed run is held, see Store.Claim. Execution
	// must finish within it.
	Lease time.Duration
	// Poll is how long to wait before the next claim when the queue is
	// empty or the store fails.
	Poll time.Duration
}

// Run claims and executes runs until ctx ends, then returns. A run being
// executed when ctx ends is finished first, within its lease: abandoned, it
// would stay running until a reaper requeued it.
func (d *Dispatcher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if !d.next(ctx) {
			select {
			case <-ctx.Done():
			case <-time.After(d.Poll):
			}
		}
	}
}

// next claims and executes one run. It reports whether it claimed one: if
// so, there may be more, so the caller tries again without waiting.
func (d *Dispatcher) next(ctx context.Context) bool {
	// The deadline is counted on our clock from before the claim, so it's
	// never later than the lease the store counted from its own clock,
	// whatever the skew between them.
	deadline := time.Now().Add(d.Lease)
	l, ok, err := d.Store.Claim(ctx, d.Lease)
	if err != nil {
		if ctx.Err() == nil {
			d.Logger.Error("claim run", "error", err)
		}
		return false
	}
	if !ok {
		return false
	}

	// Not cancelled with ctx: shutdown waits for the run, see Run. Its
	// lease still bounds it.
	runCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	d.execute(runCtx, l.Run)
	return true
}

// execute runs r and moves it from running to the status it ended with.
func (d *Dispatcher) execute(ctx context.Context, r run.Run) {
	log := d.Logger.With("run_id", r.ID)
	log.Info("run claimed", "repo", r.Repo, "commit", r.Commit)
	start := time.Now()

	status, err := d.Executor.Execute(ctx, r)
	switch {
	case err == nil && status == run.StatusRunning:
		log.Info("run started", "duration", time.Since(start).Round(time.Millisecond).String())
		return
	case ctx.Err() != nil:
		// The lease is over: the run is no longer surely ours to finish.
		// Left running, it's the reaper's to requeue or time out.
		log.Warn("run lease expired", "error", ctx.Err())
		return
	case err != nil:
		log.Error("execute run", "error", err)
		status = run.StatusFailed
	case status != run.StatusSucceeded && status != run.StatusFailed:
		log.Error("executor returned an invalid status", "status", status)
		status = run.StatusFailed
	}

	err = d.Store.Transition(ctx, r.ID, run.StatusRunning, status)
	switch {
	case errors.Is(err, run.ErrStatusConflict):
		// Someone else moved it first, e.g. it was cancelled meanwhile.
		// Theirs is the final word.
		log.Info("run changed while executing", "error", err)
	case err != nil:
		log.Error("finish run", "status", status, "error", err)
	default:
		log.Info("run finished", "status", status, "duration", time.Since(start).Round(time.Millisecond).String())
	}
}

// Stub pretends to execute a run: waits for Delay, then reports success.
// It stands in until runs are executed as Kubernetes Jobs (week 3).
type Stub struct {
	Delay time.Duration
}

// Execute waits for s.Delay and returns StatusSucceeded, or ctx.Err() if ctx
// ends first.
func (s Stub) Execute(ctx context.Context, _ run.Run) (run.Status, error) {
	select {
	case <-time.After(s.Delay):
		return run.StatusSucceeded, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
