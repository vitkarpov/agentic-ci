package run_test

import (
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// TestCanTransition checks every pair of statuses against the transition
// table in docs/run-lifecycle.md, written out again on purpose: a typo in
// the map must not also be a typo in the test.
func TestCanTransition(t *testing.T) {
	all := []run.Status{
		run.StatusQueued, run.StatusRunning, run.StatusSucceeded,
		run.StatusFailed, run.StatusCancelled, run.StatusTimedOut,
	}
	allowed := map[[2]run.Status]bool{
		{run.StatusQueued, run.StatusRunning}:    true,
		{run.StatusQueued, run.StatusCancelled}:  true,
		{run.StatusQueued, run.StatusFailed}:     true,
		{run.StatusRunning, run.StatusSucceeded}: true,
		{run.StatusRunning, run.StatusFailed}:    true,
		{run.StatusRunning, run.StatusCancelled}: true,
		{run.StatusRunning, run.StatusTimedOut}:  true,
		{run.StatusRunning, run.StatusQueued}:    true,
	}

	for _, from := range all {
		for _, to := range all {
			want := allowed[[2]run.Status{from, to}]
			if got := run.CanTransition(from, to); got != want {
				t.Errorf("CanTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
		if from.Terminal() != (from != run.StatusQueued && from != run.StatusRunning) {
			t.Errorf("%s.Terminal() = %v", from, from.Terminal())
		}
	}
	if run.CanTransition("bogus", run.StatusRunning) || run.CanTransition(run.StatusQueued, "bogus") {
		t.Error("CanTransition allows an unknown status")
	}
}
