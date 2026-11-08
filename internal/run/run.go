// Package run defines CI runs and how they are stored.
package run

import (
	"context"
	"errors"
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
// statuses have no way out: a retry is a new run.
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
}

// Lease is a worker's claim on a run: the run is running and belongs to the
// worker until Expires. A run whose lease expired is presumed abandoned and
// is the reaper's to requeue or time out (week 5).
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
	// or false if no run is queued.
	//
	// Concurrent calls never claim the same run, and don't wait for each
	// other: each takes the oldest run nobody else is claiming. It returns
	// ErrInvalidLease if d isn't positive.
	Claim(ctx context.Context, d time.Duration) (Lease, bool, error)
}
