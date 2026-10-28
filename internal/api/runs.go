package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
		s.writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Repo == "" || req.Commit == "" {
		s.writeError(w, http.StatusBadRequest, "missing repo or commit")
		return
	}

	rn, err := s.queueRun(r.Context(), req.Repo, req.Commit)
	if err != nil {
		s.logger.Error("save run", "err", err, "run_id", rn.ID)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	s.writeJSON(w, http.StatusCreated, rn)
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rn, err := s.store.GetByID(r.Context(), id)
	if errors.Is(err, run.ErrNotFound) {
		s.writeError(w, http.StatusNotFound, "run not found")
		return
	}
	if err != nil {
		s.logger.Error("get run", "err", err, "run_id", id)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	s.writeJSON(w, http.StatusOK, rn)
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) queueRun(ctx context.Context, repo string, commit string) (run.Run, error) {
	rn := run.Run{
		ID:        newID(),
		Repo:      repo,
		Commit:    commit,
		Status:    run.StatusQueued,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.store.Save(ctx, rn); err != nil {
		return run.Run{}, fmt.Errorf("save run %s: %w", rn.ID, err)
	}
	return rn, nil
}
