// Control-plane is the agentic-ci API server: it accepts GitHub webhooks and
// manages CI runs. Configuration comes from environment variables, see
// internal/config.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/config"
	"github.com/vitkarpov/agentic-ci/internal/dispatch"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

var version = "dev"

// Dispatching, until runs are executed as Kubernetes Jobs (week 3). The
// lease is far longer than the stub needs; the reaper that acts on expired
// leases comes in week 5.
const (
	dispatchLease = 30 * time.Second
	dispatchPoll  = time.Second
	stubDelay     = 2 * time.Second
)

func main() {
	if err := serve(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	logger = logger.With("version", version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, closeStore, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	// Deferred, so it runs after httpSrv.Shutdown: requests still in flight
	// keep their database until they finish.
	defer closeStore()
	logger.Info("store opened", "store", cfg.Store)

	srv := api.NewServer(store, logger, []byte(cfg.WebhookSecret))
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	logger.Info("listening", "address", cfg.Addr)

	// Dispatchers stop claiming when ctx ends and finish the run in hand.
	// Deferred after closeStore, so they're waited for before the store
	// closes. stop first: if the server fails to listen, nothing else
	// cancels ctx and Wait would block forever.
	var dispatchers sync.WaitGroup
	defer func() {
		stop()
		dispatchers.Wait()
	}()
	for i := range cfg.DispatchWorkers {
		d := &dispatch.Dispatcher{
			Store:    store,
			Executor: dispatch.Stub{Delay: stubDelay},
			Logger:   logger.With("dispatcher", i),
			Lease:    dispatchLease,
			Poll:     dispatchPoll,
		}
		dispatchers.Go(func() { d.Run(ctx) })
	}
	logger.Info("dispatching", "workers", cfg.DispatchWorkers)

	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()

	select {
	case err := <-errCh:
		return fmt.Errorf("listen: %w", err)
	case <-ctx.Done():
	}
	stop()

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	// Here, not only in the defer, so that "stopped" means stopped.
	dispatchers.Wait()
	logger.Info("stopped")
	return nil
}

// openStore returns the store chosen by cfg.Store and a function that
// releases it. For Postgres it checks the connection: pgxpool.New only parses
// the URL and connects lazily, so without Ping a wrong URL or a stopped
// database would only show up on the first request.
func openStore(ctx context.Context, cfg config.Config) (run.Store, func(), error) {
	if cfg.Store != config.StorePostgres {
		return run.NewMemoryStore(), func() {}, nil
	}

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("create postgres pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, nil, fmt.Errorf("ping postgres: %w", err)
	}
	return run.NewPostgresStore(pool), pool.Close, nil
}
