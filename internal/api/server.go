// Package api implements the control plane HTTP API.
package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Server holds the dependencies of the HTTP handlers.
type Server struct {
	store  run.Store
	logger *slog.Logger
	secret []byte
	// runTokenKey checks the tokens of workers' results, see runtoken.
	runTokenKey []byte
	// jobs stops what executes a cancelled run, nil if nothing does.
	jobs JobStopper
}

// JobStopper stops whatever executes a run in the cluster, e.g. deletes its
// Kubernetes Jobs. It's called for runs that were cancelled, and must be safe
// to call again for the same run.
type JobStopper interface {
	Stop(ctx context.Context, r run.Run) error
}

// NewServer returns a Server that keeps runs in store, verifies GitHub
// webhook signatures with secret and workers' result tokens with
// runTokenKey. With an empty runTokenKey no result is accepted. jobs stops
// the Jobs of cancelled runs; nil if runs aren't executed as Jobs.
func NewServer(store run.Store, logger *slog.Logger, secret, runTokenKey []byte, jobs JobStopper) *Server {
	return &Server{store: store, logger: logger, secret: secret, runTokenKey: runTokenKey, jobs: jobs}
}

// Routes returns the handler with all API endpoints registered.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /runs", s.createRun)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	mux.HandleFunc("POST /runs/{id}/result", s.runResult)
	mux.HandleFunc("POST /runs/{id}/cancel", s.cancelRun)
	mux.HandleFunc("POST /webhooks/github", s.githubHook)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
