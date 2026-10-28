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

// Run is a single CI check of one commit.
type Run struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Commit    string    `json:"commit"`
	Status    Status    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// ErrNotFound is returned by Store.GetByID when there is no run with the
// given ID.
var ErrNotFound = errors.New("run not found")

// Store saves runs and looks them up by ID.
type Store interface {
	Save(ctx context.Context, r Run) error
	GetByID(ctx context.Context, id string) (Run, error)
}
