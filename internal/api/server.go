package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

type Server struct {
	store  run.RunStore
	logger *slog.Logger
}

func NewServer(store run.RunStore, logger *slog.Logger) *Server {
	return &Server{store, logger}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /runs", s.createRun)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	time.Sleep(5 * time.Second)
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
