// Package run defines CI runs and how they are stored.
package run

import (
	"context"
	"errors"
	"time"
)

// Status is the state of a run.
type Status string

// StatusQueued means the run is waiting to be picked up.
const StatusQueued Status = "queued"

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
)

// Store saves runs and looks them up by ID. Run IDs are UUIDs, stored and
// returned in canonical lowercase form.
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
}
