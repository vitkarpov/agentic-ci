package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

type createRunRequest struct {
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	var req createRunRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.Repo == "" || req.Commit == "" {
		http.Error(w, "missing repo or commit", http.StatusBadRequest)
		return
	}
	rn := run.Run{ID: newID(), Repo: req.Repo, Commit: req.Commit, Status: run.StatusQueued, CreatedAt: time.Now().UTC()}
	if err := s.store.Save(r.Context(), rn); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(rn); err != nil {
		log.Printf("createRun response: %v", err)
	}
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rn, err := s.store.GetByID(r.Context(), id)

	if errors.Is(err, run.ErrNotFound) {
		w.WriteHeader(http.StatusNotFound)
		return
	} else if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		log.Printf("GetByID response: %v", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(rn); err != nil {
		log.Printf("getRun response: %v", err)
	}
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
