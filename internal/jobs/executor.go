package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Executor executes a run as a Kubernetes Job and waits for it to finish. It
// implements dispatch.Executor.
//
// Waiting is polling Get for now; day 4 replaces it with an informer and
// the worker reporting its result to the control plane.
type Executor struct {
	Client kubernetes.Interface
	Spec   Spec
	Logger *slog.Logger
	// Poll is how often the Job is checked while it runs.
	Poll time.Duration
}

// Execute creates the Job for r, or finds the one created before, and waits
// until it finishes. The verdict is the worker's status from the Pod's
// termination message: "passed" is StatusSucceeded, anything else, or a Job
// that failed, is StatusFailed.
func (e *Executor) Execute(ctx context.Context, r run.Run) (run.Status, error) {
	job, err := e.create(ctx, r)
	if err != nil {
		return "", err
	}
	log := e.Logger.With("run_id", r.ID, "job", job.Name)

	t := time.NewTicker(e.Poll)
	defer t.Stop()
	for {
		switch cond := finished(job); cond {
		case batchv1.JobComplete:
			return e.verdict(ctx, log, job)
		case batchv1.JobFailed:
			log.Info("job failed", "reason", conditionReason(job, cond))
			return run.StatusFailed, nil
		}

		select {
		case <-ctx.Done():
			return "", context.Cause(ctx)
		case <-t.C:
		}
		job, err = e.Client.BatchV1().Jobs(e.Spec.Namespace).Get(ctx, job.Name, metav1.GetOptions{})
		if err != nil {
			// Deleted by hand or by the TTL controller before we saw it
			// finish: there's nothing left to wait for.
			return "", fmt.Errorf("get job: %w", err)
		}
	}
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

// verdict reads the worker's status from the termination message of the
// Job's Pod. backoffLimit is 0, so a complete Job has one succeeded Pod.
func (e *Executor) verdict(ctx context.Context, log *slog.Logger, job *batchv1.Job) (run.Status, error) {
	pods, err := e.Client.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: batchv1.JobNameLabel + "=" + job.Name,
	})
	if err != nil {
		return "", fmt.Errorf("list pods: %w", err)
	}
	for _, p := range pods.Items {
		if p.Status.Phase != corev1.PodSucceeded {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			if cs.State.Terminated == nil {
				continue
			}
			status := strings.TrimSpace(cs.State.Terminated.Message)
			log.Info("job complete", "pod", p.Name, "worker_status", status)
			if status == "passed" {
				return run.StatusSucceeded, nil
			}
			return run.StatusFailed, nil
		}
	}
	return "", errors.New("job complete but no succeeded pod with a termination message")
}

// finished returns JobComplete or JobFailed if job has that condition true,
// or "" while it runs.
func finished(job *batchv1.Job) batchv1.JobConditionType {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		if c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed {
			return c.Type
		}
	}
	return ""
}

func conditionReason(job *batchv1.Job, t batchv1.JobConditionType) string {
	for _, c := range job.Status.Conditions {
		if c.Type == t {
			return c.Reason
		}
	}
	return ""
}
