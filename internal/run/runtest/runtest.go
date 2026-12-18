// Package runtest checks that run.Store implementations meet the contract.
package runtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// TestStore checks that a Store implementation meets the run.Store contract.
// newStore is called once per subtest and must return an empty store of its
// own: subtests run in parallel, and Claim takes whatever run is oldest, so
// with shared state one subtest would claim another's runs.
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

	t.Run("claim from empty queue", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Fatalf("Claim() of empty store = %+v, %t, %v, want false, nil", l, ok, err)
		}

		// Runs that aren't queued aren't in the queue.
		r := mustCreate(t, s)
		if err := s.Transition(t.Context(), r.ID, run.StatusQueued, run.StatusCancelled); err != nil {
			t.Fatalf("Transition(queued -> cancelled) error = %v", err)
		}
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Fatalf("Claim() with only a cancelled run = %+v, %t, %v, want false, nil", l, ok, err)
		}
	})

	t.Run("claim oldest first", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		// Created out of order; two share CreatedAt, so the ID decides.
		// In the past: started_at = now() must not be before created_at.
		base := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
		var want []run.Run
		for _, offset := range []time.Duration{2 * time.Second, 0, time.Second, time.Second} {
			r := newRun(t)
			r.CreatedAt = base.Add(offset)
			want = append(want, mustCreateRun(t, s, r))
		}
		slices.SortFunc(want, func(a, b run.Run) int {
			if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
				return c
			}
			return strings.Compare(a.ID, b.ID)
		})

		for i, w := range want {
			l, ok, err := s.Claim(t.Context(), time.Minute)
			if err != nil || !ok {
				t.Fatalf("Claim() #%d = %t, %v, want true, nil", i, ok, err)
			}
			w.Status = run.StatusRunning
			assertSameRun(t, fmt.Sprintf("Claim() #%d", i), l.Run, w)

			got, err := s.GetByID(t.Context(), w.ID)
			if err != nil {
				t.Fatalf("GetByID(%q) error = %v", w.ID, err)
			}
			assertSameRun(t, fmt.Sprintf("GetByID after Claim() #%d", i), got, w)
		}

		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Fatalf("Claim() after all claimed = %+v, %t, %v, want false, nil", l, ok, err)
		}
	})

	t.Run("claimed run is leased", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustCreate(t, s)

		const d = time.Hour
		before := time.Now()
		l, ok, err := s.Claim(t.Context(), d)
		after := time.Now()
		if err != nil || !ok {
			t.Fatalf("Claim(%s) = %t, %v, want true, nil", d, ok, err)
		}
		if l.Run.ID != r.ID {
			t.Fatalf("Claim(%s).Run.ID = %s, want %s", d, l.Run.ID, r.ID)
		}
		// The store may count from its own clock, a database's, so allow
		// some skew against ours.
		const skew = time.Minute
		if l.Expires.Before(before.Add(d-skew)) || l.Expires.After(after.Add(d+skew)) {
			t.Errorf("Claim(%s).Expires = %v, want %v from now", d, l.Expires, d)
		}
		if l.Expires.Location() != time.UTC {
			t.Errorf("Claim(%s).Expires = %v, want UTC", d, l.Expires)
		}

		// The claimed run is an ordinary running run: the worker finishes
		// it with Transition.
		if err := s.Transition(t.Context(), r.ID, run.StatusRunning, run.StatusSucceeded); err != nil {
			t.Fatalf("Transition(running -> succeeded) of claimed run: error = %v", err)
		}
	})

	t.Run("claim with invalid lease", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustCreate(t, s)

		for _, d := range []time.Duration{0, -time.Second} {
			if _, _, err := s.Claim(t.Context(), d); !errors.Is(err, run.ErrInvalidLease) {
				t.Errorf("Claim(%s) error = %v, want %v", d, err, run.ErrInvalidLease)
			}
		}
		assertStatus(t, s, r.ID, run.StatusQueued)
	})

	t.Run("concurrent claims: no run claimed twice", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		// Workers drain the queue, each claiming until it's empty, so they
		// race for every run, not just the first. Every run must be claimed
		// exactly once.
		const runs, workers = 50, 8
		queued := make(map[string]bool, runs)
		for range runs {
			queued[mustCreate(t, s).ID] = true
		}

		claimed := make([][]string, workers)
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				for {
					l, ok, err := s.Claim(t.Context(), time.Minute)
					if err != nil {
						t.Errorf("worker %d: Claim() error = %v", w, err)
						return
					}
					if !ok {
						return
					}
					claimed[w] = append(claimed[w], l.Run.ID)
				}
			})
		}
		wg.Wait()
		if t.Failed() {
			t.FailNow()
		}

		claimedBy := make(map[string][]int)
		for w, ids := range claimed {
			for _, id := range ids {
				claimedBy[id] = append(claimedBy[id], w)
			}
		}
		for id, who := range claimedBy {
			if !queued[id] {
				t.Errorf("workers %v claimed run %s, which was never queued", who, id)
			}
			if len(who) > 1 {
				t.Errorf("run %s claimed by workers %v, want by one", id, who)
			}
		}
		for id := range queued {
			if len(claimedBy[id]) == 0 {
				t.Errorf("run %s not claimed by any worker", id)
			}
			assertStatus(t, s, id, run.StatusRunning)
		}
	})

	t.Run("finish records the outcome", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		o := run.Outcome{
			Status: run.StatusFailed,
			Checks: []run.Check{
				{Name: "checkout", Status: run.StatusSucceeded},
				{Name: "test", Status: run.StatusFailed},
			},
			Result: json.RawMessage(`{"status":"failed","steps":[{"name":"test","exit_code":1}]}`),
		}

		if err := s.Finish(t.Context(), r.ID, o); err != nil {
			t.Fatalf("Finish(%+v) error = %v", o, err)
		}
		want := r
		want.Status, want.Checks, want.Result = o.Status, o.Checks, o.Result
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID after Finish", got, want)
	})

	t.Run("finish without checks or result keeps the checks", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)

		if err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusTimedOut}); err != nil {
			t.Fatalf("Finish(timed_out) error = %v", err)
		}
		want := r
		want.Status = run.StatusTimedOut
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID after Finish", got, want)
	})

	t.Run("finish only a running run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		finished := mustClaim(t, s)
		queued := mustCreate(t, s)
		if err := s.Finish(t.Context(), finished.ID, run.Outcome{Status: run.StatusSucceeded}); err != nil {
			t.Fatalf("first Finish error = %v", err)
		}

		o := run.Outcome{Status: run.StatusFailed, Checks: []run.Check{}, Result: json.RawMessage(`{}`)}
		for _, tt := range []struct {
			id   string
			want error
			was  run.Status
		}{
			{queued.ID, run.ErrStatusConflict, run.StatusQueued},
			{finished.ID, run.ErrStatusConflict, run.StatusSucceeded},
		} {
			before, err := s.GetByID(t.Context(), tt.id)
			if err != nil {
				t.Fatalf("GetByID(%q) error = %v", tt.id, err)
			}
			if err := s.Finish(t.Context(), tt.id, o); !errors.Is(err, tt.want) {
				t.Errorf("Finish(%s run) error = %v, want %v", tt.was, err, tt.want)
			}
			after, err := s.GetByID(t.Context(), tt.id)
			if err != nil {
				t.Fatalf("GetByID(%q) error = %v", tt.id, err)
			}
			assertSameRun(t, "GetByID after failed Finish", after, before)
		}

		if err := s.Finish(t.Context(), uuid.Must(uuid.NewV7()).String(), o); !errors.Is(err, run.ErrNotFound) {
			t.Errorf("Finish(missing run) error = %v, want %v", err, run.ErrNotFound)
		}
	})

	t.Run("finish with an invalid outcome stores nothing", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)

		for _, tt := range []struct {
			name string
			o    run.Outcome
			want error
		}{
			{"not final", run.Outcome{Status: run.StatusQueued}, run.ErrInvalidTransition},
			{"still running", run.Outcome{Status: run.StatusRunning}, run.ErrInvalidTransition},
			{"duplicate check", run.Outcome{Status: run.StatusFailed, Checks: []run.Check{
				{Name: "test", Status: run.StatusFailed},
				{Name: "test", Status: run.StatusSucceeded},
			}}, run.ErrDuplicateCheck},
			{"invalid json", run.Outcome{Status: run.StatusFailed, Result: json.RawMessage(`{`)}, nil},
		} {
			err := s.Finish(t.Context(), r.ID, tt.o)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Errorf("%s: Finish(%+v) error = %v, want %v", tt.name, tt.o, err, tt.want)
			}
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID after invalid Finish", got, r)
	})

	t.Run("concurrent finishes: one wins", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)

		// The worker's report and the Job watcher racing, as it happens.
		const n = 10
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				errs[i] = s.Finish(t.Context(), r.ID, run.Outcome{
					Status: run.StatusSucceeded,
					Checks: []run.Check{{Name: fmt.Sprintf("check-%d", i), Status: run.StatusSucceeded}},
				})
			})
		}
		wg.Wait()

		winner := -1
		for i, err := range errs {
			switch {
			case err == nil && winner >= 0:
				t.Fatalf("Finish %d and %d both succeeded", winner, i)
			case err == nil:
				winner = i
			case !errors.Is(err, run.ErrStatusConflict):
				t.Errorf("Finish %d error = %v, want nil or %v", i, err, run.ErrStatusConflict)
			}
		}
		if winner < 0 {
			t.Fatal("no Finish succeeded")
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		// Only the winner's checks: the losers changed nothing.
		want := []run.Check{{Name: fmt.Sprintf("check-%d", winner), Status: run.StatusSucceeded}}
		if !slices.Equal(got.Checks, want) {
			t.Errorf("checks = %+v, want the winner's %+v", got.Checks, want)
		}
	})

	t.Run("reap times out expired runs", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		a := mustClaimFor(t, s, shortLease)
		b := mustClaimFor(t, s, shortLease)
		expire()

		reaped, err := s.Reap(t.Context(), noRetry)
		if err != nil {
			t.Fatalf("Reap() error = %v", err)
		}
		if len(reaped) != 2 || reaped[0].ID != a.ID || reaped[1].ID != b.ID {
			t.Fatalf("Reap() = %v, want runs %s and %s, oldest first", ids(reaped), a.ID, b.ID)
		}
		for _, got := range reaped {
			if got.Status != run.StatusTimedOut || got.Reason != run.ReasonLeaseExpired || got.Checks == nil {
				t.Errorf("Reap() run = %+v, want timed_out, reason %q, checks", got, run.ReasonLeaseExpired)
			}
			// What Reap returns is what's stored.
			stored, err := s.GetByID(t.Context(), got.ID)
			if err != nil {
				t.Fatalf("GetByID(%q) error = %v", got.ID, err)
			}
			assertSameRun(t, "GetByID after Reap", stored, got)
		}

		// Done once: the runs are terminal now.
		if again, err := s.Reap(t.Context(), noRetry); err != nil || len(again) != 0 {
			t.Errorf("second Reap() = %v, %v, want no runs", ids(again), err)
		}
	})

	t.Run("reap leaves other runs alone", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		// A control that is reaped, so that nothing passing here is for lack
		// of anything to reap.
		expired := mustClaimFor(t, s, shortLease)
		alive := mustClaimFor(t, s, time.Hour)
		finished := mustClaimFor(t, s, shortLease)
		if err := s.Finish(t.Context(), finished.ID, run.Outcome{Status: run.StatusSucceeded}); err != nil {
			t.Fatalf("Finish() error = %v", err)
		}
		// Started by Transition, not Claim: no lease at all.
		unleased := mustCreate(t, s)
		if err := s.Transition(t.Context(), unleased.ID, run.StatusQueued, run.StatusRunning); err != nil {
			t.Fatalf("Transition(queued -> running) error = %v", err)
		}
		queued := mustCreate(t, s)
		expire()

		reaped, err := s.Reap(t.Context(), noRetry)
		if err != nil {
			t.Fatalf("Reap() error = %v", err)
		}
		if len(reaped) != 1 || reaped[0].ID != expired.ID {
			t.Fatalf("Reap() = %v, want only %s", ids(reaped), expired.ID)
		}
		assertStatus(t, s, alive.ID, run.StatusRunning)
		assertStatus(t, s, finished.ID, run.StatusSucceeded)
		assertStatus(t, s, unleased.ID, run.StatusRunning)
		assertStatus(t, s, queued.ID, run.StatusQueued)
	})

	t.Run("reap with nothing to reap", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		mustCreate(t, s)
		if reaped, err := s.Reap(t.Context(), noRetry); err != nil || len(reaped) != 0 {
			t.Errorf("Reap() = %v, %v, want no runs", ids(reaped), err)
		}
	})

	t.Run("a report after the lease expired still counts until the reaper looks", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		expire()

		// The lease is the reaper's license, not a fence: a worker that
		// reports first, even late, wins.
		if err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded}); err != nil {
			t.Fatalf("Finish() after expiry error = %v", err)
		}
		if reaped, err := s.Reap(t.Context(), noRetry); err != nil || len(reaped) != 0 {
			t.Errorf("Reap() = %v, %v, want no runs", ids(reaped), err)
		}
		assertStatus(t, s, r.ID, run.StatusSucceeded)
	})

	t.Run("a report after the reaper came is a conflict", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		expire()
		if reaped, err := s.Reap(t.Context(), noRetry); err != nil || len(reaped) != 1 {
			t.Fatalf("Reap() = %v, %v, want the run", ids(reaped), err)
		}

		result := json.RawMessage(`{"late":true}`)
		err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded, Result: result})
		if !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("Finish() after Reap error = %v, want %v", err, run.ErrStatusConflict)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		if got.Status != run.StatusTimedOut || got.Result != nil {
			t.Errorf("run = %s with result %s, want timed_out without the late result", got.Status, got.Result)
		}
	})

	t.Run("a requeued run doesn't keep its old lease", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		// Back to the queue and started again without a Claim: whatever lease
		// the first claim left is over, and mustn't time the run out.
		if err := s.Transition(t.Context(), r.ID, run.StatusRunning, run.StatusQueued); err != nil {
			t.Fatalf("Transition(running -> queued) error = %v", err)
		}
		if err := s.Transition(t.Context(), r.ID, run.StatusQueued, run.StatusRunning); err != nil {
			t.Fatalf("Transition(queued -> running) error = %v", err)
		}
		expire()

		if reaped, err := s.Reap(t.Context(), noRetry); err != nil || len(reaped) != 0 {
			t.Errorf("Reap() = %v, %v, want no runs", ids(reaped), err)
		}
		assertStatus(t, s, r.ID, run.StatusRunning)
	})

	t.Run("concurrent reaps and finishes: one wins", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		expire()

		// The reaper (two of them, as with two control planes) racing the
		// worker's report.
		const n = 8
		finishErrs := make([]error, n)
		reapedBy := make([][]run.Run, n)
		reapErrs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				if i%2 == 0 {
					finishErrs[i] = s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded})
				} else {
					reapedBy[i], reapErrs[i] = s.Reap(t.Context(), noRetry)
				}
			})
		}
		wg.Wait()

		wins, finished, reaped := 0, 0, 0
		for i := range n {
			if i%2 == 0 {
				switch {
				case finishErrs[i] == nil:
					wins++
					finished++
				case !errors.Is(finishErrs[i], run.ErrStatusConflict):
					t.Errorf("Finish %d error = %v, want nil or %v", i, finishErrs[i], run.ErrStatusConflict)
				}
				continue
			}
			if reapErrs[i] != nil {
				t.Errorf("Reap %d error = %v", i, reapErrs[i])
			}
			if len(reapedBy[i]) > 0 {
				wins++
				reaped += len(reapedBy[i])
			}
		}
		if wins != 1 {
			t.Fatalf("%d calls moved the run (%d finishes, %d reaped), want exactly 1", wins, finished, reaped)
		}
		want := run.StatusTimedOut
		if finished == 1 {
			want = run.StatusSucceeded
		}
		assertStatus(t, s, r.ID, want)
	})

	t.Run("an infra failure requeues the run for another attempt", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)

		got, err := s.Fail(t.Context(), r.ID, infra(r.Attempt), retry3)
		if err != nil {
			t.Fatalf("Fail() error = %v", err)
		}
		if got.Status != run.StatusQueued || got.Attempt != 1 || got.Class != run.ClassInfraError || got.Reason != "pod evicted" {
			t.Errorf("Fail() = %+v, want queued, attempt 1, infra_error, reason", got)
		}
		stored, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertSameRun(t, "GetByID", stored, got)

		// Next attempt: claimed again, and its lease is its own.
		l, ok, err := s.Claim(t.Context(), time.Minute)
		if err != nil || !ok || l.Run.ID != r.ID || l.Run.Attempt != 1 {
			t.Fatalf("Claim() = %+v, %t, %v, want run %s on attempt 1", l.Run, ok, err, r.ID)
		}
	})

	t.Run("a failure that isn't infra ends the run", func(t *testing.T) {
		t.Parallel()
		for _, f := range []run.Failure{
			{Class: run.ClassTestFailed, Status: run.StatusFailed},
			{Class: run.ClassTimeout, Status: run.StatusTimedOut},
			{Class: run.ClassInfraError, Status: run.StatusFailed, Permanent: true},
		} {
			s := newStore(t)
			r := mustClaim(t, s)
			f.Attempt, f.Reason = r.Attempt, "because"

			got, err := s.Fail(t.Context(), r.ID, f, retry3)
			if err != nil {
				t.Fatalf("Fail(%+v) error = %v", f, err)
			}
			if got.Status != f.Status || got.Attempt != 0 || got.Class != f.Class || got.Reason != "because" {
				t.Errorf("Fail(%+v) = %+v, want %s on attempt 0 with its class and reason", f, got, f.Status)
			}
			if _, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
				t.Errorf("Claim() after Fail(%+v) = %t, %v, want nothing to claim", f, ok, err)
			}
		}
	})

	t.Run("attempts run out", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		for attempt := range retry3.MaxAttempts - 1 {
			got, err := s.Fail(t.Context(), r.ID, infra(attempt), retry3)
			if err != nil || got.Status != run.StatusQueued || got.Attempt != attempt+1 {
				t.Fatalf("Fail(attempt %d) = %+v, %v, want queued on attempt %d", attempt, got, err, attempt+1)
			}
			if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok {
				t.Fatalf("Claim() = %+v, %t, %v, want the requeued run", l.Run, ok, err)
			}
		}
		last := retry3.MaxAttempts - 1
		got, err := s.Fail(t.Context(), r.ID, infra(last), retry3)
		if err != nil {
			t.Fatalf("Fail(last attempt) error = %v", err)
		}
		if got.Status != run.StatusFailed || got.Attempt != last || got.Class != run.ClassInfraError {
			t.Errorf("Fail(last attempt) = %+v, want failed on attempt %d, infra_error", got, last)
		}
	})

	t.Run("the zero policy never retries", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		got, err := s.Fail(t.Context(), r.ID, infra(0), noRetry)
		if err != nil || got.Status != run.StatusFailed {
			t.Fatalf("Fail() = %+v, %v, want failed", got, err)
		}
	})

	t.Run("a requeued run waits out its backoff", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		// The wait is random up to the bound, an hour: it's over in the
		// first second with a chance of 1 in 3600.
		hour := run.RetryPolicy{MaxAttempts: 3, BaseDelay: time.Hour, MaxDelay: time.Hour}
		if _, err := s.Fail(t.Context(), r.ID, infra(0), hour); err != nil {
			t.Fatalf("Fail() error = %v", err)
		}
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Fatalf("Claim() during backoff = %+v, %t, %v, want nothing", l.Run, ok, err)
		}
		assertStatus(t, s, r.ID, run.StatusQueued)

		// Another run isn't held up by it.
		other := mustCreate(t, s)
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok || l.Run.ID != other.ID {
			t.Fatalf("Claim() = %+v, %t, %v, want the other run %s", l.Run, ok, err, other.ID)
		}
	})

	t.Run("fail only the attempt that's running", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		if _, err := s.Fail(t.Context(), r.ID, infra(0), retry3); err != nil {
			t.Fatalf("Fail() error = %v", err)
		}
		// Queued: nothing to fail.
		if _, err := s.Fail(t.Context(), r.ID, infra(1), retry3); !errors.Is(err, run.ErrStatusConflict) {
			t.Errorf("Fail() of a queued run error = %v, want %v", err, run.ErrStatusConflict)
		}
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok {
			t.Fatalf("Claim() = %+v, %t, %v", l.Run, ok, err)
		}
		// Running again, on attempt 1: a failure of attempt 0 is stale.
		_, err := s.Fail(t.Context(), r.ID, infra(0), retry3)
		if !errors.Is(err, run.ErrStatusConflict) {
			t.Errorf("Fail() of a past attempt error = %v, want %v", err, run.ErrStatusConflict)
		}
		assertStatus(t, s, r.ID, run.StatusRunning)

		if _, err := s.Fail(t.Context(), uuid.NewString(), infra(0), retry3); !errors.Is(err, run.ErrNotFound) {
			t.Errorf("Fail() of a missing run error = %v, want %v", err, run.ErrNotFound)
		}
		if _, err := s.Fail(t.Context(), r.ID, run.Failure{Class: "nonsense", Status: run.StatusFailed}, retry3); err == nil {
			t.Error("Fail() with an invalid class error = nil")
		}
		if _, err := s.Fail(t.Context(), r.ID, run.Failure{Attempt: 1, Class: run.ClassInfraError, Status: run.StatusSucceeded}, retry3); err == nil {
			t.Error("Fail() to succeeded error = nil")
		}
	})

	t.Run("a report of a past attempt is a conflict", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		if _, err := s.Fail(t.Context(), r.ID, infra(0), retry3); err != nil {
			t.Fatalf("Fail() error = %v", err)
		}
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok {
			t.Fatalf("Claim() = %+v, %t, %v", l.Run, ok, err)
		}

		err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded, Attempt: 0})
		if !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("Finish() of attempt 0 error = %v, want %v", err, run.ErrStatusConflict)
		}
		assertStatus(t, s, r.ID, run.StatusRunning)
		if err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded, Attempt: 1}); err != nil {
			t.Fatalf("Finish() of attempt 1 error = %v", err)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		// The failure of the earlier attempt is history, not the run's.
		if got.Status != run.StatusSucceeded || got.Class != "" || got.Reason != "" || got.Attempt != 1 {
			t.Errorf("GetByID() = %+v, want succeeded on attempt 1 without class or reason", got)
		}
	})

	t.Run("a run that succeeds on a later attempt keeps no failure", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		if _, err := s.Fail(t.Context(), r.ID, infra(0), retry3); err != nil {
			t.Fatalf("Fail() error = %v", err)
		}
		if _, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok {
			t.Fatalf("Claim() = %t, %v", ok, err)
		}
		if err := s.Transition(t.Context(), r.ID, run.StatusRunning, run.StatusSucceeded); err != nil {
			t.Fatalf("Transition() error = %v", err)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil || got.Class != "" || got.Reason != "" || got.Attempt != 1 {
			t.Errorf("GetByID() = %+v, %v, want succeeded on attempt 1 without class or reason", got, err)
		}
	})

	t.Run("finish records the failure class", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		o := run.Outcome{Status: run.StatusFailed, Class: run.ClassTestFailed}
		if err := s.Finish(t.Context(), r.ID, o); err != nil {
			t.Fatalf("Finish() error = %v", err)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil || got.Class != run.ClassTestFailed {
			t.Fatalf("GetByID() = %+v, %v, want class test_failed", got, err)
		}

		r = mustClaim(t, s)
		err = s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusFailed, Class: "nonsense"})
		if err == nil {
			t.Error("Finish() with an invalid class error = nil")
		}
	})

	t.Run("reap requeues a run that has attempts left", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		expire()

		reaped, err := s.Reap(t.Context(), retry3)
		if err != nil {
			t.Fatalf("Reap() error = %v", err)
		}
		if len(reaped) != 1 {
			t.Fatalf("Reap() = %v, want run %s", ids(reaped), r.ID)
		}
		got := reaped[0]
		if got.Status != run.StatusQueued || got.Attempt != 1 || got.Class != run.ClassInfraError || got.Reason != run.ReasonLeaseExpired {
			t.Errorf("Reap() run = %+v, want queued, attempt 1, infra_error, %q", got, run.ReasonLeaseExpired)
		}
		stored, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertSameRun(t, "GetByID", stored, got)

		// Reaped once: not again, and the next attempt can be claimed.
		if again, err := s.Reap(t.Context(), retry3); err != nil || len(again) != 0 {
			t.Errorf("second Reap() = %v, %v, want nothing", ids(again), err)
		}
		l, ok, err := s.Claim(t.Context(), time.Minute)
		if err != nil || !ok || l.Run.ID != r.ID || l.Run.Attempt != 1 {
			t.Fatalf("Claim() = %+v, %t, %v, want run %s on attempt 1", l.Run, ok, err, r.ID)
		}
	})

	t.Run("reap times out a run that has none left", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		policy := run.RetryPolicy{MaxAttempts: 2}
		expire()
		if reaped, err := s.Reap(t.Context(), policy); err != nil || len(reaped) != 1 || reaped[0].Status != run.StatusQueued {
			t.Fatalf("first Reap() = %+v, %v, want the run requeued", reaped, err)
		}
		// The second attempt is the last.
		l, ok, err := s.Claim(t.Context(), shortLease)
		if err != nil || !ok || l.Run.ID != r.ID {
			t.Fatalf("Claim() = %+v, %t, %v", l.Run, ok, err)
		}
		expire()

		reaped, err := s.Reap(t.Context(), policy)
		if err != nil || len(reaped) != 1 {
			t.Fatalf("second Reap() = %v, %v, want the run", ids(reaped), err)
		}
		if got := reaped[0]; got.Status != run.StatusTimedOut || got.Attempt != 1 || got.Class != run.ClassInfraError {
			t.Errorf("second Reap() run = %+v, want timed_out on attempt 1, infra_error", got)
		}
	})

	t.Run("concurrent fails, reaps and finishes: one wins", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		expire()

		const n = 12
		var wins atomic.Int32
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				var err error
				switch i % 3 {
				case 0:
					_, err = s.Fail(t.Context(), r.ID, infra(0), retry3)
				case 1:
					err = s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded})
				default:
					var reaped []run.Run
					reaped, err = s.Reap(t.Context(), retry3)
					if err == nil && len(reaped) == 0 {
						err = run.ErrStatusConflict
					}
				}
				switch {
				case err == nil:
					wins.Add(1)
				case !errors.Is(err, run.ErrStatusConflict):
					t.Errorf("call %d error = %v, want nil or %v", i, err, run.ErrStatusConflict)
				}
			})
		}
		wg.Wait()
		if got := wins.Load(); got != 1 {
			t.Fatalf("%d calls moved the run, want exactly 1", got)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		// Requeued at most once: a second winner would have bumped it twice.
		if got.Attempt > 1 {
			t.Errorf("attempt = %d, want at most 1", got.Attempt)
		}
	})

	t.Run("the pull request is stored with the run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := newRun(t)
		r.PR = 42

		created := mustCreateRun(t, s, r)
		assertSameRun(t, "Create", created, r)
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", r.ID, err)
		}
		assertSameRun(t, "GetByID", got, r)
	})

	t.Run("cancel a queued run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustCreate(t, s)

		got, err := s.Cancel(t.Context(), r.ID, run.ReasonCancelled)
		if err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		want := r
		want.Status, want.Reason = run.StatusCancelled, run.ReasonCancelled
		assertSameRun(t, "Cancel", got, want)
		stored, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertSameRun(t, "GetByID", stored, want)

		// It's out of the queue.
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Fatalf("Claim() = %+v, %t, %v, want no run", l.Run, ok, err)
		}
	})

	t.Run("cancel a running run", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)

		got, err := s.Cancel(t.Context(), r.ID, run.ReasonCancelled)
		if err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		if got.Status != run.StatusCancelled || got.Reason != run.ReasonCancelled || got.Attempt != 0 {
			t.Fatalf("Cancel() = %+v, want cancelled on attempt 0", got)
		}

		// Its lease went with it: the reaper has nothing to requeue.
		expire()
		if reaped, err := s.Reap(t.Context(), retry3); err != nil || len(reaped) != 0 {
			t.Fatalf("Reap() = %v, %v, want none", ids(reaped), err)
		}
		// And its worker's report comes too late.
		if err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded}); !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("Finish() after Cancel error = %v, want %v", err, run.ErrStatusConflict)
		}
		if _, err := s.Fail(t.Context(), r.ID, infra(0), retry3); !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("Fail() after Cancel error = %v, want %v", err, run.ErrStatusConflict)
		}
		assertStatus(t, s, r.ID, run.StatusCancelled)
	})

	t.Run("cancel a run waiting for its next attempt", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaim(t, s)
		// Queued again, with a backoff to wait out.
		slow := run.RetryPolicy{MaxAttempts: 3, BaseDelay: time.Hour, MaxDelay: time.Hour}
		if _, err := s.Fail(t.Context(), r.ID, infra(0), slow); err != nil {
			t.Fatalf("Fail() error = %v", err)
		}

		got, err := s.Cancel(t.Context(), r.ID, run.ReasonCancelled)
		if err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		// The attempt tells whose Jobs to delete; the failure of the attempt
		// before isn't how the run ended.
		if got.Status != run.StatusCancelled || got.Attempt != 1 || got.Class != "" || got.Reason != run.ReasonCancelled {
			t.Fatalf("Cancel() = %+v, want cancelled on attempt 1, no class", got)
		}
	})

	t.Run("cancel only a run that hasn't ended", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)

		if _, err := s.Cancel(t.Context(), uuid.NewString(), run.ReasonCancelled); !errors.Is(err, run.ErrNotFound) {
			t.Fatalf("Cancel(missing) error = %v, want %v", err, run.ErrNotFound)
		}
		if _, err := s.Cancel(t.Context(), "not-a-uuid", run.ReasonCancelled); !errors.Is(err, run.ErrNotFound) {
			t.Fatalf("Cancel(malformed) error = %v, want %v", err, run.ErrNotFound)
		}

		r := mustClaim(t, s)
		result := json.RawMessage(`{"status":"passed"}`)
		if err := s.Finish(t.Context(), r.ID, run.Outcome{Status: run.StatusSucceeded, Result: result}); err != nil {
			t.Fatalf("Finish() error = %v", err)
		}
		if _, err := s.Cancel(t.Context(), r.ID, run.ReasonCancelled); !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("Cancel(finished) error = %v, want %v", err, run.ErrStatusConflict)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if got.Status != run.StatusSucceeded || got.Reason != "" || !sameJSON(got.Result, result) {
			t.Fatalf("after a refused Cancel: run = %+v, want succeeded, untouched", got)
		}

		// Cancelled twice: the first wins, the second changes nothing.
		c := mustCreate(t, s)
		if _, err := s.Cancel(t.Context(), c.ID, "first"); err != nil {
			t.Fatalf("Cancel() error = %v", err)
		}
		if _, err := s.Cancel(t.Context(), c.ID, "second"); !errors.Is(err, run.ErrStatusConflict) {
			t.Fatalf("second Cancel() error = %v, want %v", err, run.ErrStatusConflict)
		}
		if got, _ := s.GetByID(t.Context(), c.ID); got.Reason != "first" {
			t.Fatalf("after two Cancels: reason = %q, want %q", got.Reason, "first")
		}
	})

	// The race of the day: a cancel arrives as the run ends. Whoever is
	// first decides how the run ended, and all of it: a run that's cancelled
	// has no report, a run that reported isn't cancelled.
	t.Run("concurrent cancel and finish: one wins", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		result := json.RawMessage(`{"status":"failed"}`)
		reported := []run.Check{{Name: "test", Status: run.StatusFailed}}

		for round := range 20 {
			r := mustClaim(t, s)
			const n = 6
			var cancels, finishes atomic.Int32
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					<-start
					var err error
					won := &cancels
					if i%2 == 0 {
						_, err = s.Cancel(t.Context(), r.ID, run.ReasonCancelled)
					} else {
						won = &finishes
						err = s.Finish(t.Context(), r.ID, run.Outcome{
							Status: run.StatusFailed, Class: run.ClassTestFailed, Checks: reported, Result: result,
						})
					}
					switch {
					case err == nil:
						won.Add(1)
					case !errors.Is(err, run.ErrStatusConflict):
						t.Errorf("round %d, call %d error = %v, want nil or %v", round, i, err, run.ErrStatusConflict)
					}
				})
			}
			close(start)
			wg.Wait()

			if c, f := cancels.Load(), finishes.Load(); c+f != 1 {
				t.Fatalf("round %d: %d cancels and %d finishes ended the run, want exactly 1 call", round, c, f)
			}
			got, err := s.GetByID(t.Context(), r.ID)
			if err != nil {
				t.Fatalf("GetByID() error = %v", err)
			}
			if cancels.Load() == 1 {
				if got.Status != run.StatusCancelled || got.Reason != run.ReasonCancelled || got.Class != "" ||
					got.Result != nil || !slices.Equal(got.Checks, r.Checks) {
					t.Fatalf("round %d: cancel won, run = %+v, want cancelled with nothing of the report", round, got)
				}
			} else {
				if got.Status != run.StatusFailed || got.Reason != "" || got.Class != run.ClassTestFailed ||
					!sameJSON(got.Result, result) || !slices.Equal(got.Checks, reported) {
					t.Fatalf("round %d: finish won, run = %+v, want failed with the whole report", round, got)
				}
			}
		}
	})

	t.Run("concurrent cancels, fails and reaps: the run ends cancelled, requeued at most once", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		r := mustClaimFor(t, s, shortLease)
		expire()

		const n = 12
		var cancels atomic.Int32
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				var err error
				switch i % 3 {
				case 0:
					if _, err = s.Cancel(t.Context(), r.ID, run.ReasonCancelled); err == nil {
						cancels.Add(1)
					}
				case 1:
					_, err = s.Fail(t.Context(), r.ID, infra(0), retry3)
				default:
					_, err = s.Reap(t.Context(), retry3)
				}
				if err != nil && !errors.Is(err, run.ErrStatusConflict) {
					t.Errorf("call %d error = %v, want nil or %v", i, err, run.ErrStatusConflict)
				}
			})
		}
		wg.Wait()

		// A requeue doesn't end the run, so a cancel always gets through,
		// before it or after, and only one does.
		if got := cancels.Load(); got != 1 {
			t.Fatalf("%d cancels ended the run, want exactly 1", got)
		}
		got, err := s.GetByID(t.Context(), r.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if got.Status != run.StatusCancelled || got.Attempt > 1 {
			t.Fatalf("run = %s on attempt %d, want cancelled on attempt 0 or 1", got.Status, got.Attempt)
		}
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || ok {
			t.Fatalf("Claim() = %+v, %t, %v, want no run", l.Run, ok, err)
		}
	})

	t.Run("supersede cancels the older runs of the pull request", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		at := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
		// add stores a run of a pull request created i seconds in.
		add := func(repo string, pr, i int) run.Run {
			r := newRun(t)
			r.Repo, r.PR, r.CreatedAt = repo, pr, at.Add(time.Duration(i)*time.Second)
			return mustCreateRun(t, s, r)
		}

		running := add("acme/app", 7, 0)
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok || l.Run.ID != running.ID {
			t.Fatalf("Claim() = %+v, %t, %v, want run %s", l.Run, ok, err, running.ID)
		}
		queued := add("acme/app", 7, 1)
		ended := add("acme/app", 7, 2)
		if err := s.Transition(t.Context(), ended.ID, run.StatusQueued, run.StatusFailed); err != nil {
			t.Fatalf("Transition() error = %v", err)
		}
		otherPR := add("acme/app", 8, 3)
		otherRepo := add("acme/lib", 7, 4)
		noPR := add("acme/app", 0, 5)
		by := add("acme/app", 7, 6)
		newer := add("acme/app", 7, 7)

		got, err := s.Supersede(t.Context(), by)
		if err != nil {
			t.Fatalf("Supersede() error = %v", err)
		}
		if want := []string{running.ID, queued.ID}; !slices.Equal(ids(got), want) {
			t.Fatalf("Supersede() = %v, want %v, oldest first", ids(got), want)
		}
		for _, r := range got {
			if r.Status != run.StatusCancelled || r.Reason != run.SupersededBy(by.ID) || r.Checks == nil {
				t.Errorf("superseded run = %+v, want cancelled, reason %q, with its checks", r, run.SupersededBy(by.ID))
			}
		}
		assertStatus(t, s, running.ID, run.StatusCancelled)
		assertStatus(t, s, queued.ID, run.StatusCancelled)
		assertStatus(t, s, ended.ID, run.StatusFailed)
		for _, r := range []run.Run{otherPR, otherRepo, noPR, by, newer} {
			assertStatus(t, s, r.ID, run.StatusQueued)
		}

		// Again, e.g. for a redelivery: nothing left to cancel.
		if again, err := s.Supersede(t.Context(), by); err != nil || len(again) != 0 {
			t.Fatalf("second Supersede() = %v, %v, want none", ids(again), err)
		}
		// A run of no pull request supersedes nothing, not even its like.
		later := add("acme/app", 0, 8)
		if none, err := s.Supersede(t.Context(), later); err != nil || len(none) != 0 {
			t.Fatalf("Supersede(no PR) = %v, %v, want none", ids(none), err)
		}
		assertStatus(t, s, noPR.ID, run.StatusQueued)
	})

	t.Run("a run doesn't supersede itself", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		// by as the caller made it, with nanoseconds: the stored copy is cut
		// to microseconds and so a little older.
		by := newRun(t)
		by.PR = 7
		by.CreatedAt = by.CreatedAt.Add(789 * time.Nanosecond)
		mustCreateRun(t, s, by)

		if got, err := s.Supersede(t.Context(), by); err != nil || len(got) != 0 {
			t.Fatalf("Supersede() = %v, %v, want none", ids(got), err)
		}
		assertStatus(t, s, by.ID, run.StatusQueued)
	})

	t.Run("runs created in the same instant supersede by id", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		first, second := newRun(t), newRun(t)
		if first.ID > second.ID {
			first, second = second, first
		}
		first.PR, second.PR = 7, 7
		mustCreateRun(t, s, first)
		mustCreateRun(t, s, second)

		if got, err := s.Supersede(t.Context(), first); err != nil || len(got) != 0 {
			t.Fatalf("Supersede(first) = %v, %v, want none", ids(got), err)
		}
		if got, err := s.Supersede(t.Context(), second); err != nil || !slices.Equal(ids(got), []string{first.ID}) {
			t.Fatalf("Supersede(second) = %v, %v, want %s", ids(got), err, first.ID)
		}
	})
}

