// Package run defines CI runs and how they are stored.
package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Status is the state of a run.
type Status string

// Statuses of a run, see docs/run-lifecycle.md.
const (
	// StatusQueued means the run is waiting to be picked up.
	StatusQueued Status = "queued"
	// StatusRunning means a worker holds the run and runs its checks.
	StatusRunning Status = "running"
	// StatusSucceeded means all checks passed. Terminal.
	StatusSucceeded Status = "succeeded"
	// StatusFailed means a check failed or the run couldn't start. Terminal.
	StatusFailed Status = "failed"
	// StatusCancelled means the run is no longer needed. Terminal.
	StatusCancelled Status = "cancelled"
	// StatusTimedOut means the run hit its deadline or ran out of attempts.
	// Terminal.
	StatusTimedOut Status = "timed_out"
)

// transitions is the lifecycle graph from docs/run-lifecycle.md. Terminal
// statuses have no way out: a run that has ended is rerun as a new run. The
// automatic retry of an infrastructure failure happens before it ends, as
// running -> queued, see Store.Fail.
var transitions = map[Status][]Status{
	StatusQueued:  {StatusRunning, StatusCancelled, StatusFailed},
	StatusRunning: {StatusSucceeded, StatusFailed, StatusCancelled, StatusTimedOut, StatusQueued},
}

// CanTransition reports whether the lifecycle allows a run to go from one
// status to another. Unknown statuses can't go anywhere.
func CanTransition(from, to Status) bool {
	return slices.Contains(transitions[from], to)
}

// Terminal reports whether s is a final status that a run never leaves.
func (s Status) Terminal() bool {
	switch s {
	case StatusSucceeded, StatusFailed, StatusCancelled, StatusTimedOut:
		return true
	}
	return false
}

// Check is one step of a run, e.g. lint or test.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
}

// Run is a single CI check of one commit.
type Run struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Commit    string    `json:"commit"`
	Status    Status    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	Checks    []Check   `json:"checks"`
	// Result is the worker's report of a finished run, as it sent it, or
	// nil if there's none: the run isn't finished, or it ended without a
	// report (the Job failed, was deleted). Postgres stores it as jsonb, so
	// it comes back with the same content but not the same bytes.
	Result json.RawMessage `json:"result,omitempty"`
	// Attempt is the try of the run: 0 for the first, one more after every
	// requeue. A Job, a token and a report belong to one attempt, and the
	// store refuses those of another, see Store.Finish.
	Attempt int `json:"attempt"`
	// Class says what kind of failure the run's last failed attempt was, ""
	// if it hasn't failed: a run that ended failed or timed out has the class
	// of its end, a queued one the class of the attempt it's retried for.
	Class FailureClass `json:"failure_class,omitempty"`
	// Reason says why the control plane ended the attempt, when the worker
	// didn't report it, e.g. "lease expired". Like Class it stays on a
	// requeued run, and is "" once the run ends with the worker's report.
	Reason string `json:"reason,omitempty"`
	// PR is the number of the pull request the run checks the head of, 0 if
	// it wasn't created for one (POST /runs). Together with Repo it says which
	// runs a new push makes pointless, see Store.Supersede.
	PR int `json:"pr,omitempty"`
}

// FailureClass says whose fault a failed attempt was, which decides whether
// trying again can help.
type FailureClass string

// Failure classes.
const (
	// ClassInfraError means the attempt failed for a reason outside the
	// checked code: the Pod died, the Job was deleted, the worker vanished.
	// Another attempt may well pass, so it's the only class that's retried.
	ClassInfraError FailureClass = "infra_error"
	// ClassTestFailed means the checks ran and the code didn't pass them. The
	// same code fails again.
	ClassTestFailed FailureClass = "test_failed"
	// ClassTimeout means the attempt ran out of time. A hung check hangs
	// again, so it isn't retried either.
	ClassTimeout FailureClass = "timeout"
)

// Valid reports whether c is a class the store accepts.
func (c FailureClass) Valid() bool {
	switch c {
	case ClassInfraError, ClassTestFailed, ClassTimeout:
		return true
	}
	return false
}

