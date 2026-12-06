package jobs_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/vitkarpov/agentic-ci/internal/jobs"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

func TestWatcherFinishesRun(t *testing.T) {
	tests := []struct {
		name string
		// end moves the Job to its final state, as Kubernetes would.
		end  func(t *testing.T, c *fake.Clientset, job *batchv1.Job)
		want run.Status
	}{
		{"deadline", failWith(batchv1.JobReasonDeadlineExceeded), run.StatusTimedOut},
		{"worker exited non-zero", failWith(batchv1.JobReasonBackoffLimitExceeded), run.StatusFailed},
		{"complete, no report, passed", completeWith("passed"), run.StatusSucceeded},
		{"complete, no report, failed", completeWith("failed"), run.StatusFailed},
		{"complete, no report, no message", completeWith(""), run.StatusFailed},
		{"deleted", func(t *testing.T, c *fake.Clientset, job *batchv1.Job) {
			if err := c.BatchV1().Jobs(ns).Delete(t.Context(), job.Name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}, run.StatusFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, s := fake.NewClientset(), run.NewMemoryStore()
			r := runningRun(t, s)
			job := createJob(t, c, r)
			startWatcher(t, c, s)

			// The Job ends after the watcher started: an update event.
			tt.end(t, c, job)
			waitStatus(t, s, r.ID, tt.want)
		})
	}
}

func TestWatcherJobEndedWhileDown(t *testing.T) {
	// The Job failed while the control plane was down: the informer's
	// initial list replays it as an add.
	c, s := fake.NewClientset(), run.NewMemoryStore()
	r := runningRun(t, s)
	failWith(batchv1.JobReasonDeadlineExceeded)(t, c, createJob(t, c, r))

	startWatcher(t, c, s)
	waitStatus(t, s, r.ID, run.StatusTimedOut)
}

func TestWatcherLeavesRun(t *testing.T) {
	c := fake.NewClientset()
	s := &recordingStore{Store: run.NewMemoryStore()}

	// The report came first: the run failed with the worker's steps, then
	// the worker exited 1 (no verdict), and the Job failed.
	reported := runningRun(t, s)
	// Through the wrapped store: the setup isn't a move of the watcher's.
	if err := s.Store.Finish(t.Context(), reported.ID, run.Outcome{Status: run.StatusFailed}); err != nil {
		t.Fatal(err)
	}
	failWith(batchv1.JobReasonBackoffLimitExceeded)(t, c, createJob(t, c, reported))
	// Still running.
	running := runningRun(t, s)
	createJob(t, c, running)

	startWatcher(t, c, s)
	s.waitGet(t, reported.ID)
	s.waitGet(t, running.ID)

	waitStatus(t, s, reported.ID, run.StatusFailed)
	waitStatus(t, s, running.ID, run.StatusRunning)
	if n := s.transitions(); n != 0 {
		t.Errorf("%d moves of a run, want 0", n)
	}
}

