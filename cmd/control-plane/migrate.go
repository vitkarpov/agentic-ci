package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/vitkarpov/agentic-ci/migrations"
)

// How long migrate waits for the database. In the cluster it starts
// together with Postgres, which needs a few seconds to accept connections;
// failing at once would only put the Pod into CrashLoopBackOff for longer.
const (
	migrateWait = 2 * time.Minute
	migratePoll = 2 * time.Second
)

// migrate applies the embedded migrations to DATABASE_URL: control-plane
// migrate, the init container of the Deployment. Only DATABASE_URL is read:
// the rest of the configuration is the server's business.
func migrate() error {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("version", version, "command", "migrate")
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is empty")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return fmt.Errorf("create postgres pool: %w", err)
	}
	defer pool.Close()
	if err := waitForDB(ctx, pool, logger); err != nil {
		return err
	}

	// Several replicas start at once and each runs its init container: a
	// session advisory lock lets one migrate while the others wait, then
	// find nothing to do.
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("goose locker: %w", err)
	}
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	results, err := p.Up(ctx)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	for _, r := range results {
		logger.Info("applied", "migration", r.Source.Path, "duration", r.Duration.String())
	}
	v, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("database version: %w", err)
	}
	logger.Info("database up to date", "schema_version", v, "applied", len(results))
	return nil
}

func waitForDB(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, migrateWait)
	defer cancel()
	for {
		pingCtx, pingCancel := context.WithTimeout(ctx, migratePoll)
		err := pool.Ping(pingCtx)
		pingCancel()
		if err == nil {
			return nil
		}
		logger.Info("waiting for postgres", "error", err.Error())
		select {
		case <-ctx.Done():
			return fmt.Errorf("postgres not reachable after %s: %w", migrateWait, err)
		case <-time.After(migratePoll):
		}
	}
}
