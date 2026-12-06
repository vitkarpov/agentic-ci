// Package reaper deals with runs that nobody is working on any more: a run is
// leased to whoever started it, and when the lease expires without the run
// finishing, its worker is presumed gone. The run is queued for another
// attempt, or timed out if it has used them all.
//
// The Job watcher and the worker's report end almost every run well before
// that. The reaper is the backstop for what neither sees: a control plane
// that crashed between claiming a run and creating its Job, a Job deleted
// while the watch was down, a worker that hangs past every deadline.
package reaper

import (
	"context"
	"log/slog"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Reaper periodically calls Store.Reap. Several reapers, in one process or
// many, may share a store: Reap moves each run once.
type Reaper struct {
	Store  run.Store
	Logger *slog.Logger
	// Interval is how long to wait between sweeps. A run is timed out up to
	// Interval after its lease expires.
	Interval time.Duration
	// Retry says whether a run whose lease expired is queued again, see
	// Store.Reap. The zero value never retries.
	Retry run.RetryPolicy
}

// Run sweeps once right away, so a restarted control plane doesn't leave
// expired runs for a whole Interval, then every Interval until ctx ends.
func (r *Reaper) Run(ctx context.Context) {
	ticker := time.NewTicker(r.Interval)
	defer ticker.Stop()
	for {
		r.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sweep ends the attempts of the runs whose lease has expired and logs each. A
// store error is logged, not returned: the next sweep tries again.
func (r *Reaper) Sweep(ctx context.Context) {
	reaped, err := r.Store.Reap(ctx, r.Retry)
	// Some runs may be reaped even if err isn't nil, see Store.Reap.
	for _, rn := range reaped {
		msg := "run timed out"
		if rn.Status == run.StatusQueued {
			msg = "run queued again"
		}
		r.Logger.Warn(msg, "run_id", rn.ID, "repo", rn.Repo, "commit", rn.Commit,
			"reason", rn.Reason, "attempt", rn.Attempt)
	}
	if err != nil && ctx.Err() == nil {
		r.Logger.Error("reap runs", "error", err)
	}
}