// TestWatcherRetries is the day's rule for what a Job's end means: a Job
// that died without a verdict is the infrastructure's doing and the run goes
// back to the queue; a verdict, or a deadline, is the code's, and it stays
// ended.
func TestWatcherRetries(t *testing.T) {
	tests := []struct {
		name        string
		end         func(t *testing.T, c *fake.Clientset, job *batchv1.Job)
		want        run.Status
		wantClass   run.FailureClass
		wantAttempt int
	}{
		{"pod died", failWith(batchv1.JobReasonBackoffLimitExceeded), run.StatusQueued, run.ClassInfraError, 1},
		{"complete, no verdict", completeWith(""), run.StatusQueued, run.ClassInfraError, 1},
		{"deleted", deleteJob, run.StatusQueued, run.ClassInfraError, 1},
		{"deadline", failWith(batchv1.JobReasonDeadlineExceeded), run.StatusTimedOut, run.ClassTimeout, 0},
		{"worker's timeout", completeWith("timed_out"), run.StatusTimedOut, run.ClassTimeout, 0},
		{"tests failed", completeWith("failed"), run.StatusFailed, run.ClassTestFailed, 0},
		{"worker's error", completeWith("error"), run.StatusFailed, run.ClassInfraError, 0},
		{"passed", completeWith("passed"), run.StatusSucceeded, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, s := fake.NewClientset(), run.NewMemoryStore()
			r := runningRun(t, s)
			job := createJob(t, c, r)
			startWatcherWith(t, c, s, retry3)

			tt.end(t, c, job)
			waitStatus(t, s, r.ID, tt.want)
			got, err := s.GetByID(t.Context(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Class != tt.wantClass || got.Attempt != tt.wantAttempt {
				t.Errorf("run = class %q, attempt %d, want %q, %d", got.Class, got.Attempt, tt.wantClass, tt.wantAttempt)
			}
		})
	}
}

// TestWatcherRetryRunsOutOfAttempts follows a run through all its attempts:
// each one's Job dies, each is a Job of its own, and the last failure ends it.
func TestWatcherRetryRunsOutOfAttempts(t *testing.T) {
	c, s := fake.NewClientset(), run.NewMemoryStore()
	r := runningRun(t, s)
	startWatcherWith(t, c, s, retry3)

	for attempt := range retry3.MaxAttempts {
		cur, err := s.GetByID(t.Context(), r.ID)
		if err != nil || cur.Status != run.StatusRunning || cur.Attempt != attempt {
			t.Fatalf("attempt %d: run = %+v, %v, want running", attempt, cur, err)
		}
		job := createJob(t, c, cur)
		if want := jobs.JobName(r.ID, attempt); job.Name != want {
			t.Fatalf("attempt %d: job %s, want %s", attempt, job.Name, want)
		}
		failWith(batchv1.JobReasonBackoffLimitExceeded)(t, c, job)

		if attempt == retry3.MaxAttempts-1 {
			waitStatus(t, s, r.ID, run.StatusFailed)
			break
		}
		waitStatus(t, s, r.ID, run.StatusQueued)
		if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok || l.Run.Attempt != attempt+1 {
			t.Fatalf("Claim() = %+v, %t, %v, want attempt %d", l.Run, ok, err, attempt+1)
		}
	}
	got, err := s.GetByID(t.Context(), r.ID)
	if err != nil || got.Attempt != retry3.MaxAttempts-1 || got.Class != run.ClassInfraError {
		t.Errorf("run = %+v, %v, want failed on the last attempt, infra_error", got, err)
	}
}

// TestWatcherIgnoresPastAttempt: the finished Job of an attempt the run has
// left, which is still there until its TTL, and the attempt that's running
// having no Job yet, must not read as "job deleted" and burn another attempt.
func TestWatcherIgnoresPastAttempt(t *testing.T) {
	c, s := fake.NewClientset(), run.NewMemoryStore()
	r := runningRun(t, s)
	old := createJob(t, c, r)
	if _, err := s.Fail(t.Context(), r.ID, run.Failure{Class: run.ClassInfraError, Status: run.StatusFailed}, retry3); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	failWith(batchv1.JobReasonBackoffLimitExceeded)(t, c, old)

	// A control with a Job that does end, so we know the watcher got
	// through its queue.
	other := runningRun(t, s)
	otherJob := createJob(t, c, other)
	startWatcherWith(t, c, s, retry3)
	failWith(batchv1.JobReasonDeadlineExceeded)(t, c, otherJob)
	waitStatus(t, s, other.ID, run.StatusTimedOut)

	got, err := s.GetByID(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != run.StatusRunning || got.Attempt != 1 {
		t.Errorf("run = %s on attempt %d, want running on attempt 1: the old Job isn't its news", got.Status, got.Attempt)
	}
}

func deleteJob(t *testing.T, c *fake.Clientset, job *batchv1.Job) {
	t.Helper()
	if err := c.BatchV1().Jobs(ns).Delete(t.Context(), job.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
}

// startWatcher runs a Watcher until the test ends. It returns once the
// informer watches: events after that aren't missed. The fake clientset
// drops those between its List and Watch, unlike an API server, which
// resumes the watch from the list's resourceVersion.
func startWatcher(t *testing.T, c *fake.Clientset, s run.Store) {
	t.Helper()
	startWatcherWith(t, c, s, run.RetryPolicy{})
}

// retry3 gives a run three attempts, with no wait between them.
var retry3 = run.RetryPolicy{MaxAttempts: 3}

// startWatcherWith is startWatcher with infrastructure failures retried
// under p.
func startWatcherWith(t *testing.T, c *fake.Clientset, s run.Store, p run.RetryPolicy) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	w := &jobs.Watcher{
		Client:    c,
		Namespace: ns,
		Store:     s,
		Logger:    slog.New(slog.DiscardHandler),
		Retry:     p,
	}
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Watcher.Run() = %v", err)
		}
	})

	for range 400 {
		if slices.ContainsFunc(c.Actions(), func(a k8stesting.Action) bool { return a.GetVerb() == "watch" }) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("watcher didn't start watching")
}

