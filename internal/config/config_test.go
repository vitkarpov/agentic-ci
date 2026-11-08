package config_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/config"
)

func TestConfig(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    config.Config
		wantErr bool
	}{
		{
			name: "defaults",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
			},
			want: config.Config{
				Addr:            ":8080",
				LogLevel:        slog.LevelInfo,
				ShutdownTimeout: 10 * time.Second,
				WebhookSecret:   "secret",
				Store:           config.StoreMemory,
				DispatchWorkers: 1,
			},
		},
		{
			name: "all set",
			env: map[string]string{
				"HTTP_ADDR":             ":8081",
				"LOG_LEVEL":             "debug",
				"SHUTDOWN_TIMEOUT":      "5s",
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "postgres",
				"DATABASE_URL":          "postgres://localhost/db",
				"DISPATCH_WORKERS":      "4",
			},
			want: config.Config{
				Addr:            ":8081",
				LogLevel:        slog.LevelDebug,
				ShutdownTimeout: 5 * time.Second,
				WebhookSecret:   "secret",
				Store:           config.StorePostgres,
				DatabaseURL:     "postgres://localhost/db",
				DispatchWorkers: 4,
			},
		},
		{
			name: "no store",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
			},
			wantErr: true,
		},
		{
			name: "postgres store without database url",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "postgres",
			},
			wantErr: true,
		},
		{
			name: "unknown store",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "Postgres",
			},
			wantErr: true,
		},
		{
			name: "invalid timeout",
			env: map[string]string{
				"HTTP_ADDR":             ":8081",
				"LOG_LEVEL":             "debug",
				"SHUTDOWN_TIMEOUT":      "300",
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
			},
			want:    config.Config{},
			wantErr: true,
		},
		{
			name: "negative timeout",
			env: map[string]string{
				"SHUTDOWN_TIMEOUT":      "-5s",
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
			},
			wantErr: true,
		},
		{
			name: "zero timeout",
			env: map[string]string{
				"SHUTDOWN_TIMEOUT":      "0s",
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
			},
			wantErr: true,
		},
		{
			name: "invalid log level",
			env: map[string]string{
				"HTTP_ADDR":             ":8081",
				"LOG_LEVEL":             "foo",
				"SHUTDOWN_TIMEOUT":      "5s",
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
			},
			want:    config.Config{},
			wantErr: true,
		},
		{
			name: "dispatching disabled",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
				"DISPATCH_WORKERS":      "0",
			},
			want: config.Config{
				Addr:            ":8080",
				LogLevel:        slog.LevelInfo,
				ShutdownTimeout: 10 * time.Second,
				WebhookSecret:   "secret",
				Store:           config.StoreMemory,
			},
		},
		{
			name: "negative dispatch workers",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
				"DISPATCH_WORKERS":      "-1",
			},
			wantErr: true,
		},
		{
			name: "invalid dispatch workers",
			env: map[string]string{
				"GITHUB_WEBHOOK_SECRET": "secret",
				"STORE":                 "memory",
				"DISPATCH_WORKERS":      "two",
			},
			wantErr: true,
		},
		{
			name:    "no webhook secret",
			env:     map[string]string{"STORE": "memory"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"HTTP_ADDR", "LOG_LEVEL", "SHUTDOWN_TIMEOUT", "GITHUB_WEBHOOK_SECRET", "STORE", "DATABASE_URL", "DISPATCH_WORKERS"} {
				t.Setenv(k, "")
			}
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			got, err := config.Load()

			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() = %+v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if got != tt.want {
				t.Errorf("Load() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
