// Package pgtest gives each test its own migrated PostgreSQL database, on a
// server it starts in a container on first use.
package pgtest

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/vitkarpov/agentic-ci/migrations"
)

// image matches docker-compose.yml: tests run against the same Postgres.
const image = "postgres:17"

// maxConns caps each test's pool. Tests run in parallel, each with its own
// pool, and together they must stay under the server's max_connections.
const maxConns = 4

// NewPool creates an empty database for t, applies all migrations and
// returns a pool connected to it. The database is dropped when t ends.
//
// A database per test, not one shared by all: a test that claims "the
// oldest queued run" would otherwise take runs of tests running beside it.
func NewPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url, err := serverURL()
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}

	// Unquoted identifiers are lowercase; uuid has only [0-9a-f-].
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	admin(t, url, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		// WITH (FORCE) disconnects anything a failed test left behind.
		admin(t, url, "DROP DATABASE "+name+" WITH (FORCE)")
	})

	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse %s: %v", redact(url), err)
	}
	cfg.ConnConfig.Database = name
	cfg.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("create pool for %s: %v", name, err)
	}
	// Registered after the drop, so it runs before it: cleanups are LIFO.
	t.Cleanup(pool.Close)

	migrate(t, pool)
	return pool
}

// serverURL returns the URL of the test server, starting it on the first
// call. One server per test binary, i.e. per package: starting one takes
// seconds, creating a database on it milliseconds.
//
// The container is never stopped here: there is no hook for "the last test
// of the binary ended" short of TestMain in every package. Ryuk, the reaper
// container testcontainers starts alongside, removes it once the binary
// exits.
var serverURL = sync.OnceValues(func() (string, error) {
	// Not a test's context: the server outlives the test that started it.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, err := postgres.Run(ctx, image,
		postgres.BasicWaitStrategies(),
		// Durability is pointless for a throwaway server, and fsync on
		// every CREATE DATABASE checkpoint is most of a test's setup time.
		testcontainers.WithCmd("postgres",
			"-c", "fsync=off",
			"-c", "synchronous_commit=off",
			"-c", "full_page_writes=off"),
	)
	if err != nil {
		return "", err
	}
	return c.ConnectionString(ctx, "sslmode=disable")
})

// admin runs a statement that can't run in a transaction, like CREATE
// DATABASE, on the database in url.
func admin(t *testing.T, url, sql string) {
	t.Helper()
	// Not t.Context(): it's already cancelled when cleanups run.
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to %s: %v", redact(url), err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func migrate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatalf("goose provider: %v", err)
	}
	if _, err := p.Up(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

// redact drops the password from a connection URL for error messages.
func redact(url string) string {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return "connection URL"
	}
	return fmt.Sprintf("%s@%s:%d/%s", cfg.User, cfg.Host, cfg.Port, cfg.Database)
}
