//go:build integration

package run_test

import (
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/pgtest"
	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/run/runtest"
)

func TestPostgresStore(t *testing.T) {
	runtest.TestStore(t, func(t *testing.T) run.Store {
		return run.NewPostgresStore(pgtest.NewPool(t))
	})
}
