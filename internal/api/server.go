package api

import (
	"net/http"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

type Server struct {
	store run.RunStore
}

func NewServer(store run.RunStore) *Server {
	return &Server{store}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("POST /runs", s.createRun)
	mux.HandleFunc("GET /runs/{id}", s.getRun)
	return mux
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
