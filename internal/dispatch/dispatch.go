// Package dispatch hands queued runs to an executor: it claims a run from the
// store, executes it and records the result.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Executor executes the checks of a claimed run.
type Executor interface {
	// Execute runs r and returns StatusSucceeded or StatusFailed. ctx ends
	// when the run's lease does: past it, the run may already be another
	// worker's. An error means the run couldn't be executed; the run is
	// marked failed, unless ctx ended, see Dispatcher. The error is taken for
	// an infrastructure failure, which is retried, unless it's Permanent.
	//
	// StatusRunning means the run was started and will be finished by
	// someone else, e.g. a Kubernetes Job reporting its result: the
	// dispatcher leaves the run as it is and moves on.
	Execute(ctx context.Context, r run.Run) (run.Status, error)
}

// Permanent marks err as one that another attempt can't fix, e.g. a Job the
// cluster rejects as invalid: the run fails without a retry.
func Permanent(err error) error {
	return permanentError{err}
}

// IsPermanent reports whether err, or an error it wraps, was marked by
// Permanent.
func IsPermanent(err error) bool {
	var perm permanentError
	return errors.As(err, &perm)
}

type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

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
	// Retry says whether a run whose executor failed is queued again, see
	// Store.Fail. The zero value never retries.
	Retry run.RetryPolicy
}

// Run claims and executes runs until ctx ends, then returns. A run being
// executed when ctx ends is finished first, within its lease: abandoned, it
// would stay running until the reaper timed it out.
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

// execute runs r and moves it from running to the status it ended with, or
// back to queued if its executor failed and the run has attempts left.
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
		// Left running, it's the reaper's to retry or time out.
		log.Warn("run lease expired", "error", ctx.Err())
		return
	case err != nil:
		log.Error("execute run", "error", err)
	case status != run.StatusSucceeded && status != run.StatusFailed:
		log.Error("executor returned an invalid status", "status", status)
		err = Permanent(fmt.Errorf("executor returned an invalid status %q", status))
	}

	// A failure is a Fail, which may queue the run again; the executor not
	// being able to run it is an infrastructure failure, and a run that
	// failed its checks is not.
	var failure *run.Failure
	switch {
	case err != nil:
		failure = &run.Failure{Class: run.ClassInfraError, Reason: "execute: " + err.Error(), Status: run.StatusFailed}
		failure.Permanent = IsPermanent(err)
	case status == run.StatusFailed:
		failure = &run.Failure{Class: run.ClassTestFailed, Status: run.StatusFailed}
	}
	if failure != nil {
		failure.Attempt = r.Attempt
		d.fail(ctx, log, r, *failure, start)
		return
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

// fail records the failure of r's attempt and logs what became of the run.
func (d *Dispatcher) fail(ctx context.Context, log *slog.Logger, r run.Run, f run.Failure, start time.Time) {
	got, err := d.Store.Fail(ctx, r.ID, f, d.Retry)
	switch {
	case errors.Is(err, run.ErrStatusConflict):
		log.Info("run changed while executing", "error", err)
	case err != nil:
		log.Error("fail run", "class", f.Class, "error", err)
	case got.Status == run.StatusQueued:
		log.Warn("run queued again", "class", f.Class, "reason", f.Reason, "next_attempt", got.Attempt)
	default:
		log.Info("run finished", "status", got.Status, "class", f.Class,
			"duration", time.Since(start).Round(time.Millisecond).String())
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
