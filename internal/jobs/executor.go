package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/vitkarpov/agentic-ci/internal/dispatch"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Executor executes a run as a Kubernetes Job. It implements
// dispatch.Executor, and only starts the run: it creates the Job and returns
// StatusRunning. The end comes later and elsewhere: the worker reports its
// result to the API, and Watcher finishes runs whose Job ended without one.
type Executor struct {
	Client kubernetes.Interface
	Spec   Spec
	Logger *slog.Logger
}

// Execute creates the Job for r's attempt, or finds the one created before,
// and returns StatusRunning. A Job the cluster rejects as invalid is a
// permanent error: another attempt would be rejected too.
func (e *Executor) Execute(ctx context.Context, r run.Run) (run.Status, error) {
	if _, err := e.create(ctx, r); err != nil {
		if apierrors.IsInvalid(err) {
			err = dispatch.Permanent(err)
		}
		return "", err
	}
	return run.StatusRunning, nil
}

// create creates the Job of r's attempt. If it already exists, from an
// earlier try to execute the same attempt, it returns that one: there's one
// Job per attempt.
func (e *Executor) create(ctx context.Context, r run.Run) (*batchv1.Job, error) {
	jobs := e.Client.BatchV1().Jobs(e.Spec.Namespace)
	job, err := jobs.Create(ctx, e.Spec.Job(r), metav1.CreateOptions{})
	switch {
	case err == nil:
		e.Logger.Info("job created", "run_id", r.ID, "job", job.Name)
		return job, nil
	case apierrors.IsAlreadyExists(err):
		job, err = jobs.Get(ctx, JobName(r.ID, r.Attempt), metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get existing job: %w", err)
		}
		if job.Labels[LabelRunID] != r.ID || job.Labels[LabelAttempt] != strconv.Itoa(r.Attempt) {
			return nil, fmt.Errorf("job %s exists but belongs to run %q attempt %q",
				job.Name, job.Labels[LabelRunID], job.Labels[LabelAttempt])
		}
		e.Logger.Info("job already exists", "run_id", r.ID, "job", job.Name)
		return job, nil
	default:
		return nil, fmt.Errorf("create job: %w", err)
	}
}

// Stop deletes the Jobs of r, a run nobody waits for any more: one per
// attempt up to the one it's on, whichever of them exist. It's what cancelling
// a run does to the cluster. Job names are derived from the run, so there's
// nothing to look up, and a Job that's already gone is no error: Stop can be
// called again.
func (e *Executor) Stop(ctx context.Context, r run.Run) error {
	var errs []error
	for attempt := range r.Attempt + 1 {
		name := JobName(r.ID, attempt)
		deleted, err := deleteJob(ctx, e.Client, e.Spec.Namespace, name)
		if err != nil {
			errs = append(errs, err)
		}
		if deleted {
			e.Logger.Info("job deleted", "run_id", r.ID, "job", name)
		}
	}
	return errors.Join(errs...)
}

// deleteJob deletes a Job and, in the background, its Pod. It reports false
// if there was no such Job.
//
// The propagation policy is spelled out because the default for a Job deleted
// through the API is to orphan: the Job would go and its Pod would run on
// with nothing left to own it or to enforce its deadline (kubectl delete asks
// for background itself, which is why it doesn't look that way from a
// shell). Background, not foreground: the Job is gone at once, which is what
// frees its name and tells the watcher, and the garbage collector then
// deletes the Pod, which gets SIGTERM and its grace period.
func deleteJob(ctx context.Context, c kubernetes.Interface, namespace, name string) (bool, error) {
	err := c.BatchV1().Jobs(namespace).Delete(ctx, name, metav1.DeleteOptions{
		PropagationPolicy: new(metav1.DeletePropagationBackground),
	})
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("delete job %s: %w", name, err)
	}
	return true, nil
}
