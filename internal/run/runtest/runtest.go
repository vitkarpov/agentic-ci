// Package runtest checks that run.Store implementations meet the contract.
package runtest

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// TestStore checks that a Store implementation meets the run.Store contract.
// newStore is called once per subtest. Subtests run in parallel and every
// run gets a fresh UUIDv7, so stores may share state (e.g. one database).
func TestStore(t *testing.T, newStore func(t *testing.T) run.Store) {
	t.Run("create then get", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)

		created, err := s.Create(t.Context(), r)
		if err != nil {
			t.Fatalf("Create(%+v) error = %v", r, err)
		}
		assertSameRun(t, "Create", created, r)

		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID", got, r)
	})

	t.Run("created_at truncated to microseconds in UTC", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		r.CreatedAt = time.Date(2026, 10, 27, 15, 0, 0, 123456789, time.FixedZone("MSK", 3*60*60))
		want := r
		want.CreatedAt = time.Date(2026, 10, 27, 12, 0, 0, 123456000, time.UTC)

		created, err := s.Create(t.Context(), r)
		if err != nil {
			t.Fatalf("Create(%+v) error = %v", r, err)
		}
		assertSameRun(t, "Create", created, want)

		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID", got, want)
	})

	t.Run("duplicate id", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)

		if _, err := s.Create(t.Context(), r); err != nil {
			t.Fatalf("first Create(%+v) error = %v", r, err)
		}
		dup := r
		dup.Commit = "def"
		if _, err := s.Create(t.Context(), dup); !errors.Is(err, run.ErrAlreadyExists) {
			t.Fatalf("second Create(%+v) error = %v, want %v", dup, err, run.ErrAlreadyExists)
		}

		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID after duplicate", got, r)
	})

	t.Run("invalid id", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		r.ID = "abc"

		if _, err := s.Create(t.Context(), r); !errors.Is(err, run.ErrInvalidID) {
			t.Fatalf("Create(%+v) error = %v, want %v", r, err, run.ErrInvalidID)
		}
	})

	t.Run("uppercase id is stored lowercase", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		want := r
		r.ID = strings.ToUpper(r.ID)

		created, err := s.Create(t.Context(), r)
		if err != nil {
			t.Fatalf("Create(%+v) error = %v", r, err)
		}
		assertSameRun(t, "Create", created, want)

		// Lookup works with either case.
		for _, id := range []string{want.ID, r.ID} {
			got, err := s.GetByID(t.Context(), id)
			if err != nil {
				t.Fatalf("GetByID(%q) error = %v", id, err)
			}
			assertSameRun(t, "GetByID", got, want)
		}
	})

	t.Run("no checks", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		r.Checks = nil
		want := r
		want.Checks = []run.Check{}

		created, err := s.Create(t.Context(), r)
		if err != nil {
			t.Fatalf("Create(%+v) error = %v", r, err)
		}
		assertSameRun(t, "Create", created, want)

		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID", got, want)
	})

	t.Run("duplicate check stores nothing", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		// The run row is written first: only a rollback removes it again.
		r.Checks = append(r.Checks, run.Check{Name: "lint", Status: run.StatusQueued})

		if _, err := s.Create(t.Context(), r); !errors.Is(err, run.ErrDuplicateCheck) {
			t.Fatalf("Create(%+v) error = %v, want %v", r, err, run.ErrDuplicateCheck)
		}
		if _, err := s.GetByID(t.Context(), r.ID); !errors.Is(err, run.ErrNotFound) {
			t.Fatalf("GetByID(%q) after failed Create: error = %v, want %v", r.ID, err, run.ErrNotFound)
		}
	})

	t.Run("caller can't change stored checks", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		want := r
		want.Checks = slices.Clone(r.Checks)

		created, err := s.Create(t.Context(), r)
		if err != nil {
			t.Fatalf("Create(%+v) error = %v", r, err)
		}
		r.Checks[0].Name = "changed via argument"
		created.Checks[0].Name = "changed via Create result"

		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		got.Checks[0].Name = "changed via GetByID result"

		got, err = s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID", got, want)
	})

	t.Run("get missing", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		for _, id := range []string{
			uuid.Must(uuid.NewV7()).String(), // valid, never stored
			"abc",                            // malformed
			"",
		} {
			if _, err := s.GetByID(t.Context(), id); !errors.Is(err, run.ErrNotFound) {
				t.Errorf("GetByID(%q) error = %v, want %v", id, err, run.ErrNotFound)
			}
		}
	})

	t.Run("concurrent creates", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		const n = 100
		runs := make([]run.Run, n)
		for i := range runs {
			runs[i] = newRun(t)
		}

		var wg sync.WaitGroup
		for _, r := range runs {
			wg.Go(func() {
				if _, err := s.Create(t.Context(), r); err != nil {
					t.Errorf("Create(%q) error = %v", r.ID, err)
					return
				}
				if _, err := s.GetByID(t.Context(), r.ID); err != nil {
					t.Errorf("GetByID(%q) error = %v", r.ID, err)
				}
			})
		}
		wg.Wait()

		// All goroutines are done: back on the test goroutine, so Fatalf is fine.
		for _, r := range runs {
			got, err := s.GetByID(t.Context(), r.ID)
			if err != nil {
				t.Fatalf("after Wait: GetByID(%q) error = %v", r.ID, err)
			}
			assertSameRun(t, "after Wait: GetByID", got, r)
		}
	})

	t.Run("new delivery creates run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		d, r := newDelivery(), newRun(t)

		created, ok, err := s.CreateFromDelivery(t.Context(), d, r)
		if err != nil || !ok {
			t.Fatalf("CreateFromDelivery(%+v) = %v, %v, want true, nil", d, ok, err)
		}
		assertSameRun(t, "CreateFromDelivery", created, r)

		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID", got, r)
	})

	t.Run("seen delivery returns first run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		d, first := newDelivery(), newRun(t)

		if _, ok, err := s.CreateFromDelivery(t.Context(), d, first); err != nil || !ok {
			t.Fatalf("first CreateFromDelivery(%+v) = %v, %v, want true, nil", d, ok, err)
		}
		// A different run, as if the handler built it again on redelivery.
		second := newRun(t)
		second.Commit = "def"
		got, ok, err := s.CreateFromDelivery(t.Context(), d, second)
		if err != nil || ok {
			t.Fatalf("second CreateFromDelivery(%+v) = %v, %v, want false, nil", d, ok, err)
		}
		assertSameRun(t, "second CreateFromDelivery", got, first)

		if _, err := s.GetByID(t.Context(), second.ID); !errors.Is(err, run.ErrNotFound) {
			t.Fatalf("GetByID(%q) of ignored run: error = %v, want %v", second.ID, err, run.ErrNotFound)
		}
	})

	t.Run("empty delivery id", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		d, r := newDelivery(), newRun(t)
		d.ID = ""

		if _, _, err := s.CreateFromDelivery(t.Context(), d, r); !errors.Is(err, run.ErrInvalidDelivery) {
			t.Fatalf("CreateFromDelivery(%+v) error = %v, want %v", d, err, run.ErrInvalidDelivery)
		}
		if _, err := s.GetByID(t.Context(), r.ID); !errors.Is(err, run.ErrNotFound) {
			t.Fatalf("GetByID(%q) after failed CreateFromDelivery: error = %v, want %v", r.ID, err, run.ErrNotFound)
		}
	})

	t.Run("failed create doesn't claim delivery", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		for _, tc := range []struct {
			name    string
			corrupt func(*run.Run)
			wantErr error
		}{
			{"invalid id", func(r *run.Run) { r.ID = "abc" }, run.ErrInvalidID},
			{"duplicate check", func(r *run.Run) {
				r.Checks = append(r.Checks, run.Check{Name: "lint", Status: run.StatusQueued})
			}, run.ErrDuplicateCheck},
		} {
			d, bad := newDelivery(), newRun(t)
			tc.corrupt(&bad)
			if _, _, err := s.CreateFromDelivery(t.Context(), d, bad); !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: CreateFromDelivery(%+v) error = %v, want %v", tc.name, d, err, tc.wantErr)
			}

			// The delivery must be free again: the claim was rolled back.
			r := newRun(t)
			created, ok, err := s.CreateFromDelivery(t.Context(), d, r)
			if err != nil || !ok {
				t.Fatalf("%s: retry CreateFromDelivery(%+v) = %v, %v, want true, nil", tc.name, d, ok, err)
			}
			assertSameRun(t, tc.name+": retry CreateFromDelivery", created, r)
		}
	})

	t.Run("concurrent deliveries create one run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		d := newDelivery()

		// More calls than pool connections. Postgres makes the losers wait
		// on the winner's uncommitted delivery row; once it commits, they
		// must see it and return its run instead of creating their own.
		const n = 20
		type result struct {
			r       run.Run
			created bool
		}
		attempts := make([]run.Run, n)
		results := make([]result, n)
		for i := range attempts {
			attempts[i] = newRun(t)
		}

		var wg sync.WaitGroup
		for i, r := range attempts {
			wg.Go(func() {
				got, ok, err := s.CreateFromDelivery(t.Context(), d, r)
				if err != nil {
					t.Errorf("CreateFromDelivery(%+v, %q) error = %v", d, r.ID, err)
					return
				}
				results[i] = result{got, ok}
			})
		}
		wg.Wait()
		if t.Failed() {
			t.FailNow()
		}

		var winners []int
		for i, res := range results {
			if res.created {
				winners = append(winners, i)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("calls %v created a run, want exactly one", winners)
		}

		want := attempts[winners[0]]
		for i, res := range results {
			assertSameRun(t, fmt.Sprintf("call %d", i), res.r, want)
			if i == winners[0] {
				continue
			}
			if _, err := s.GetByID(t.Context(), attempts[i].ID); !errors.Is(err, run.ErrNotFound) {
				t.Errorf("GetByID(%q) of losing call %d: error = %v, want %v", attempts[i].ID, i, err, run.ErrNotFound)
			}
		}
	})

	t.Run("transitions along every edge", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		// Every edge of the lifecycle at least once. In Postgres each one
		// must also satisfy the timestamp CHECKs on runs.
		for _, path := range [][]run.Status{
			{run.StatusQueued, run.StatusRunning, run.StatusSucceeded},
			{run.StatusQueued, run.StatusRunning, run.StatusFailed},
			{run.StatusQueued, run.StatusRunning, run.StatusCancelled},
			{run.StatusQueued, run.StatusRunning, run.StatusTimedOut},
			{run.StatusQueued, run.StatusRunning, run.StatusQueued, run.StatusRunning, run.StatusSucceeded},
			{run.StatusQueued, run.StatusCancelled},
			{run.StatusQueued, run.StatusFailed},
		} {
			r := mustCreate(t, s)
			for i := 1; i < len(path); i++ {
				from, to := path[i-1], path[i]
				if err := s.Transition(t.Context(), r.ID, from, to); err != nil {
					t.Fatalf("path %v: Transition(%s -> %s) error = %v", path, from, to, err)
				}
				assertStatus(t, s, r.ID, to)
			}
		}
	})

	t.Run("invalid transition", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustCreate(t, s)

		for _, tc := range []struct{ from, to run.Status }{
			{run.StatusQueued, run.StatusSucceeded}, // skips running
			{run.StatusQueued, run.StatusQueued},    // not an edge
			{run.StatusSucceeded, run.StatusQueued}, // out of terminal
			{run.StatusQueued, "bogus"},
		} {
			err := s.Transition(t.Context(), r.ID, tc.from, tc.to)
			if !errors.Is(err, run.ErrInvalidTransition) {
				t.Errorf("Transition(%s -> %s) error = %v, want %v", tc.from, tc.to, err, run.ErrInvalidTransition)
			}
		}
		assertStatus(t, s, r.ID, run.StatusQueued)

		// Checked before the lookup: a missing run doesn't hide the bug.
		missing := uuid.Must(uuid.NewV7()).String()
		err := s.Transition(t.Context(), missing, run.StatusQueued, run.StatusSucceeded)
		if !errors.Is(err, run.ErrInvalidTransition) {
			t.Errorf("Transition(%q, queued -> succeeded) error = %v, want %v", missing, err, run.ErrInvalidTransition)
		}
	})

	t.Run("transition from stale status", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustCreate(t, s)

		// A valid edge, but the run is queued, not running.
		err := s.Transition(t.Context(), r.ID, run.StatusRunning, run.StatusSucceeded)
		if !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("Transition(running -> succeeded) of a queued run: error = %v, want %v", err, run.ErrStatusConflict)
		}
		assertStatus(t, s, r.ID, run.StatusQueued)

		// The same call twice: the second one is stale.
		if err := s.Transition(t.Context(), r.ID, run.StatusQueued, run.StatusCancelled); err != nil {
			t.Fatalf("Transition(queued -> cancelled) error = %v", err)
		}
		err = s.Transition(t.Context(), r.ID, run.StatusQueued, run.StatusCancelled)
		if !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("repeated Transition(queued -> cancelled) error = %v, want %v", err, run.ErrStatusConflict)
		}
		assertStatus(t, s, r.ID, run.StatusCancelled)
	})

	t.Run("transition missing run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		for _, id := range []string{uuid.Must(uuid.NewV7()).String(), "abc", ""} {
			err := s.Transition(t.Context(), id, run.StatusQueued, run.StatusRunning)
			if !errors.Is(err, run.ErrNotFound) {
				t.Errorf("Transition(%q) error = %v, want %v", id, err, run.ErrNotFound)
			}
		}
	})

	t.Run("concurrent transitions: exactly one wins", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustCreate(t, s)
		if err := s.Transition(t.Context(), r.ID, run.StatusQueued, run.StatusRunning); err != nil {
			t.Fatalf("Transition(queued -> running) error = %v", err)
		}

		// Worker finishing, user cancelling and reaper timing out at once,
		// several times each. All read "running"; only one may act on it.
		targets := []run.Status{run.StatusSucceeded, run.StatusFailed, run.StatusCancelled, run.StatusTimedOut}
		const n = 20
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				errs[i] = s.Transition(t.Context(), r.ID, run.StatusRunning, targets[i%len(targets)])
			})
		}
		wg.Wait()

		var winners []int
		for i, err := range errs {
			switch {
			case err == nil:
				winners = append(winners, i)
			case !errors.Is(err, run.ErrStatusConflict):
				t.Errorf("call %d (-> %s) error = %v, want nil or %v", i, targets[i%len(targets)], err, run.ErrStatusConflict)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("calls %v succeeded, want exactly one", winners)
		}
		assertStatus(t, s, r.ID, targets[winners[0]%len(targets)])
	})
}

