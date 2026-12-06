package run_test

import (
	"testing"
	"time"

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

func TestRetryPolicy(t *testing.T) {
	p := run.RetryPolicy{MaxAttempts: 3, BaseDelay: 10 * time.Second, MaxDelay: 25 * time.Second}

	// Three attempts: 0 and 1 have a successor, 2 doesn't.
	for attempt, want := range []bool{true, true, false, false} {
		if got := p.CanRetry(attempt); got != want {
			t.Errorf("CanRetry(%d) = %t, want %t", attempt, got, want)
		}
	}
	// The bound doubles and stops at MaxDelay.
	for attempt, want := range []time.Duration{10 * time.Second, 20 * time.Second, 25 * time.Second, 25 * time.Second} {
		if got := p.MaxBackoff(attempt); got != want {
			t.Errorf("MaxBackoff(%d) = %s, want %s", attempt, got, want)
		}
	}
	if got := (run.RetryPolicy{MaxAttempts: 3}).MaxBackoff(1); got != 0 {
		t.Errorf("MaxBackoff without a base = %s, want 0", got)
	}
	// A cap under the base can't make the wait shorter than the base.
	if got := (run.RetryPolicy{BaseDelay: time.Minute, MaxDelay: time.Second}).MaxBackoff(3); got != time.Minute {
		t.Errorf("MaxBackoff with a low cap = %s, want the base", got)
	}
	if (run.RetryPolicy{}).CanRetry(0) {
		t.Error("the zero policy retries")
	}
}
