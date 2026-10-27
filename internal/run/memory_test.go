package run_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

func TestMemoryStore_GetByID(t *testing.T) {
	r1 := run.Run{
		ID:        "abc",
		Repo:      "foo",
		Commit:    "bar",
		Status:    run.StatusQueued,
		CreatedAt: time.Now().UTC(),
	}
	r1Updated := run.Run{
		ID:        "abc",
		Repo:      "foo",
		Commit:    "baz",
		Status:    run.StatusQueued,
		CreatedAt: time.Now().UTC(),
	}

	var tests = []struct {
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
				if err := s.Save(context.Background(), r); err != nil {
					t.Fatalf("Save result %s", err)
				}
			}

			got, err := s.GetByID(context.Background(), tt.id)

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Unexpected error %s", err)
			}
			if got != tt.want {
				t.Errorf("Unexpected result %s", got)
			}
		})
	}
}