// mustCreate stores a new queued run and returns it.
func mustCreate(t *testing.T, s run.Store) run.Run {
	t.Helper()
	r, err := s.Create(t.Context(), newRun(t))
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	return r
}

// assertStatus fails the test unless the stored run has status want.
func assertStatus(t *testing.T, s run.Store, id string, want run.Status) {
	t.Helper()
	got, err := s.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID(%q) error = %v", id, err)
	}
	if got.Status != want {
		t.Fatalf("GetByID(%q).Status = %s, want %s", id, got.Status, want)
	}
}

// newDelivery returns a pull_request delivery with a fresh ID, so stores
// shared between parallel subtests never see each other's deliveries.
func newDelivery() run.Delivery {
	return run.Delivery{
		ID:     uuid.NewString(),
		Event:  "pull_request",
		Action: "opened",
	}
}

// newRun returns a queued run with a fresh UUIDv7, two queued checks and a
// CreatedAt that survives storage unchanged (microseconds, UTC). The checks
// are listed out of alphabetical order, so a store that sorts them fails.
func newRun(t *testing.T) run.Run {
	t.Helper()
	return run.Run{
		ID:        uuid.Must(uuid.NewV7()).String(),
		Repo:      "acme/app",
		Commit:    "abc",
		Status:    run.StatusQueued,
		CreatedAt: time.Date(2026, 10, 27, 12, 0, 0, 123456000, time.UTC),
		Checks: []run.Check{
			{Name: "test", Status: run.StatusQueued},
			{Name: "lint", Status: run.StatusQueued},
		},
	}
}

// assertSameRun compares runs field by field. CreatedAt must be the same
// instant and in UTC: time.Time == compares the representation, not the
// instant. Checks must be non-nil: nil is JSON null, not [].
func assertSameRun(t *testing.T, op string, got, want run.Run) {
	t.Helper()

	if !got.CreatedAt.Equal(want.CreatedAt) || got.CreatedAt.Location() != time.UTC {
		t.Errorf("%s: CreatedAt = %v, want %v", op, got.CreatedAt, want.CreatedAt)
	}
	if got.Checks == nil {
		t.Errorf("%s: Checks = nil, want non-nil", op)
	}
	if !slices.Equal(got.Checks, want.Checks) {
		t.Errorf("%s: Checks = %+v, want %+v", op, got.Checks, want.Checks)
	}
	// Both compared above. Zeroed, the rest is safe for DeepEqual, which
	// would compare time.Time by representation.
	got.CreatedAt, want.CreatedAt = time.Time{}, time.Time{}
	got.Checks, want.Checks = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: run = %+v, want %+v", op, got, want)
	}
}