// RetryPolicy says how often a run is tried again after an infrastructure
// failure, and how long it waits first: exponential backoff with full
// jitter, see
// https://aws.amazon.com/builders-library/timeouts-retries-and-backoff-with-jitter/.
// The zero value never retries.
type RetryPolicy struct {
	// MaxAttempts is how many attempts a run gets in all, the first included.
	MaxAttempts int
	// BaseDelay is the longest wait before the first retry; the bound doubles
	// with every attempt up to MaxDelay. The wait itself is random between 0
	// and the bound, so runs that failed together don't come back together.
	// 0 means no wait.
	BaseDelay time.Duration
	// MaxDelay caps the bound.
	MaxDelay time.Duration
}

// CanRetry reports whether attempt, which failed, has a successor.
func (p RetryPolicy) CanRetry(attempt int) bool {
	return attempt+1 < p.MaxAttempts
}

// MaxBackoff is the bound of the random wait before the attempt after
// attempt, which failed: BaseDelay * 2^attempt, at most MaxDelay.
func (p RetryPolicy) MaxBackoff(attempt int) time.Duration {
	if p.BaseDelay <= 0 {
		return 0
	}
	limit := max(p.MaxDelay, p.BaseDelay)
	d := p.BaseDelay
	for i := 0; i < attempt && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// Failure is a failed attempt of a run, see Store.Fail.
type Failure struct {
	// Attempt is the attempt that failed. A run that has moved on to another
	// is none of this failure's business.
	Attempt int
	// Class is what kind of failure it was.
	Class FailureClass
	// Reason is the detail for people, e.g. "job failed: OOMKilled".
	Reason string
	// Status is the final status if the run isn't tried again: StatusFailed
	// or StatusTimedOut.
	Status Status
	// Permanent forbids a retry of an infrastructure failure that another
	// attempt can't fix, e.g. a Job the cluster rejects as invalid.
	Permanent bool
}

// validate checks what both stores check before touching a run.
func (f Failure) validate() error {
	if !f.Class.Valid() {
		return fmt.Errorf("invalid failure class %q", f.Class)
	}
	if f.Status != StatusFailed && f.Status != StatusTimedOut {
		return fmt.Errorf("%w: running -> %s: not a failure status", ErrInvalidTransition, f.Status)
	}
	return nil
}

// retries reports whether a failure is followed by another attempt under p.
func (f Failure) retries(p RetryPolicy) bool {
	return f.Class == ClassInfraError && !f.Permanent && p.CanRetry(f.Attempt)
}

// Outcome is how a run ended, see Store.Finish.
type Outcome struct {
	// Status is the run's final status, a terminal one.
	Status Status
	// Checks replace the run's checks, if not nil: the worker reports the
	// steps it actually ran. Nil leaves the checks as they are.
	Checks []Check
	// Result is stored as Run.Result. Nil or valid JSON.
	Result json.RawMessage
	// Attempt is the attempt the outcome is of. A run that has been requeued
	// meanwhile is on another attempt, and the outcome is stale.
	Attempt int
	// Class is why the run didn't succeed, "" if it did. Not retried: an
	// outcome is final, see Store.Fail for the failures that are.
	Class FailureClass
}

// validate checks what both stores check before touching a run.
func (o Outcome) validate() error {
	if !o.Status.Terminal() {
		return fmt.Errorf("%w: running -> %s: not a final status", ErrInvalidTransition, o.Status)
	}
	if o.Class != "" && !o.Class.Valid() {
		return fmt.Errorf("invalid failure class %q", o.Class)
	}
	if err := uniqueChecks(o.Checks); err != nil {
		return err
	}
	if o.Result != nil && !json.Valid(o.Result) {
		return errors.New("result is not valid JSON")
	}
	return nil
}

// uniqueChecks returns ErrDuplicateCheck if two checks share a name.
func uniqueChecks(checks []Check) error {
	seen := make(map[string]bool, len(checks))
	for _, c := range checks {
		if seen[c.Name] {
			return fmt.Errorf("%w: %q", ErrDuplicateCheck, c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

// Lease is a worker's claim on a run: the run is running and belongs to the
// worker until Expires. A run whose lease expired is presumed abandoned and
// is the reaper's to time out, see Store.Reap.
type Lease struct {
	Run     Run
	Expires time.Time
}

// Delivery is one GitHub webhook delivery that creates a run. ID is the
// X-GitHub-Delivery header: unique per delivery, and GitHub reuses it when
// it redelivers, so it's the deduplication key.
type Delivery struct {
	ID     string
	Event  string // X-GitHub-Event, e.g. "pull_request"
	Action string // payload "action", e.g. "opened"
}

var (
	// ErrNotFound is returned by Store.GetByID when there is no run with the
	// given ID.
	ErrNotFound = errors.New("run not found")
	// ErrAlreadyExists is returned by Store.Create when a run with the same
	// ID is already stored.
	ErrAlreadyExists = errors.New("run already exists")
	// ErrInvalidID is returned by Store.Create when the run ID isn't a UUID.
	ErrInvalidID = errors.New("invalid run id")
	// ErrDuplicateCheck is returned by Store.Create when two checks of the
	// run have the same name.
	ErrDuplicateCheck = errors.New("duplicate check name")
	// ErrInvalidDelivery is returned by Store.CreateFromDelivery when the
	// delivery ID is empty: without it a delivery can't be deduplicated.
	ErrInvalidDelivery = errors.New("invalid delivery")
	// ErrInvalidTransition is returned by Store.Transition when the
	// lifecycle has no edge between the two statuses.
	ErrInvalidTransition = errors.New("invalid status transition")
	// ErrStatusConflict is returned by Store.Transition when the run isn't
	// in the expected status: someone else moved it first.
	ErrStatusConflict = errors.New("run status conflict")
	// ErrInvalidLease is returned by Store.Claim when the lease duration
	// isn't positive: the run would be abandoned the moment it's claimed.
	ErrInvalidLease = errors.New("invalid lease duration")
)

// Store saves runs, looks them up by ID and hands queued runs to workers.
// Run IDs are UUIDs, stored and returned in canonical lowercase form.
type Store interface {
	// Create stores a new run and its checks atomically: on error nothing is
	// stored. It returns the run as stored: CreatedAt is truncated to
	// microseconds and in UTC, Checks keep their order and are never nil.
	// It returns ErrInvalidID if r.ID isn't a UUID, ErrAlreadyExists if a run
	// with that ID exists and ErrDuplicateCheck if two checks share a name.
	Create(ctx context.Context, r Run) (Run, error)

	// GetByID returns the run with the given ID and its checks in the order
	// they were created, or ErrNotFound. A malformed ID names a run that
	// can't exist, so it's ErrNotFound too.
	GetByID(ctx context.Context, id string) (Run, error)

	// CreateFromDelivery creates the run for a webhook delivery at most once.
	//
	// For a delivery ID not seen before it stores the delivery, r and its
	// checks atomically and returns r as stored, with the same guarantees
	// and errors as Create, and true.
	//
	// For a delivery ID already stored it stores nothing, ignores r, even if
	// it differs, and returns the run created for that delivery and false.
	//
	// Concurrent calls with the same delivery ID create exactly one run; all
	// of them return it. It returns ErrInvalidDelivery if d.ID is empty.
	CreateFromDelivery(ctx context.Context, d Delivery, r Run) (Run, bool, error)

	// Transition moves the run with the given ID from status from to status
	// to, if it's still in from. It's a compare-and-swap: of concurrent
	// calls with the same from, exactly one succeeds and the others get
	// ErrStatusConflict.
	//
	// It returns ErrInvalidTransition if CanTransition(from, to) is false,
	// without looking at the run, ErrNotFound if there is no such run and
	// ErrStatusConflict if the run is in a status other than from. On error
	// the run is unchanged.
	Transition(ctx context.Context, id string, from, to Status) error

	// Claim takes the oldest queued run, by CreatedAt and then ID, for a
	// worker: moves it to running and leases it for d from now. It returns
	// the lease, with the run as GetByID would after the claim, and true,
	// or false if no run is queued. A run requeued by Fail or Reap waits out
	// its backoff first: until then it counts as not queued.
	//
	// Concurrent calls never claim the same run, and don't wait for each
	// other: each takes the oldest run nobody else is claiming. It returns
	// ErrInvalidLease if d isn't positive.
	Claim(ctx context.Context, d time.Duration) (Lease, bool, error)

	// Finish moves the running run with the given ID to o.Status and
	// records o, atomically: either all of it is stored or nothing is. Like
	// Transition from StatusRunning, it's a compare-and-swap: of concurrent
	// calls, exactly one succeeds.
	//
	// It returns ErrInvalidTransition if o.Status isn't terminal,
	// ErrDuplicateCheck if two of o.Checks share a name, ErrNotFound if there
	// is no such run and ErrStatusConflict if it isn't running, or is on an
	// attempt other than o.Attempt: the outcome is of a try that's been
	// given up on. A finished run has no failure Reason: it's the worker's
	// report now, not the control plane's call.
	Finish(ctx context.Context, id string, o Outcome) error

	// Fail records that attempt f.Attempt of the running run failed, and
	// either ends the run or queues it for another attempt, atomically.
	//
	// If f is an infrastructure failure (ClassInfraError, not Permanent) and
	// p has attempts left, the run goes back to queued: Attempt + 1, no
	// lease, and Claim leaves it alone for a random time up to
	// p.MaxBackoff. Otherwise it ends in f.Status. Either way it has f's
	// Class and Reason. It returns the run as GetByID would after.
	//
	// It's a compare-and-swap on the status and the attempt, like Finish: of
	// concurrent Fail, Finish, Transition and Reap of one attempt, exactly
	// one moves the run, and the others get ErrStatusConflict. It returns
	// ErrNotFound if there is no such run.
	Fail(ctx context.Context, id string, f Failure, p RetryPolicy) (Run, error)

	// Reap ends the attempt of every running run whose lease has expired,
	// with Reason ReasonLeaseExpired and Class ClassInfraError: as Fail does
	// under p, it requeues the run if p has attempts left, and otherwise
	// moves it to StatusTimedOut. It returns them as GetByID would after. No
	// run is reaped before its lease is over, and a run that isn't running,
	// or has no lease because Transition, not Claim, started it, is left
	// alone.
	//
	// Like Transition from StatusRunning and Finish, it's a compare-and-swap
	// per run: of a concurrent Reap and Finish, Transition or Reap, exactly
	// one moves the run, and the others skip it. It returns the runs it
	// moved, none if there's nothing to reap.
	Reap(ctx context.Context, p RetryPolicy) ([]Run, error)

	// Cancel moves the run with the given ID to StatusCancelled, whether it's
	// queued, waiting out a backoff or running, with reason as its Reason and
	// no failure Class: nothing failed. It returns the run as GetByID would
	// after; its Attempt says which Jobs it may have left behind.
	//
	// It's a compare-and-swap like the rest: of a concurrent Cancel and
	// Finish, Fail, Transition, Reap or Cancel, exactly one ends the run. A
	// Fail or Reap that requeued the run doesn't end it, so a Cancel after
	// it still succeeds. It returns ErrNotFound if there is no such run and
	// ErrStatusConflict if it has already ended, cancelled included.
	Cancel(ctx context.Context, id, reason string) (Run, error)

	// Supersede cancels the runs that by makes pointless: every run of the
	// same Repo and PR that hasn't ended and comes before by in the queue's
	// order (CreatedAt, then ID), with Reason SupersededBy(by.ID). It returns
	// them as GetByID would after, oldest first; none if by.PR is 0, a run
	// of no pull request. by itself is never one of them, whatever precision
	// its CreatedAt is given in.
	//
	// Each run is cancelled as by Cancel. Only older runs are, so calling
	// it again for the same by, or for an older one late, cancels nothing
	// that's newer.
	Supersede(ctx context.Context, by Run) ([]Run, error)
}

// ReasonCancelled is the Reason of a run cancelled through the API.
const ReasonCancelled = "cancelled by request"

// SupersededBy is the Reason of a run cancelled because the run with the
// given ID checks a newer commit of the same pull request.
func SupersededBy(id string) string {
	return "superseded by run " + id
}

// ReasonLeaseExpired is the Reason of a run Store.Reap timed out: its worker
// neither reported nor kept the run alive, and the Job watcher didn't finish
// it either.
const ReasonLeaseExpired = "lease expired"
