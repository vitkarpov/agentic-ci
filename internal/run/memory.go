package run

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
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
	// leases maps the ID of a run Claim leased to when the lease expires. A
	// run only has an entry while it's running, as in Postgres, where Transition
	// and Finish clear lease_expires_at.
	leases map[string]time.Time
	// notBefore maps the ID of a requeued run to the end of its backoff.
	notBefore map[string]time.Time
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		runs:       make(map[string]Run),
		deliveries: make(map[string]string),
		leases:     make(map[string]time.Time),
		notBefore:  make(map[string]time.Time),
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
		return cloned(s.runs[runID]), false, nil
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
	if err := uniqueChecks(r.Checks); err != nil {
		return Run{}, err
	}
	r.ID = id.String()
	r.CreatedAt = r.CreatedAt.Truncate(time.Microsecond).UTC()
	// Own copy: the caller's slice shares its backing array with r.Checks.
	r.Checks = cloneChecks(r.Checks)
	r.Result = slices.Clone(r.Result)
	return r, nil
}

// insertLocked stores a prepared run and returns a copy the caller may
// change. s.mu must be held for writing.
func (s *MemoryStore) insertLocked(r Run) (Run, error) {
	if _, ok := s.runs[r.ID]; ok {
		return Run{}, fmt.Errorf("%w: %s", ErrAlreadyExists, r.ID)
	}
	s.runs[r.ID] = r
	return cloned(r), nil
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
	return cloned(v), nil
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
	if to == StatusSucceeded {
		// Whatever failed in an earlier attempt, the run didn't.
		r.Class, r.Reason = "", ""
	}
	if from == StatusRunning && to == StatusQueued {
		r.Attempt++
	}
	s.runs[r.ID] = r
	delete(s.leases, r.ID)
	delete(s.notBefore, r.ID)
	return nil
}

