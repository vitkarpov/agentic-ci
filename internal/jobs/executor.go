package jobs

import (
	"context"
	"fmt"
	"log/slog"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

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

// Execute creates the Job for r, or finds the one created before, and
// returns StatusRunning.
func (e *Executor) Execute(ctx context.Context, r run.Run) (run.Status, error) {
	if _, err := e.create(ctx, r); err != nil {
		return "", err
	}
	return run.StatusRunning, nil
}

// create creates the Job of r. If it already exists, from an earlier attempt
// to execute r, it returns that one: there's one Job per run.
func (e *Executor) create(ctx context.Context, r run.Run) (*batchv1.Job, error) {
	jobs := e.Client.BatchV1().Jobs(e.Spec.Namespace)
	job, err := jobs.Create(ctx, e.Spec.Job(r), metav1.CreateOptions{})
	switch {
	case err == nil:
		e.Logger.Info("job created", "run_id", r.ID, "job", job.Name)
		return job, nil
	case apierrors.IsAlreadyExists(err):
		job, err = jobs.Get(ctx, JobName(r.ID), metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("get existing job: %w", err)
		}
		if job.Labels[LabelRunID] != r.ID {
			return nil, fmt.Errorf("job %s exists but belongs to run %q", job.Name, job.Labels[LabelRunID])
		}
		e.Logger.Info("job already exists", "run_id", r.ID, "job", job.Name)
		return job, nil
	default:
		return nil, fmt.Errorf("create job: %w", err)
	}
}
