// Package config loads the service configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/runtoken"
)

// Stores the service can keep runs in, see Config.Store.
const (
	StoreMemory   = "memory"
	StorePostgres = "postgres"
)

// Executors runs can be executed by, see Config.Executor.
const (
	ExecutorStub       = "stub"
	ExecutorKubernetes = "kubernetes"
)

// Config is the service configuration.
type Config struct {
	Addr            string        // HTTP_ADDR, default ":8080"
	LogLevel        slog.Level    // LOG_LEVEL, default info
	ShutdownTimeout time.Duration // SHUTDOWN_TIMEOUT, default 10s, must be positive
	WebhookSecret   string        // GITHUB_WEBHOOK_SECRET, required
	Store           string        // STORE, StoreMemory or StorePostgres, required
	DatabaseURL     string        // DATABASE_URL, required if Store is StorePostgres
	DispatchWorkers int           // DISPATCH_WORKERS, default 1, 0 disables dispatching
	Executor        string        // EXECUTOR, ExecutorStub or ExecutorKubernetes, default stub

	// Used if Executor is ExecutorKubernetes. The cluster comes from
	// KUBECONFIG or ~/.kube/config, or the in-cluster config.
	JobNamespace  string        // JOB_NAMESPACE, default "agentic-ci-runs"
	WorkerImage   string        // WORKER_IMAGE, default "localhost:5001/agentic-ci-worker:dev"
	WorkerAccount string        // WORKER_SERVICE_ACCOUNT, default "agentic-ci-worker"
	RunTimeout    time.Duration // RUN_TIMEOUT, default 5m, the worker's -timeout
	JobTTL        time.Duration // JOB_TTL, default 10m, ttlSecondsAfterFinished
	// CONTROL_PLANE_URL, where workers report results, as seen from a Pod.
	// The default is the host of a kind cluster on Docker Desktop, where
	// make run-k8s runs the control plane; in the cluster (week 4), its
	// Service.
	ControlPlaneURL string
	// RUN_TOKEN_KEY signs the run tokens workers report results with, see
	// runtoken. Required with the Kubernetes executor, at least
	// runtoken.MinKeyLen bytes. Without it no result is accepted.
	RunTokenKey string
	// GITHUB_TOKEN publishes run statuses to the PR's commit: a fine-grained
	// token with "Commit statuses: write" on the repos it checks. Empty: no
	// statuses are posted.
	GitHubToken string
	// GITHUB_API_URL, default https://api.github.com.
	GitHubAPI string
}

// Load reads Config from the environment. Unset or empty variables get their
// defaults; an invalid value or a missing required variable is an error.
func Load() (Config, error) {
	cfg := Config{
		Addr:            ":8080",
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 10 * time.Second,
		DispatchWorkers: 1,
		Executor:        ExecutorStub,
		JobNamespace:    "agentic-ci-runs",
		WorkerImage:     "localhost:5001/agentic-ci-worker:dev",
		WorkerAccount:   "agentic-ci-worker",
		RunTimeout:      5 * time.Minute,
		JobTTL:          10 * time.Minute,
		ControlPlaneURL: "http://host.docker.internal:8080",
		RunTokenKey:     os.Getenv("RUN_TOKEN_KEY"),
		GitHubToken:     os.Getenv("GITHUB_TOKEN"),
		GitHubAPI:       "https://api.github.com",
		WebhookSecret:   os.Getenv("GITHUB_WEBHOOK_SECRET"),
		Store:           os.Getenv("STORE"),
		DatabaseURL:     os.Getenv("DATABASE_URL"),
	}

	if cfg.WebhookSecret == "" {
		return Config{}, fmt.Errorf("GITHUB_WEBHOOK_SECRET is empty")
	}

	if v := os.Getenv("HTTP_ADDR"); v != "" {
		cfg.Addr = v
	}

	if v := os.Getenv("LOG_LEVEL"); v != "" {
		var lvl slog.Level
		if err := lvl.UnmarshalText([]byte(v)); err != nil {
			return Config{}, fmt.Errorf("LOG_LEVEL=%q: %w", v, err)
		}
		cfg.LogLevel = lvl
	}

	if v := os.Getenv("SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT=%q: %w", v, err)
		}
		if d <= 0 {
			return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT=%q: must be positive", v)
		}
		cfg.ShutdownTimeout = d
	}

	if v := os.Getenv("DISPATCH_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return Config{}, fmt.Errorf("DISPATCH_WORKERS=%q: %w", v, err)
		}
		if n < 0 {
			return Config{}, fmt.Errorf("DISPATCH_WORKERS=%q: must not be negative", v)
		}
		cfg.DispatchWorkers = n
	}

	if v := os.Getenv("EXECUTOR"); v != "" {
		if v != ExecutorStub && v != ExecutorKubernetes {
			return Config{}, fmt.Errorf("EXECUTOR=%q: want %q or %q", v, ExecutorStub, ExecutorKubernetes)
		}
		cfg.Executor = v
	}
	for name, dst := range map[string]*string{
		"JOB_NAMESPACE":          &cfg.JobNamespace,
		"WORKER_IMAGE":           &cfg.WorkerImage,
		"WORKER_SERVICE_ACCOUNT": &cfg.WorkerAccount,
		"CONTROL_PLANE_URL":      &cfg.ControlPlaneURL,
		"GITHUB_API_URL":         &cfg.GitHubAPI,
	} {
		if v := os.Getenv(name); v != "" {
			*dst = v
		}
	}
	if err := positiveDuration("RUN_TIMEOUT", &cfg.RunTimeout); err != nil {
		return Config{}, err
	}
	if err := positiveDuration("JOB_TTL", &cfg.JobTTL); err != nil {
		return Config{}, err
	}
	// Like the webhook secret: don't put it into the error.
	if cfg.Executor == ExecutorKubernetes && len(cfg.RunTokenKey) < runtoken.MinKeyLen {
		return Config{}, fmt.Errorf("RUN_TOKEN_KEY: required for EXECUTOR=%s, at least %d bytes", ExecutorKubernetes, runtoken.MinKeyLen)
	}

	// No default: a deploy that forgets STORE must not silently keep runs
	// in memory and lose them on restart.
	if cfg.Store != StoreMemory && cfg.Store != StorePostgres {
		return Config{}, fmt.Errorf("STORE=%q: want %q or %q", cfg.Store, StoreMemory, StorePostgres)
	}
	// The URL holds the password: don't put it into the error.
	if cfg.Store == StorePostgres && cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is empty, required for STORE=%s", StorePostgres)
	}

	return cfg, nil
}

// positiveDuration sets *d from the environment variable name, if it's set.
func positiveDuration(name string, d *time.Duration) error {
	v := os.Getenv(name)
	if v == "" {
		return nil
	}
	parsed, err := time.ParseDuration(v)
	if err != nil {
		return fmt.Errorf("%s=%q: %w", name, v, err)
	}
	if parsed <= 0 {
		return fmt.Errorf("%s=%q: must be positive", name, v)
	}
	*d = parsed
	return nil
}
