// Package config loads the service configuration from environment variables.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"
)

// Stores the service can keep runs in, see Config.Store.
const (
	StoreMemory   = "memory"
	StorePostgres = "postgres"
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
}

// Load reads Config from the environment. Unset or empty variables get their
// defaults; an invalid value or a missing required variable is an error.
func Load() (Config, error) {
	cfg := Config{
		Addr:            ":8080",
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 10 * time.Second,
		DispatchWorkers: 1,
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
