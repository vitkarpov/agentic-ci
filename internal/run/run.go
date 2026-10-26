package run

import (
	"context"
	"errors"
	"time"
)

type Status string

const StatusQueued Status = "queued"

// Run is a single CI check of one commit
type Run struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Commit    string    `json:"commit"`
	Status    Status    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

var ErrNotFound = errors.New("run not found")

type RunStore interface {
	Save(ctx context.Context, r Run) error
	GetByID(ctx context.Context, id string) (Run, error)
}
