package run_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/run/runtest"
)

func TestPostgresStore(t *testing.T) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatalf("Cannot create pool: %s", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(t.Context()); err != nil {
		t.Fatalf("ping %s: %v", url, err)
	}
	runtest.TestStore(t, func(*testing.T) run.Store { return run.NewPostgresStore(pool) })
}
