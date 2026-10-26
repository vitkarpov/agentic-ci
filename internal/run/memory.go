package run

import (
	"context"
	"sync"
)

var _ RunStore = (*MemoryStore)(nil)

// MemoryStore keeps runs in a map. It's safe for concurrent use.
type MemoryStore struct {
	mu   sync.RWMutex
	runs map[string]Run
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{runs: make(map[string]Run)}
}

func (s *MemoryStore) Save(ctx context.Context, r Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.runs[r.ID] = r
	return nil
}

func (s *MemoryStore) GetByID(ctx context.Context, id string) (Run, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	v, ok := s.runs[id]
	if !ok {
		return Run{}, ErrNotFound
	}
	return v, nil
}