func runningRun(t *testing.T, s run.Store) run.Run {
	t.Helper()
	r := testRun()
	r.ID = uuid.Must(uuid.NewV7()).String()
	r.Status = run.StatusQueued
	r.CreatedAt = time.Now()
	if _, err := s.Create(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	// One run per store at a time is queued: the claim takes this one.
	if l, ok, err := s.Claim(t.Context(), time.Minute); err != nil || !ok || l.Run.ID != r.ID {
		t.Fatalf("Claim() = %+v, %t, %v", l.Run, ok, err)
	}
	return r
}

func createJob(t *testing.T, c *fake.Clientset, r run.Run) *batchv1.Job {
	t.Helper()
	job, err := c.BatchV1().Jobs(ns).Create(t.Context(), testSpec().Job(r), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func waitStatus(t *testing.T, s run.Store, id string, want run.Status) {
	t.Helper()
	var got run.Run
	for range 400 {
		var err error
		if got, err = s.GetByID(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if got.Status == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s is %s, want %s", id, got.Status, want)
}

func failWith(reason string) func(*testing.T, *fake.Clientset, *batchv1.Job) {
	return func(t *testing.T, c *fake.Clientset, job *batchv1.Job) {
		t.Helper()
		setCondition(t, c, job, batchv1.JobFailed, reason)
	}
}

// completeWith creates the Job's succeeded Pod with message as its
// termination message and marks the Job complete. With no message, no Pod:
// it's gone.
func completeWith(message string) func(*testing.T, *fake.Clientset, *batchv1.Job) {
	return func(t *testing.T, c *fake.Clientset, job *batchv1.Job) {
		t.Helper()
		if message != "" {
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      job.Name + "-abcde",
					Namespace: ns,
					Labels:    map[string]string{batchv1.JobNameLabel: job.Name},
				},
				Status: corev1.PodStatus{
					Phase: corev1.PodSucceeded,
					ContainerStatuses: []corev1.ContainerStatus{{
						Name: "worker",
						State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
							Message: message,
						}},
					}},
				},
			}
			if _, err := c.CoreV1().Pods(ns).Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		setCondition(t, c, job, batchv1.JobComplete, "")
	}
}

func setCondition(t *testing.T, c *fake.Clientset, job *batchv1.Job, typ batchv1.JobConditionType, reason string) {
	t.Helper()
	job = job.DeepCopy()
	job.Status.Conditions = append(job.Status.Conditions, batchv1.JobCondition{
		Type:   typ,
		Status: corev1.ConditionTrue,
		Reason: reason,
	})
	if _, err := c.BatchV1().Jobs(ns).UpdateStatus(t.Context(), job, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// recordingStore records which runs were read and counts every call that
// moves a run: Transition, Finish and Fail.
type recordingStore struct {
	run.Store
	mu   sync.Mutex
	gets []string
	n    int
}

func (s *recordingStore) GetByID(ctx context.Context, id string) (run.Run, error) {
	s.mu.Lock()
	s.gets = append(s.gets, id)
	s.mu.Unlock()
	return s.Store.GetByID(ctx, id)
}

func (s *recordingStore) Transition(ctx context.Context, id string, from, to run.Status) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.Store.Transition(ctx, id, from, to)
}

func (s *recordingStore) Finish(ctx context.Context, id string, o run.Outcome) error {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.Store.Finish(ctx, id, o)
}

func (s *recordingStore) Fail(ctx context.Context, id string, f run.Failure, p run.RetryPolicy) (run.Run, error) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return s.Store.Fail(ctx, id, f, p)
}

func (s *recordingStore) transitions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// waitGet waits until the watcher has looked the run up: it has reconciled
// it, or is about to decide.
func (s *recordingStore) waitGet(t *testing.T, id string) {
	t.Helper()
	for range 400 {
		s.mu.Lock()
		seen := slices.Contains(s.gets, id)
		s.mu.Unlock()
		if seen {
			// The decision follows the read; give it a moment.
			time.Sleep(20 * time.Millisecond)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("run %s never reconciled", id)
}
