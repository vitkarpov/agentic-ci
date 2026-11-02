package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

// default checks that newQueuedRun fills in. Later it will come from config or the repo
var defaultChecks = []string{"lint", "test"}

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
		s.logger.Error("create run", "err", err)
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
	return uuid.Must(uuid.NewV7()).String()
}

// newQueuedRun returns a queued run of commit with a fresh ID and the
// default checks, ready to be stored.
func newQueuedRun(repo, commit string) run.Run {
	rn := run.Run{
		ID:        newID(),
		Repo:      repo,
		Commit:    commit,
		Status:    run.StatusQueued,
		CreatedAt: time.Now(),
	}
	for _, name := range defaultChecks {
		rn.Checks = append(rn.Checks, run.Check{Name: name, Status: run.StatusQueued})
	}
	return rn
}

func (s *Server) queueRun(ctx context.Context, repo string, commit string) (run.Run, error) {
	rn := newQueuedRun(repo, commit)
	created, err := s.store.Create(ctx, rn)
	if err != nil {
		return run.Run{}, fmt.Errorf("create run %s: %w", rn.ID, err)
	}
	return created, nil
}
