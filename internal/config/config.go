package config

import (
	"fmt"
	"log/slog"
	"os"
	"time"
)

type Config struct {
	Addr            string
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	WebhookSecret   string
}

func Load() (Config, error) {
	cfg := Config{
		Addr:            ":8080",
		LogLevel:        slog.LevelInfo,
		ShutdownTimeout: 10 * time.Second,
		WebhookSecret:   os.Getenv("GITHUB_WEBHOOK_SECRET"),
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

	return cfg, nil
}
