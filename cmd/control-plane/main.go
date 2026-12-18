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
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/config"
	"github.com/vitkarpov/agentic-ci/internal/dispatch"
	"github.com/vitkarpov/agentic-ci/internal/jobs"
	"github.com/vitkarpov/agentic-ci/internal/reaper"
	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/status"
)

var version = "dev"

// retryPolicy is how infrastructure failures are retried: three attempts in
// all, waiting a random time up to 10 s before the second and up to 20 s
// before the third (the bound doubles, up to two minutes). A constant, not a
// setting, like reapInterval. A check that failed or timed out is never retried.
var retryPolicy = run.RetryPolicy{MaxAttempts: 3, BaseDelay: 10 * time.Second, MaxDelay: 2 * time.Minute}

// Dispatching.
const (
	dispatchPoll = time.Second
	// How often the reaper looks for runs whose lease expired. The lease is
	// minutes, so a run is timed out seconds after it, not at the very moment.
	reapInterval = 10 * time.Second
	// With the stub, far longer than it needs.
	stubLease = 30 * time.Second
	stubDelay = 2 * time.Second
	// With Jobs, the lease outlives the Job's activeDeadlineSeconds by this
	// much: Kubernetes ends the Job before the run stops being ours, and
	// there's time left for the report or the watcher to finish it.
	jobLeaseMargin = time.Minute
	// How often the watcher looks at every Job again, changed or not.
	jobResync = 5 * time.Minute
)

func main() {
	cmd := serve
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		cmd = migrate
	}
	if err := cmd(); err != nil {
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
	// Every run's status change reaches the PR; a no-op without a token.
	store = status.Store{Store: store, Reporter: &status.Reporter{
		API: cfg.GitHubAPI, Token: cfg.GitHubToken, Logger: logger.With("component", "status"),
	}}
	logger.Info("commit statuses", "enabled", cfg.GitHubToken != "")

	executor, watcher, lease, err := newExecutor(cfg, store, logger)
	if err != nil {
		return err
	}
	// With Jobs, cancelling a run deletes them; the stub has nothing to stop.
	var stopper api.JobStopper
	if je, ok := executor.(*jobs.Executor); ok {
		stopper = je
	}

	srv := api.NewServer(store, logger, []byte(cfg.WebhookSecret), []byte(cfg.RunTokenKey), stopper)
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
	// With Jobs: finishes runs whose Job ended without the worker's report.
	// Waited for like the dispatchers.
	if watcher != nil {
		dispatchers.Go(func() {
			if err := watcher.Run(ctx); err != nil {
				logger.Error("job watcher", "error", err)
			}
		})
	}
	// Times out runs whose lease expired, with either executor. Not tied to
	// DISPATCH_WORKERS: a control plane that only serves the API still cleans
	// up. Waited for like the dispatchers.
	reap := &reaper.Reaper{Store: store, Logger: logger.With("component", "reaper"), Interval: reapInterval, Retry: retryPolicy}
	dispatchers.Go(func() { reap.Run(ctx) })
	for i := range cfg.DispatchWorkers {
		d := &dispatch.Dispatcher{
			Store:    store,
			Executor: executor,
			Logger:   logger.With("dispatcher", i),
			Lease:    lease,
			Poll:     dispatchPoll,
			Retry:    retryPolicy,
		}
		dispatchers.Go(func() { d.Run(ctx) })
	}
	logger.Info("dispatching", "workers", cfg.DispatchWorkers, "executor", cfg.Executor, "lease", lease.String())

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

// newExecutor returns the executor chosen by cfg.Executor, the lease its
// runs need and, for Jobs, the watcher that finishes runs whose Job ended
// without a report.
func newExecutor(cfg config.Config, store run.Store, logger *slog.Logger) (dispatch.Executor, *jobs.Watcher, time.Duration, error) {
	if cfg.Executor != config.ExecutorKubernetes {
		return dispatch.Stub{Delay: stubDelay}, nil, stubLease, nil
	}

	spec := jobs.Spec{
		Namespace:        cfg.JobNamespace,
		Image:            cfg.WorkerImage,
		ServiceAccount:   cfg.WorkerAccount,
		Timeout:          cfg.RunTimeout,
		Resources:        jobs.DefaultResources(),
		TTLAfterFinished: cfg.JobTTL,
		ControlPlaneURL:  cfg.ControlPlaneURL,
		TokenKey:         []byte(cfg.RunTokenKey),
	}
	if err := spec.Validate(); err != nil {
		return nil, nil, 0, fmt.Errorf("job spec: %w", err)
	}

	// KUBECONFIG or ~/.kube/config when run on a laptop, the Pod's service
	// account when run in the cluster (week 4).
	restCfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{},
	).ClientConfig()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("kubernetes config: %w", err)
	}
	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("kubernetes client: %w", err)
	}
	logger.Info("kubernetes executor", "host", restCfg.Host, "namespace", spec.Namespace,
		"image", spec.Image, "control_plane_url", spec.ControlPlaneURL)

	executor := &jobs.Executor{
		Client: client,
		Spec:   spec,
		Logger: logger,
	}
	watcher := &jobs.Watcher{
		Client:    client,
		Namespace: spec.Namespace,
		Store:     store,
		Logger:    logger.With("component", "job-watcher"),
		Resync:    jobResync,
		Retry:     retryPolicy,
	}
	return executor, watcher, spec.ActiveDeadline() + jobLeaseMargin, nil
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
