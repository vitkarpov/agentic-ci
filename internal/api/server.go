package api

import (
	"log/slog"
	"net/http"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

type Server struct {
	store  run.RunStore
	logger *slog.Logger
	secret []byte
}

func NewServer(store run.RunStore, logger *slog.Logger, secret []byte) *Server {
	return &Server{store: store, logger: logger, secret: secret}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /runs", s.createRun)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	mux.HandleFunc("POST /webhooks/github", s.githubHook)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
