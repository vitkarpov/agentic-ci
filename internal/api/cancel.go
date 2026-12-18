package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// stopTimeout bounds deleting the Jobs of one cancelled run.
const stopTimeout = 10 * time.Second

// cancelRun cancels a run that hasn't ended, queued or running, and deletes
// its Jobs.
//
//	200  cancelled, by this request or by an earlier one; the run as it is now
//	404  no such run
//	409  the run ended another way first; its status is what counts
//
// It can be repeated: a second cancel answers 200 again and deletes the Jobs
// again, which is how a delete that failed the first time is retried.
func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rn, err := s.store.Cancel(r.Context(), id, run.ReasonCancelled)
	if errors.Is(err, run.ErrStatusConflict) {
		// It has ended. If by a cancel, that's what was asked for.
		var cur run.Run
		if cur, err = s.store.GetByID(r.Context(), id); err == nil && cur.Status != run.StatusCancelled {
			s.writeError(w, http.StatusConflict, "run is already "+string(cur.Status))
			return
		}
		rn = cur
	}
	switch {
	case errors.Is(err, run.ErrNotFound):
		s.writeError(w, http.StatusNotFound, "run not found")
		return
	case err != nil && rn.ID == "":
		s.logger.Error("cancel run", "err", err, "run_id", id)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
		return
	case err != nil:
		// Cancelled, but its checks couldn't be read back: the Jobs still
		// have to go.
		s.logger.Error("cancel run", "err", err, "run_id", id)
	}

	s.logger.Info("run cancelled", "run_id", rn.ID, "reason", rn.Reason)
	s.stopJobs(r.Context(), s.logger, rn)
	s.writeJSON(w, http.StatusOK, rn)
}

// supersede cancels the earlier runs of by's pull request that haven't ended
// and deletes their Jobs: a new push makes their verdict about a commit
// nobody is waiting for. A failure is logged, not returned: by is queued
// either way, and an old run left running only costs its time.
func (s *Server) supersede(ctx context.Context, logger *slog.Logger, by run.Run) {
	cancelled, err := s.store.Supersede(ctx, by)
	if err != nil {
		logger.Error("supersede runs", "err", err, "run_id", by.ID)
	}
	// Some may be cancelled even if err isn't nil, see Store.Supersede.
	for _, old := range cancelled {
		logger.Info("run superseded", "run_id", old.ID, "sha", old.Commit, "by", by.ID, "pr", by.PR)
		s.stopJobs(ctx, logger, old)
	}
}

// stopJobs deletes the Jobs of a cancelled run. A failure is only logged: the
// run is cancelled whatever the cluster says, and the Job watcher deletes
// what's left when it next looks at the Job.
func (s *Server) stopJobs(ctx context.Context, logger *slog.Logger, r run.Run) {
	if s.jobs == nil {
		return
	}
	// The request may be gone before the cluster answers; the Jobs still go.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := s.jobs.Stop(ctx, r); err != nil {
		logger.Warn("stop jobs of a cancelled run", "err", err, "run_id", r.ID)
	}
}
