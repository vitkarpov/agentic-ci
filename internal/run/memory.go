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
	// deliveries maps a delivery ID to the ID of the run it created.
	deliveries map[string]string
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		runs:       make(map[string]Run),
		deliveries: make(map[string]string),
	}
}

// Create stores a new run, see Store.Create.
func (s *MemoryStore) Create(_ context.Context, r Run) (Run, error) {
	r, err := prepare(r)
	if err != nil {
		return Run{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.insertLocked(r)
}

// CreateFromDelivery creates the run for a delivery at most once, see
// Store.CreateFromDelivery.
func (s *MemoryStore) CreateFromDelivery(_ context.Context, d Delivery, r Run) (Run, bool, error) {
	if d.ID == "" {
		return Run{}, false, fmt.Errorf("%w: empty id", ErrInvalidDelivery)
	}
	// Validate before taking the lock and before the delivery is recorded:
	// a run that can't be stored must not claim the delivery.
	r, err := prepare(r)
	if err != nil {
		return Run{}, false, err
	}

	// The lookup and the insert under one lock: two calls with the same
	// delivery can't both miss it. Postgres gets this from the primary key.
	s.mu.Lock()
	defer s.mu.Unlock()

	if runID, ok := s.deliveries[d.ID]; ok {
		existing := s.runs[runID]
		existing.Checks = cloneChecks(existing.Checks)
		return existing, false, nil
	}
	created, err := s.insertLocked(r)
	if err != nil {
		return Run{}, false, err
	}
	s.deliveries[d.ID] = created.ID
	return created, true, nil
}

// prepare validates r and converts it to the form Postgres would store:
// canonical uuid text, microseconds in UTC and its own copy of Checks.
func prepare(r Run) (Run, error) {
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
	r.ID = id.String()
	r.CreatedAt = r.CreatedAt.Truncate(time.Microsecond).UTC()
	// Own copy: the caller's slice shares its backing array with r.Checks.
	r.Checks = cloneChecks(r.Checks)
	return r, nil
}

// insertLocked stores a prepared run and returns a copy the caller may
// change. s.mu must be held for writing.
func (s *MemoryStore) insertLocked(r Run) (Run, error) {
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

// Transition moves a run from one status to another if it's still in the
// first, see Store.Transition. The status check and the write are under one
// lock, the way Postgres does both in one UPDATE.
func (s *MemoryStore) Transition(_ context.Context, id string, from, to Status) error {
	if !CanTransition(from, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, from, to)
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return ErrNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, ok := s.runs[uid.String()]
	if !ok {
		return ErrNotFound
	}
	if r.Status != from {
		return fmt.Errorf("%w: run %s is %s, not %s", ErrStatusConflict, r.ID, r.Status, from)
	}
	r.Status = to
	s.runs[r.ID] = r
	return nil
}

// cloneChecks returns a copy of checks that is never nil, unlike
// slices.Clone(nil). A nil slice is JSON null, an empty one is [].
func cloneChecks(checks []Check) []Check {
	return append([]Check{}, checks...)
}
