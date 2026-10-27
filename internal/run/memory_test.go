package run_test

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

func TestMemoryStore_GetByID(t *testing.T) {
	createdAt := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	r1 := run.Run{
		ID:        "abc",
		Repo:      "foo",
		Commit:    "bar",
		Status:    run.StatusQueued,
		CreatedAt: createdAt,
	}
	r1Updated := run.Run{
		ID:        "abc",
		Repo:      "foo",
		Commit:    "baz",
		Status:    run.StatusQueued,
		CreatedAt: createdAt,
	}

	tests := []struct {
		name    string
		seed    []run.Run
		id      string
		want    run.Run
		wantErr error
	}{
		{
			name: "existing run",
			seed: []run.Run{r1},
			id:   "abc",
			want: r1,
		},
		{
			name:    "missing run",
			seed:    nil, // nothing saved
			id:      "nope",
			wantErr: run.ErrNotFound,
		},
		{
			name: "overwrite returns latest",
			seed: []run.Run{r1, r1Updated},
			id:   "abc",
			want: r1Updated,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := run.NewMemoryStore()

			for _, r := range tt.seed {
				if err := s.Save(t.Context(), r); err != nil {
					t.Fatalf("Save(%+v) error = %v", r, err)
				}
			}

			got, err := s.GetByID(t.Context(), tt.id)

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("GetByID(%q) error = %v, want %v", tt.id, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("GetByID(%q) = %+v, want %+v", tt.id, got, tt.want)
			}
		})
	}
}

func TestMemoryStore_Concurrent(t *testing.T) {
	s := run.NewMemoryStore()

	const n = 100

	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			id := fmt.Sprintf("run-%d", i)
			err := s.Save(t.Context(), run.Run{
				ID:        id,
				Repo:      "acme/app",
				Commit:    "abc",
				Status:    run.StatusQueued,
				CreatedAt: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Errorf("Save(%q) error = %v", id, err)
				return
			}

			got, err := s.GetByID(t.Context(), id)
			if err != nil {
				t.Errorf("GetByID(%q) error = %v", id, err)
				return
			}
			if got.ID != id {
				t.Errorf("GetByID(%q).ID = %q, want %q", id, got.ID, id)
			}
		})
	}
	wg.Wait()

	// All goroutines are done: back on the test goroutine, so Fatalf is fine.
	for i := range n {
		id := fmt.Sprintf("run-%d", i)
		if _, err := s.GetByID(t.Context(), id); err != nil {
			t.Fatalf("after Wait: GetByID(%q) error = %v", id, err)
		}
	}
}
