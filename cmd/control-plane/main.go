package main

import (
	"log"
	"log/slog"
	"net/http"
	"os"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/config"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

var version = "dev"

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	store := run.NewMemoryStore()
	srv := api.NewServer(store, logger)

	logger.Info("listening", "address", cfg.Addr, "version", version)
	if err := http.ListenAndServe(cfg.Addr, srv.Routes()); err != nil {
		log.Fatal(err)
	}
}