// Finish moves a running run to its final status and records the outcome,
// see Store.Finish. Under one lock, like Transition.
func (s *MemoryStore) Finish(_ context.Context, id string, o Outcome) error {
	if err := o.validate(); err != nil {
		return err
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
	if r.Status != StatusRunning {
		return fmt.Errorf("%w: run %s is %s, not %s", ErrStatusConflict, r.ID, r.Status, StatusRunning)
	}
	if r.Attempt != o.Attempt {
		return fmt.Errorf("%w: run %s is on attempt %d, not %d", ErrStatusConflict, r.ID, r.Attempt, o.Attempt)
	}
	r.Status = o.Status
	r.Class = o.Class
	r.Reason = ""
	if o.Checks != nil {
		r.Checks = cloneChecks(o.Checks)
	}
	r.Result = slices.Clone(o.Result)
	s.runs[r.ID] = r
	delete(s.leases, r.ID)
	return nil
}

// Claim leases the oldest queued run, see Store.Claim. Finding it and
// moving it to running are under one lock, so two calls can't both find the
// same run queued. A full scan is fine for a fake: Postgres uses the
// runs_queued_idx partial index.
func (s *MemoryStore) Claim(_ context.Context, d time.Duration) (Lease, bool, error) {
	if d <= 0 {
		return Lease{}, false, fmt.Errorf("%w: %s", ErrInvalidLease, d)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	var oldest Run
	found := false
	for _, r := range s.runs {
		if r.Status != StatusQueued || now.Before(s.notBefore[r.ID]) {
			continue
		}
		if !found || queuedBefore(r, oldest) {
			oldest, found = r, true
		}
	}
	if !found {
		return Lease{}, false, nil
	}
	oldest.Status = StatusRunning
	s.runs[oldest.ID] = oldest
	delete(s.notBefore, oldest.ID)

	oldest = cloned(oldest)
	// Microseconds in UTC, like timestamptz.
	expires := time.Now().Add(d).Truncate(time.Microsecond).UTC()
	s.leases[oldest.ID] = expires
	return Lease{Run: oldest, Expires: expires}, true, nil
}

// Reap ends the attempts of running runs whose lease has expired, see
// Store.Reap. The scan and the moves are under one lock, so a run can't be
// finished between them.
func (s *MemoryStore) Reap(_ context.Context, p RetryPolicy) ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	var reaped []Run
	for id, expires := range s.leases {
		r := s.runs[id]
		if r.Status != StatusRunning || !expires.Before(now) {
			continue
		}
		f := Failure{Attempt: r.Attempt, Class: ClassInfraError, Reason: ReasonLeaseExpired, Status: StatusTimedOut}
		reaped = append(reaped, s.failLocked(r, f, p))
	}
	// Oldest first, whatever the map's order: a stable result for callers
	// and tests.
	sortQueueOrder(reaped)
	return reaped, nil
}

// Cancel ends a run that hasn't ended, see Store.Cancel. Under one lock, like
// Transition.
func (s *MemoryStore) Cancel(_ context.Context, id, reason string) (Run, error) {
	uid, err := uuid.Parse(id)
	if err != nil {
		return Run{}, ErrNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, ok := s.runs[uid.String()]
	if !ok {
		return Run{}, ErrNotFound
	}
	if r.Status.Terminal() {
		return Run{}, fmt.Errorf("%w: run %s is already %s", ErrStatusConflict, r.ID, r.Status)
	}
	return s.cancelLocked(r, reason), nil
}

// Supersede cancels the older runs of by's pull request that haven't ended,
// see Store.Supersede.
func (s *MemoryStore) Supersede(_ context.Context, by Run) ([]Run, error) {
	if by.PR == 0 {
		return nil, nil
	}
	uid, err := uuid.Parse(by.ID)
	if err != nil {
		return nil, fmt.Errorf("%w %q: %w", ErrInvalidID, by.ID, err)
	}
	by.ID = uid.String()
	// As stored, or by's own stored copy, cut to microseconds, would come
	// before it.
	by.CreatedAt = by.CreatedAt.Truncate(time.Microsecond)

	s.mu.Lock()
	defer s.mu.Unlock()

	var cancelled []Run
	for _, r := range s.runs {
		if r.ID == by.ID || r.Repo != by.Repo || r.PR != by.PR || r.Status.Terminal() || !queuedBefore(r, by) {
			continue
		}
		cancelled = append(cancelled, s.cancelLocked(r, SupersededBy(by.ID)))
	}
	sortQueueOrder(cancelled)
	return cancelled, nil
}

// cancelLocked cancels r, which hasn't ended, and returns the stored run.
// s.mu must be held for writing.
func (s *MemoryStore) cancelLocked(r Run, reason string) Run {
	r.Status = StatusCancelled
	r.Class, r.Reason = "", reason
	s.runs[r.ID] = r
	delete(s.leases, r.ID)
	delete(s.notBefore, r.ID)
	return cloned(r)
}

// Fail ends a failed attempt of a run or queues the next, see Store.Fail.
func (s *MemoryStore) Fail(_ context.Context, id string, f Failure, p RetryPolicy) (Run, error) {
	if err := f.validate(); err != nil {
		return Run{}, err
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return Run{}, ErrNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, ok := s.runs[uid.String()]
	if !ok {
		return Run{}, ErrNotFound
	}
	if r.Status != StatusRunning {
		return Run{}, fmt.Errorf("%w: run %s is %s, not %s", ErrStatusConflict, r.ID, r.Status, StatusRunning)
	}
	if r.Attempt != f.Attempt {
		return Run{}, fmt.Errorf("%w: run %s is on attempt %d, not %d", ErrStatusConflict, r.ID, r.Attempt, f.Attempt)
	}
	return s.failLocked(r, f, p), nil
}

// failLocked applies f to the running run r and returns the stored run. For
// Reap, whose retry rule is per run, it's the same rule as f.retries.
// s.mu must be held for writing.
func (s *MemoryStore) failLocked(r Run, f Failure, p RetryPolicy) Run {
	r.Class, r.Reason = f.Class, f.Reason
	delete(s.leases, r.ID)
	if f.retries(p) {
		r.Status = StatusQueued
		r.Attempt++
		// Full jitter: uniform in [0, bound], like Postgres' random().
		bound := p.MaxBackoff(f.Attempt)
		s.notBefore[r.ID] = time.Now().Add(time.Duration(rand.Float64() * float64(bound))) //nolint:gosec // jitter, not a secret
	} else {
		r.Status = f.Status
	}
	s.runs[r.ID] = r
	return cloned(r)
}

// sortQueueOrder sorts runs oldest first, the order of the queue.
func sortQueueOrder(runs []Run) {
	slices.SortFunc(runs, func(a, b Run) int {
		switch {
		case queuedBefore(a, b):
			return -1
		case queuedBefore(b, a):
			return 1
		}
		return 0
	})
}

// queuedBefore reports whether a comes before b in the queue: older first,
// ties broken by ID. IDs are canonical lowercase text, so comparing strings
// orders them like Postgres orders uuid.
func queuedBefore(a, b Run) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// cloned returns r with its own copies of Checks and Result: the caller may
// change them without changing the stored run.
func cloned(r Run) Run {
	r.Checks = cloneChecks(r.Checks)
	r.Result = slices.Clone(r.Result)
	return r
}

// cloneChecks returns a copy of checks that is never nil, unlike
// slices.Clone(nil). A nil slice is JSON null, an empty one is [].
func cloneChecks(checks []Check) []Check {
	return append([]Check{}, checks...)
}
