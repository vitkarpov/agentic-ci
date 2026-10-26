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
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Repo == "" || req.Commit == "" {
		writeError(w, http.StatusBadRequest, "missing repo or commit")
		return
	}

	rn := run.Run{
		ID:        newID(),
		Repo:      req.Repo,
		Commit:    req.Commit,
		Status:    run.StatusQueued,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.store.Save(r.Context(), rn); err != nil {
		log.Printf("save response: %v", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	writeJSON(w, http.StatusCreated, rn)
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rn, err := s.store.GetByID(r.Context(), id)
	if errors.Is(err, run.ErrNotFound) {
		writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		log.Printf("GetByID response: %v", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	writeJSON(w, http.StatusOK, rn)
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}
