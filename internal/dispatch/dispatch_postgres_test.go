//go:build integration

package dispatch_test

import (
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/pgtest"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

func TestDispatcherPostgres(t *testing.T) {
	testDispatcher(t, func(t *testing.T) run.Store {
		return run.NewPostgresStore(pgtest.NewPool(t))
	})
}
