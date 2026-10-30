package run

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

var _ Store = (*MemoryStore)(nil)

// MemoryStore keeps runs in a map. It's safe for concurrent use. It is as
// strict as the Postgres store, so tests against it catch the same bugs.
type MemoryStore struct {
	mu   sync.RWMutex
	runs map[string]Run
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{runs: make(map[string]Run)}
}

// Create stores a new run, see Store.Create.
func (s *MemoryStore) Create(_ context.Context, r Run) (Run, error) {
	id, err := uuid.Parse(r.ID)
	if err != nil {
		return Run{}, fmt.Errorf("%w %q: %w", ErrInvalidID, r.ID, err)
	}
	seen := make(map[string]bool, len(r.Checks))
	for _, c := range r.Checks {
		if seen[c.Name] {
			return Run{}, fmt.Errorf("%w: %q", ErrDuplicateCheck, c.Name)
		}
		seen[c.Name] = true
	}
	// Same as Postgres: canonical uuid text, timestamptz has microseconds.
	r.ID = id.String()
	r.CreatedAt = r.CreatedAt.Truncate(time.Microsecond).UTC()
	// Own copy: the caller's slice shares its backing array with r.Checks.
	r.Checks = cloneChecks(r.Checks)

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.runs[r.ID]; ok {
		return Run{}, fmt.Errorf("%w: %s", ErrAlreadyExists, r.ID)
	}
	s.runs[r.ID] = r
	r.Checks = cloneChecks(r.Checks)
	return r, nil
}

// GetByID returns the run with the given ID, or ErrNotFound.
func (s *MemoryStore) GetByID(_ context.Context, id string) (Run, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return Run{}, ErrNotFound
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	v, ok := s.runs[uid.String()]
	if !ok {
		return Run{}, ErrNotFound
	}
	v.Checks = cloneChecks(v.Checks)
	return v, nil
}

// cloneChecks returns a copy of checks that is never nil, unlike
// slices.Clone(nil). A nil slice is JSON null, an empty one is [].
func cloneChecks(checks []Check) []Check {
	return append([]Check{}, checks...)
}
