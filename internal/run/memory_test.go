package run_test

import (
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/run/runtest"
)

func TestMemoryStore(t *testing.T) {
	runtest.TestStore(t, func(*testing.T) run.Store { return run.NewMemoryStore() })
}