// noRetry is the zero policy: no run is tried twice.
var noRetry run.RetryPolicy

// retry3 gives a run three attempts, with no wait between them.
var retry3 = run.RetryPolicy{MaxAttempts: 3}

// infra is an infrastructure failure of attempt, ending in failed if it
// isn't retried.
func infra(attempt int) run.Failure {
	return run.Failure{Attempt: attempt, Class: run.ClassInfraError, Reason: "pod evicted", Status: run.StatusFailed}
}

// shortLease is a lease that's over by the time expire returns.
const shortLease = time.Millisecond

// expire waits until leases of shortLease are over, on the clock of a
// database too, which may run a little behind ours.
func expire() { time.Sleep(100 * time.Millisecond) }

// mustClaimFor stores a new run and claims it for d. Like mustClaim, it needs
// a store of the subtest's own, and it takes the oldest queued run.
func mustClaimFor(t *testing.T, s run.Store, d time.Duration) run.Run {
	t.Helper()
	r := mustCreate(t, s)
	l, ok, err := s.Claim(t.Context(), d)
	if err != nil || !ok || l.Run.ID != r.ID {
		t.Fatalf("Claim(%s) = %+v, %t, %v, want run %s", d, l.Run, ok, err, r.ID)
	}
	return l.Run
}

