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
	"github.com/vitkarpov/agentic-ci/internal/worker"
)

// Watcher finishes runs whose Job ended without the worker's report: the
// Job failed (deadline, OOM, the worker crashed), was deleted, or completed
// but the report didn't get through. Normally the report comes first, the
// worker sends it before it exits, and the Watcher finds the run already
// finished and does nothing.
//
// What it makes of a Job decides whether the run is tried again: a Job that
// ran out of time is a timeout, and a worker's verdict is the code's, neither
// is retried. A Job that died, was deleted or left no verdict is an
// infrastructure failure, and the run goes back to the queue, see Store.Fail.
//
// It also cleans up: a Job that still runs for a run that was cancelled, or
// for an attempt the run has left, is deleted. Whoever cancels a run deletes
// its Jobs too, see Executor.Stop, but that can fail, or come before the Job
// exists (a cancel between the claim and the Job's creation). The watcher
// sees every Job sooner or later, so it's what makes sure none is left.
//
// It's an informer on the checks' Jobs: a watch on the API server that
// keeps a local copy of them and calls back on every change. The callbacks
// only queue the Job's name; one goroutine takes names off the queue and
// reconciles: compares the Job with the run and moves the run. A failed
// reconcile goes back to the queue with backoff. It's the Job that's queued,
// not the run: a run has a Job per attempt, and what an old attempt's Job
// does is no news about the attempt that's running.
type Watcher struct {
	Client    kubernetes.Interface
	Namespace string
	Store     run.Store
	Logger    *slog.Logger
	// Retry is the policy infrastructure failures are retried under.
	Retry run.RetryPolicy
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
		if job, ok := obj.(*batchv1.Job); ok {
			if _, _, ok := ParseJobName(job.Name); ok {
				queue.Add(job.Name)
			}
		}
	}
	_, err := informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		// Add also fires for every existing Job on start: Jobs that
		// finished while the control plane was down get reconciled.
		AddFunc: enqueue,
		UpdateFunc: func(old, obj any) {
			// A running Job changes a few times (active, ready): only
			// its end matters. And a resync, which hands over the same
			// object twice: the periodic look at Jobs that should have
			// been deleted and weren't.
			job, ok := obj.(*batchv1.Job)
			if !ok {
				return
			}
			was, _ := old.(*batchv1.Job)
			if finished(job) != "" || (was != nil && was.ResourceVersion == job.ResourceVersion) {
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

// next reconciles one Job name from the queue. It reports false once the queue
// is shut down.
func (w *Watcher) next(ctx context.Context, queue workqueue.TypedRateLimitingInterface[string], lister batchlisters.JobLister) bool {
	name, shutdown := queue.Get()
	if shutdown {
		return false
	}
	defer queue.Done(name)

	err := w.reconcile(ctx, lister, name)
	switch {
	case err == nil:
		queue.Forget(name)
	case queue.NumRequeues(name) < maxRetries:
		w.Logger.Warn("reconcile job, will retry", "job", name, "error", err)
		queue.AddRateLimited(name)
	default:
		w.Logger.Error("reconcile job, giving up", "job", name, "error", err)
		queue.Forget(name)
	}
	return true
}

// reconcile ends the attempt of a run that the Job called name belongs to, if
// the run is still running that attempt and the Job has ended.
func (w *Watcher) reconcile(ctx context.Context, lister batchlisters.JobLister, name string) error {
	id, attempt, ok := ParseJobName(name)
	if !ok {
		return nil
	}
	// The run first: if the worker's report finished it, which is the
	// usual case, there's nothing to look at.
	r, err := w.Store.GetByID(ctx, id)
	if errors.Is(err, run.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	log := w.Logger.With("run_id", id, "job", name, "attempt", attempt)
	// A Job of an attempt the run has left, e.g. kept until its TTL, says
	// nothing about the attempt that's running now.
	if r.Status != run.StatusRunning || r.Attempt != attempt {
		if r.Status == run.StatusCancelled || r.Attempt != attempt {
			return w.stopAbandoned(ctx, log, lister, name)
		}
		return nil
	}

	v, err := w.verdict(ctx, lister, name)
	if err != nil || v.empty() {
		return err
	}

	switch {
	case v.finish != nil:
		v.finish.Attempt = attempt
		err = w.Store.Finish(ctx, id, *v.finish)
	default:
		v.fail.Attempt = attempt
		var got run.Run
		if got, err = w.Store.Fail(ctx, id, *v.fail, w.Retry); err == nil && got.Status == run.StatusQueued {
			log.Warn("run queued again", "class", v.fail.Class, "why", v.why, "next_attempt", got.Attempt)
			return nil
		}
	}
	switch {
	case errors.Is(err, run.ErrStatusConflict):
		// The report, a cancel, or the reaper got there between our read and
		// now.
		log.Info("run finished meanwhile", "error", err)
		return nil
	case err != nil:
		return err
	}
	log.Info("run finished by its job", "why", v.why)
	return nil
}

// stopAbandoned deletes the Job called name if it hasn't finished: its run was
// cancelled or has moved on to another attempt, so nobody will take its
// result, and it would only hold a Pod until its deadline. A finished Job is
// left to its TTL, with its logs.
//
// This can't hit a Job that's still wanted: a Job exists only once its
// attempt was claimed, and a run never comes back to an attempt it has left.
func (w *Watcher) stopAbandoned(ctx context.Context, log *slog.Logger, lister batchlisters.JobLister, name string) error {
	job, err := lister.Jobs(w.Namespace).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if finished(job) != "" || job.DeletionTimestamp != nil {
		return nil
	}
	deleted, err := deleteJob(ctx, w.Client, w.Namespace, name)
	if deleted {
		log.Info("abandoned job deleted")
	}
	return err
}

// verdict is what a Job's end means for its run: exactly one of finish, the
// worker told how the run ended, or fail, the attempt failed without it.
type verdict struct {
	finish *run.Outcome
	fail   *run.Failure
	why    string
}

func (v verdict) empty() bool { return v.finish == nil && v.fail == nil }

// verdict reads the end of the Job called name. The zero verdict means the Job
// is still running.
func (w *Watcher) verdict(ctx context.Context, lister batchlisters.JobLister, name string) (verdict, error) {
	job, err := lister.Jobs(w.Namespace).Get(name)
	if apierrors.IsNotFound(err) {
		// Deleted before it finished: by hand, or by the TTL controller
		// while we were down. Nothing will report on it now.
		return infraFailure("job deleted"), nil
	}
	if err != nil {
		return verdict{}, err
	}

	switch cond := finished(job); cond {
	case batchv1.JobFailed:
		reason := conditionReason(job, cond)
		why := "job failed: " + reason
		if reason == batchv1.JobReasonDeadlineExceeded {
			// A check that ran out of time runs out of time again.
			return verdict{fail: &run.Failure{Class: run.ClassTimeout, Reason: why, Status: run.StatusTimedOut}, why: why}, nil
		}
		return infraFailure(why), nil
	case batchv1.JobComplete:
		// Complete without a report: it didn't get through. The status
		// is in the termination message; the steps are lost.
		msg, err := w.terminationMessage(ctx, job)
		if err != nil {
			return verdict{}, err
		}
		why := "no report, termination message: " + msg
		switch worker.Status(msg) {
		case worker.StatusPassed:
			return verdict{finish: &run.Outcome{Status: run.StatusSucceeded}, why: why}, nil
		case worker.StatusFailed:
			return verdict{finish: &run.Outcome{Status: run.StatusFailed, Class: run.ClassTestFailed}, why: why}, nil
		case worker.StatusTimedOut:
			return verdict{finish: &run.Outcome{Status: run.StatusTimedOut, Class: run.ClassTimeout}, why: why}, nil
		case worker.StatusError:
			// As the API takes the worker's own report of an error.
			return verdict{finish: &run.Outcome{Status: run.StatusFailed, Class: run.ClassInfraError}, why: why}, nil
		}
		// No verdict at all, e.g. the Pod is gone: nobody knows how the
		// checks went, and it isn't the code's fault.
		return infraFailure(why), nil
	}
	return verdict{}, nil
}

// infraFailure is the verdict for an attempt that died without a word.
func infraFailure(why string) verdict {
	return verdict{fail: &run.Failure{Class: run.ClassInfraError, Reason: why, Status: run.StatusFailed}, why: why}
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
