package run

import (
	"context"
	"sync"
)

var _ Store = (*MemoryStore)(nil)

// MemoryStore keeps runs in a map. It's safe for concurrent use.
type MemoryStore struct {
	mu   sync.RWMutex
	runs map[string]Run
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{runs: make(map[string]Run)}
}

// Save stores r, replacing any run with the same ID.
func (s *MemoryStore) Save(_ context.Context, r Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.runs[r.ID] = r
	return nil
}

// GetByID returns the run with the given ID, or ErrNotFound.
func (s *MemoryStore) GetByID(_ context.Context, id string) (Run, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	v, ok := s.runs[id]
	if !ok {
		return Run{}, ErrNotFound
	}
	return v, nil
}
