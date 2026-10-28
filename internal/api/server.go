// Package api implements the control plane HTTP API.
package api

import (
	"log/slog"
	"net/http"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Server holds the dependencies of the HTTP handlers.
type Server struct {
	store  run.Store
	logger *slog.Logger
	secret []byte
}

// NewServer returns a Server that keeps runs in store and verifies GitHub
// webhook signatures with secret.
func NewServer(store run.Store, logger *slog.Logger, secret []byte) *Server {
	return &Server{store: store, logger: logger, secret: secret}
}

// Routes returns the handler with all API endpoints registered.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /runs", s.createRun)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	mux.HandleFunc("POST /webhooks/github", s.githubHook)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
