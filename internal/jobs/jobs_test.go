package jobs_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/vitkarpov/agentic-ci/internal/jobs"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

const ns = "runs"

func testSpec() jobs.Spec {
	return jobs.Spec{
		Namespace:        ns,
		Image:            "worker:test",
		ServiceAccount:   "worker",
		Timeout:          5 * time.Minute,
		Resources:        jobs.DefaultResources(),
		TTLAfterFinished: 10 * time.Minute,
	}
}

func testRun() run.Run {
	return run.Run{
		ID:     "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b11",
		Repo:   "https://github.com/google/uuid",
		Commit: "0f11ee6918f41a04c201eceeadf612a377bc7fbc",
	}
}

func TestJob(t *testing.T) {
	r := testRun()
	job := testSpec().Job(r)

	if job.Name != "run-"+r.ID || job.Namespace != ns {
		t.Errorf("job %s/%s, want %s/run-%s", job.Namespace, job.Name, ns, r.ID)
	}
	for _, labels := range []map[string]string{job.Labels, job.Spec.Template.Labels} {
		if labels[jobs.LabelRunID] != r.ID {
			t.Errorf("labels %v: no run id", labels)
		}
	}
	if got := *job.Spec.ActiveDeadlineSeconds; got != 330 {
		t.Errorf("activeDeadlineSeconds = %d, want 330: the worker's timeout plus a margin", got)
	}
	if got := *job.Spec.TTLSecondsAfterFinished; got != 600 {
		t.Errorf("ttlSecondsAfterFinished = %d, want 600", got)
	}
	if got := *job.Spec.BackoffLimit; got != 0 {
		t.Errorf("backoffLimit = %d, want 0", got)
	}

	pod := job.Spec.Template.Spec
	if pod.ServiceAccountName != "worker" {
		t.Errorf("serviceAccountName = %q, want worker", pod.ServiceAccountName)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("the service account token is mounted")
	}
	if pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %s, want Never", pod.RestartPolicy)
	}

	c := pod.Containers[0]
	wantArgs := []string{
		"-repo=" + r.Repo,
		"-commit=" + r.Commit,
		"-timeout=5m0s",
		"-status-file=/dev/termination-log",
	}
	if !slices.Equal(c.Args, wantArgs) {
		t.Errorf("args = %q, want %q", c.Args, wantArgs)
	}
	for _, res := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		if _, ok := c.Resources.Requests[res]; !ok {
			t.Errorf("no request for %s", res)
		}
		if _, ok := c.Resources.Limits[res]; !ok {
			t.Errorf("no limit for %s", res)
		}
	}
	if c.SecurityContext.AllowPrivilegeEscalation == nil || *c.SecurityContext.AllowPrivilegeEscalation {
		t.Error("privilege escalation allowed")
	}
	if *pod.SecurityContext.RunAsNonRoot != true {
		t.Error("runAsNonRoot is not set")
	}
}

func TestSpecValidate(t *testing.T) {
	if err := testSpec().Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	for name, mutate := range map[string]func(*jobs.Spec){
		"no namespace":       func(s *jobs.Spec) { s.Namespace = "" },
		"no image":           func(s *jobs.Spec) { s.Image = "" },
		"no service account": func(s *jobs.Spec) { s.ServiceAccount = "" },
		"sub-second timeout": func(s *jobs.Spec) { s.Timeout = time.Millisecond },
		"negative ttl":       func(s *jobs.Spec) { s.TTLAfterFinished = -time.Second },
	} {
		s := testSpec()
		mutate(&s)
		if s.Validate() == nil {
			t.Errorf("%s: Validate() = nil, want error", name)
		}
	}
}

func TestExecute(t *testing.T) {
	tests := []struct {
		name string
		// finish moves the Job to its final state as Kubernetes would.
		finish func(t *testing.T, c *fake.Clientset, job *batchv1.Job)
		want   run.Status
	}{
		{"passed", completeWith("passed"), run.StatusSucceeded},
		{"failed", completeWith("failed"), run.StatusFailed},
		{"no verdict", completeWith(""), run.StatusFailed},
		{"job failed", func(t *testing.T, c *fake.Clientset, job *batchv1.Job) {
			setCondition(t, c, job, batchv1.JobFailed, "DeadlineExceeded")
		}, run.StatusFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := fake.NewClientset()
			e := newExecutor(c)
			r := testRun()

			got := make(chan result, 1)
			go func() {
				s, err := e.Execute(t.Context(), r)
				got <- result{s, err}
			}()

			job := waitJob(t, c, jobs.JobName(r.ID))
			tt.finish(t, c, job)

			res := <-got
			if res.err != nil || res.status != tt.want {
				t.Errorf("Execute() = %q, %v, want %q", res.status, res.err, tt.want)
			}
		})
	}
}

func TestExecuteExistingJob(t *testing.T) {
	// The dispatcher restarted after creating the Job: executing the run
	// again picks up the Job instead of creating a second one.
	c := fake.NewClientset()
	r := testRun()
	job, err := c.BatchV1().Jobs(ns).Create(t.Context(), testSpec().Job(r), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	completeWith("passed")(t, c, job)

	got, err := newExecutor(c).Execute(t.Context(), r)
	if err != nil || got != run.StatusSucceeded {
		t.Fatalf("Execute() = %q, %v, want succeeded", got, err)
	}

	creates := 0
	for _, a := range c.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "jobs" {
			creates++
		}
	}
	// One by the test, one attempt by Execute that got AlreadyExists.
	if creates != 2 {
		t.Errorf("%d job creates, want 2", creates)
	}
	list, err := c.BatchV1().Jobs(ns).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Errorf("%d jobs, want 1", len(list.Items))
	}
}

func TestExecuteContextEnds(t *testing.T) {
	c := fake.NewClientset()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	_, err := newExecutor(c).Execute(ctx, testRun())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Execute() error = %v, want deadline exceeded", err)
	}
}

func TestExecuteJobDeleted(t *testing.T) {
	c := fake.NewClientset()
	r := testRun()
	got := make(chan result, 1)
	go func() {
		s, err := newExecutor(c).Execute(t.Context(), r)
		got <- result{s, err}
	}()

	job := waitJob(t, c, jobs.JobName(r.ID))
	if err := c.BatchV1().Jobs(ns).Delete(t.Context(), job.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if res := <-got; res.err == nil {
		t.Fatalf("Execute() = %q, nil, want error", res.status)
	}
}

type result struct {
	status run.Status
	err    error
}

func newExecutor(c *fake.Clientset) *jobs.Executor {
	return &jobs.Executor{
		Client: c,
		Spec:   testSpec(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Poll:   5 * time.Millisecond,
	}
}

func waitJob(t *testing.T, c *fake.Clientset, name string) *batchv1.Job {
	t.Helper()
	for range 200 {
		job, err := c.BatchV1().Jobs(ns).Get(t.Context(), name, metav1.GetOptions{})
		if err == nil {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s not created", name)
	return nil
}

// completeWith creates the Job's succeeded Pod with message as its
// termination message and marks the Job complete.
func completeWith(message string) func(*testing.T, *fake.Clientset, *batchv1.Job) {
	return func(t *testing.T, c *fake.Clientset, job *batchv1.Job) {
		t.Helper()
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
						ExitCode: 0,
						Message:  message,
					}},
				}},
			},
		}
		if _, err := c.CoreV1().Pods(ns).Create(t.Context(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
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
