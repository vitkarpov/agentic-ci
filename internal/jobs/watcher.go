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
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	batchlisters "k8s.io/client-go/listers/batch/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Watcher finishes runs whose Job ended without the worker's report: the
// Job failed (deadline, OOM, the worker crashed), was deleted, or completed
// but the report didn't get through. Normally the report comes first, the
// worker sends it before it exits, and the Watcher finds the run already
// finished and does nothing.
//
// It's an informer on the checks' Jobs: a watch on the API server that
// keeps a local copy of them and calls back on every change. The callbacks
// only queue the run ID; one goroutine takes IDs off the queue and
// reconciles: compares the Job with the run and moves the run. A failed
// reconcile goes back to the queue with backoff.
type Watcher struct {
	Client    kubernetes.Interface
	Namespace string
	Store     run.Store
	Logger    *slog.Logger
	// Resync is how often every Job is queued again, even unchanged: a
	// reconcile that gave up gets another chance. 0 disables it.
	Resync time.Duration
}

// maxRetries is how many times a failing reconcile is retried before the
// run is dropped until the next change of its Job or the next resync.
const maxRetries = 10

// Run watches Jobs until ctx ends. It returns an error only if the informer
// couldn't start.
func (w *Watcher) Run(ctx context.Context) error {
	factory := informers.NewSharedInformerFactoryWithOptions(w.Client, w.Resync,
		informers.WithNamespace(w.Namespace),
		// Only the checks' Jobs: List and Watch filter on the server.
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.LabelSelector = LabelApp + "=" + appName
		}),
	)
	jobs := factory.Batch().V1().Jobs()
	informer := jobs.Informer()

	queue := workqueue.NewTypedRateLimitingQueueWithConfig(
		workqueue.DefaultTypedControllerRateLimiter[string](),
		workqueue.TypedRateLimitingQueueConfig[string]{Name: "jobs"},
	)
	// Several events for one run before it's reconciled are one item: the
	// queue keeps a key once. And a key being reconciled isn't handed to
	// another goroutine; if it's added meanwhile, it comes again after Done.
	enqueue := func(obj any) {
		// A delete missed by the watch (e.g. while reconnecting) comes as
		// a tombstone with the last known Job.
		if tomb, ok := obj.(cache.DeletedFinalStateUnknown); ok {
			obj = tomb.Obj
		}
		if job, ok := obj.(*batchv1.Job); ok && job.Labels[LabelRunID] != "" {
			queue.Add(job.Labels[LabelRunID])
		}
	}
	_, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		// Add also fires for every existing Job on start: Jobs that
		// finished while the control plane was down get reconciled.
		AddFunc: enqueue,
		UpdateFunc: func(_, obj any) {
			// A running Job changes a few times (active, ready): only
			// its end matters.
			if job, ok := obj.(*batchv1.Job); ok && finished(job) != "" {
				enqueue(obj)
			}
		},
		DeleteFunc: enqueue,
	})
	if err != nil {
		return fmt.Errorf("add event handler: %w", err)
	}

	factory.Start(ctx.Done())
	defer factory.Shutdown()
	if !cache.WaitForCacheSync(ctx.Done(), informer.HasSynced) {
		return fmt.Errorf("job informer didn't sync: %w", context.Cause(ctx))
	}
	w.Logger.Info("watching jobs", "namespace", w.Namespace)

	go func() {
		<-ctx.Done()
		queue.ShutDown()
	}()
	for w.next(ctx, queue, jobs.Lister()) {
	}
	return nil
}

// next reconciles one run ID from the queue. It reports false once the queue
// is shut down.
func (w *Watcher) next(ctx context.Context, queue workqueue.TypedRateLimitingInterface[string], lister batchlisters.JobLister) bool {
	id, shutdown := queue.Get()
	if shutdown {
		return false
	}
	defer queue.Done(id)

	err := w.reconcile(ctx, lister, id)
	switch {
	case err == nil:
		queue.Forget(id)
	case queue.NumRequeues(id) < maxRetries:
		w.Logger.Warn("reconcile run, will retry", "run_id", id, "error", err)
		queue.AddRateLimited(id)
	default:
		w.Logger.Error("reconcile run, giving up", "run_id", id, "error", err)
		queue.Forget(id)
	}
	return true
}

// reconcile finishes run id if it's still running and its Job has ended.
func (w *Watcher) reconcile(ctx context.Context, lister batchlisters.JobLister, id string) error {
	// The run first: if the worker's report finished it, which is the
	// usual case, there's nothing to look at.
	r, err := w.Store.GetByID(ctx, id)
	if errors.Is(err, run.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Status != run.StatusRunning {
		return nil
	}

	log := w.Logger.With("run_id", id, "job", JobName(id))
	to, why, err := w.outcome(ctx, lister, id)
	if err != nil || to == "" {
		return err
	}

	err = w.Store.Transition(ctx, id, run.StatusRunning, to)
	switch {
	case errors.Is(err, run.ErrStatusConflict):
		// The report, or a cancel, got there between our read and now.
		log.Info("run finished meanwhile", "error", err)
		return nil
	case err != nil:
		return err
	}
	log.Info("run finished by its job", "status", to, "why", why)
	return nil
}

// outcome is the status of run id according to its Job, and why; "" if the
// Job is still running.
func (w *Watcher) outcome(ctx context.Context, lister batchlisters.JobLister, id string) (run.Status, string, error) {
	job, err := lister.Jobs(w.Namespace).Get(JobName(id))
	if apierrors.IsNotFound(err) {
		// Deleted before it finished: by hand, or by the TTL controller
		// while we were down. Nothing will report on it now.
		return run.StatusFailed, "job deleted", nil
	}
	if err != nil {
		return "", "", err
	}

	switch cond := finished(job); cond {
	case batchv1.JobFailed:
		reason := conditionReason(job, cond)
		if reason == batchv1.JobReasonDeadlineExceeded {
			return run.StatusTimedOut, "job failed: " + reason, nil
		}
		return run.StatusFailed, "job failed: " + reason, nil
	case batchv1.JobComplete:
		// Complete without a report: it didn't get through. The status
		// is in the termination message; the steps are lost.
		status, err := w.terminationMessage(ctx, job)
		if err != nil {
			return "", "", err
		}
		if status == "passed" {
			return run.StatusSucceeded, "no report, termination message: " + status, nil
		}
		return run.StatusFailed, "no report, termination message: " + status, nil
	}
	return "", "", nil
}

// terminationMessage is the worker's status from the termination message of
// the Job's succeeded Pod. backoffLimit is 0, so a complete Job has one.
func (w *Watcher) terminationMessage(ctx context.Context, job *batchv1.Job) (string, error) {
	pods, err := w.Client.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{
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
			if cs.State.Terminated != nil {
				return strings.TrimSpace(cs.State.Terminated.Message), nil
			}
		}
	}
	// The Pod may already be gone. Without a verdict it isn't a success.
	return "", nil
}

// finished returns JobComplete or JobFailed if job has that condition true,
// or "" while it runs. A finished Job also has SuccessCriteriaMet or
// FailureTarget: not the last condition, these two.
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
