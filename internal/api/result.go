package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/runtoken"
	"github.com/vitkarpov/agentic-ci/internal/worker"
)

// maxResultBytes bounds a worker's report: a few steps with
// worker.DefaultMaxOutput bytes of output each, JSON-escaped, fit with room
// to spare.
const maxResultBytes = 1 << 20

// runResult takes a worker's report of a run it executed: the worker.Result
// JSON it also prints. The run must be running that attempt, named in the
// URL (?attempt=N) and in the token; it moves to its final status with the
// report's steps as its checks.
//
//	204  recorded
//	401  no token, or not this attempt of this run's
//	400  not a worker.Result
//	404  no such run
//	409  the run isn't running: already finished, by an earlier report or by
//	     the Job watcher, or cancelled; or it's on another attempt, the
//	     worker's was given up on. Retrying won't help.
func (s *Server) runResult(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Not a number is as good as no token: nothing to check it against.
	attempt, err := strconv.Atoi(r.URL.Query().Get("attempt"))
	if !ok || err != nil || attempt < 0 || !runtoken.Valid(s.runTokenKey, id, attempt, token) {
		s.writeError(w, http.StatusUnauthorized, "invalid run token")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResultBytes))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "body too large or unreadable")
		return
	}
	var res worker.Result
	if err := json.Unmarshal(body, &res); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	o, err := outcome(res, body, attempt)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	err = s.store.Finish(r.Context(), id, o)
	switch {
	case errors.Is(err, run.ErrNotFound):
		s.writeError(w, http.StatusNotFound, "run not found")
	case errors.Is(err, run.ErrStatusConflict):
		s.logger.Info("result for a run that isn't running", "run_id", id, "err", err)
		s.writeError(w, http.StatusConflict, "run is not running")
	case errors.Is(err, run.ErrDuplicateCheck):
		s.writeError(w, http.StatusBadRequest, "duplicate step name")
	case err != nil:
		s.logger.Error("finish run", "err", err, "run_id", id)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
	default:
		s.logger.Info("run result recorded", "run_id", id, "status", o.Status, "worker_status", res.Status)
		w.WriteHeader(http.StatusNoContent)
	}
}

// outcome maps a worker's report of an attempt to the run's outcome. body is
// the report as sent, stored as is.
func outcome(res worker.Result, body []byte, attempt int) (run.Outcome, error) {
	status, err := runStatus(res.Status)
	if err != nil {
		return run.Outcome{}, err
	}
	o := run.Outcome{Status: status, Class: failureClass(res.Status), Attempt: attempt, Checks: []run.Check{}, Result: body}
	for _, st := range res.Steps {
		cs, err := checkStatus(st.Status)
		if err != nil {
			return run.Outcome{}, fmt.Errorf("step %q: %w", st.Name, err)
		}
		o.Checks = append(o.Checks, run.Check{Name: st.Name, Status: cs})
	}
	return o, nil
}

// failureClass is why a run didn't succeed, going by the worker's status: the
// checks failed or ran out of time, which is the code's doing, or couldn't
// run to the end. A worker's own report is final: an "error" isn't retried,
// whatever its class.
func failureClass(s worker.Status) run.FailureClass {
	switch s {
	case worker.StatusFailed:
		return run.ClassTestFailed
	case worker.StatusTimedOut:
		return run.ClassTimeout
	case worker.StatusError:
		return run.ClassInfraError
	}
	return ""
}

// runStatus is the run's status for the worker's overall status. Only
// "passed" is success. "error" is failed: the checks didn't run to the end,
// which is no success, though not the code's fault; the report says which.
func runStatus(s worker.Status) (run.Status, error) {
	switch s {
	case worker.StatusPassed:
		return run.StatusSucceeded, nil
	case worker.StatusFailed, worker.StatusError:
		return run.StatusFailed, nil
	case worker.StatusTimedOut:
		return run.StatusTimedOut, nil
	}
	return "", fmt.Errorf("unknown status %q", s)
}

// checkStatus is a check's status for a step's. A skipped step is
// cancelled: it never ran, and won't.
func checkStatus(s worker.Status) (run.Status, error) {
	if s == worker.StatusSkipped {
		return run.StatusCancelled, nil
	}
	return runStatus(s)
}