// ids returns the IDs of runs, for messages.
func ids(runs []run.Run) []string {
	out := make([]string, len(runs))
	for i, r := range runs {
		out[i] = r.ID
	}
	return out
}

// mustClaim stores a new run and claims it: the run is running, as Finish
// needs. Each subtest has its own store, so the claim takes this run.
func mustClaim(t *testing.T, s run.Store) run.Run {
	t.Helper()
	r := mustCreate(t, s)
	l, ok, err := s.Claim(t.Context(), time.Minute)
	if err != nil || !ok || l.Run.ID != r.ID {
		t.Fatalf("Claim() = %+v, %t, %v, want run %s", l.Run, ok, err, r.ID)
	}
	return l.Run
}

// mustCreate stores a new queued run and returns it.
func mustCreate(t *testing.T, s run.Store) run.Run {
	t.Helper()
	return mustCreateRun(t, s, newRun(t))
}

// mustCreateRun stores r and returns it as stored.
func mustCreateRun(t *testing.T, s run.Store, r run.Run) run.Run {
	t.Helper()
	created, err := s.Create(t.Context(), r)
	if err != nil {
		t.Fatalf("Create(%+v) error = %v", r, err)
	}
	return created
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
	if !sameJSON(got.Result, want.Result) {
		t.Errorf("%s: Result = %s, want %s", op, got.Result, want.Result)
	}
	// All compared above. Zeroed, the rest is safe for DeepEqual, which
	// would compare time.Time by representation and JSON by bytes.
	got.CreatedAt, want.CreatedAt = time.Time{}, time.Time{}
	got.Checks, want.Checks = nil, nil
	got.Result, want.Result = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: run = %+v, want %+v", op, got, want)
	}
}

// sameJSON reports whether a and b are both nil or the same JSON value: jsonb
// reorders keys and drops whitespace.
func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}
