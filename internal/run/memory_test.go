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

	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() {
			id := fmt.Sprintf("run-%d", i)
			s.Save(t.Context(), run.Run{
				ID:        id,
				Repo:      "acme/app",
				Commit:    "abc",
				Status:    run.StatusQueued,
				CreatedAt: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC),
			})
			s.GetByID(t.Context(), id)
		})
	}
	wg.Wait()
}
