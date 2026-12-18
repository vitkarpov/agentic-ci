package jobs_test

import (
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/vitkarpov/agentic-ci/internal/dispatch"
	"github.com/vitkarpov/agentic-ci/internal/jobs"
	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/runtoken"
	"github.com/vitkarpov/agentic-ci/internal/worker"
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
		ControlPlaneURL:  "http://cp:8080/",
		TokenKey:         []byte("0123456789abcdef"),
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
		"-result-url=http://cp:8080/runs/" + r.ID + "/result?attempt=0",
	}
	if !slices.Equal(c.Args, wantArgs) {
		t.Errorf("args = %q, want %q", c.Args, wantArgs)
	}
	wantEnv := []corev1.EnvVar{{Name: worker.TokenEnv, Value: runtoken.New(testSpec().TokenKey, r.ID, 0)}}
	if !slices.Equal(c.Env, wantEnv) {
		t.Errorf("env = %+v, want only the run token %+v", c.Env, wantEnv)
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
		"no token key":       func(s *jobs.Spec) { s.TokenKey = nil },
		"short token key":    func(s *jobs.Spec) { s.TokenKey = []byte("short") },
		"no url":             func(s *jobs.Spec) { s.ControlPlaneURL = "" },
		"url without scheme": func(s *jobs.Spec) { s.ControlPlaneURL = "cp:8080" },
	} {
		s := testSpec()
		mutate(&s)
		if s.Validate() == nil {
			t.Errorf("%s: Validate() = nil, want error", name)
		}
	}
}

func TestExecute(t *testing.T) {
	c := fake.NewClientset()
	r := testRun()

	// Starts the run and returns: the Job is created, nothing waits for it.
	got, err := newExecutor(c).Execute(t.Context(), r)
	if err != nil || got != run.StatusRunning {
		t.Fatalf("Execute() = %q, %v, want running, nil", got, err)
	}
	job, err := c.BatchV1().Jobs(ns).Get(t.Context(), jobs.JobName(r.ID, 0), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get job: %v", err)
	}
	if job.Labels[jobs.LabelRunID] != r.ID {
		t.Errorf("job labels = %v, want run id %s", job.Labels, r.ID)
	}
}

func TestExecuteExistingJob(t *testing.T) {
	// The dispatcher restarted after creating the Job: executing the run
	// again picks up the Job instead of creating a second one.
	c := fake.NewClientset()
	r := testRun()
	if _, err := c.BatchV1().Jobs(ns).Create(t.Context(), testSpec().Job(r), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	got, err := newExecutor(c).Execute(t.Context(), r)
	if err != nil || got != run.StatusRunning {
		t.Fatalf("Execute() = %q, %v, want running, nil", got, err)
	}
	list, err := c.BatchV1().Jobs(ns).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Errorf("%d jobs, want 1", len(list.Items))
	}
}

func TestExecuteForeignJob(t *testing.T) {
	// A Job with our name but another run's label isn't ours to adopt.
	c := fake.NewClientset()
	r := testRun()
	job := testSpec().Job(r)
	job.Labels[jobs.LabelRunID] = "someone-else"
	if _, err := c.BatchV1().Jobs(ns).Create(t.Context(), job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := newExecutor(c).Execute(t.Context(), r); err == nil {
		t.Fatalf("Execute() = %q, nil, want error", got)
	}
}

func TestExecuteRetryGetsItsOwnJob(t *testing.T) {
	// The first attempt's Job is finished and still there. The run is queued
	// again: its second attempt must get a Job of its own, not run on the
	// finished one, and with a token the first attempt's worker can't use.
	c := fake.NewClientset()
	r := testRun()
	if _, err := newExecutor(c).Execute(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	r.Attempt = 1
	if got, err := newExecutor(c).Execute(t.Context(), r); err != nil || got != run.StatusRunning {
		t.Fatalf("Execute() attempt 1 = %q, %v, want running, nil", got, err)
	}

	list, err := c.BatchV1().Jobs(ns).List(t.Context(), metav1.ListOptions{})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("jobs = %d, %v, want 2", len(list.Items), err)
	}
	job, err := c.BatchV1().Jobs(ns).Get(t.Context(), jobs.JobName(r.ID, 1), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get job of attempt 1: %v", err)
	}
	if job.Labels[jobs.LabelAttempt] != "1" {
		t.Errorf("attempt label = %q, want 1", job.Labels[jobs.LabelAttempt])
	}
	c0 := job.Spec.Template.Spec.Containers[0]
	if want := runtoken.New(testSpec().TokenKey, r.ID, 1); c0.Env[0].Value != want {
		t.Errorf("token = %q, want the token of attempt 1", c0.Env[0].Value)
	}
	if want := "-result-url=http://cp:8080/runs/" + r.ID + "/result?attempt=1"; !slices.Contains(c0.Args, want) {
		t.Errorf("args = %q, want %q", c0.Args, want)
	}
}

func TestExecuteInvalidJobIsPermanent(t *testing.T) {
	c := fake.NewClientset()
	c.PrependReactor("create", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInvalid(schema.GroupKind{Group: "batch", Kind: "Job"}, "x", nil)
	})
	_, err := newExecutor(c).Execute(t.Context(), testRun())
	if err == nil || !dispatch.IsPermanent(err) {
		t.Fatalf("Execute() error = %v, want a permanent one", err)
	}
}

func TestJobNames(t *testing.T) {
	const id = "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b11"
	for _, attempt := range []int{0, 1, 2, 17} {
		name := jobs.JobName(id, attempt)
		gotID, gotAttempt, ok := jobs.ParseJobName(name)
		if !ok || gotID != id || gotAttempt != attempt {
			t.Errorf("ParseJobName(%q) = %q, %d, %t, want %q, %d", name, gotID, gotAttempt, ok, id, attempt)
		}
	}
	if jobs.JobName(id, 0) != "run-"+id {
		t.Errorf("JobName(id, 0) = %q, want the name from before attempts", jobs.JobName(id, 0))
	}
	for _, name := range []string{"", "run-", "run-nope", "job-" + id, "run-" + id + "-", "run-" + id + "-0",
		"run-" + id + "-01", "run-" + id + "-x", "run-" + id + "x", "run-" + id + "-2-3"} {
		if _, _, ok := jobs.ParseJobName(name); ok {
			t.Errorf("ParseJobName(%q) ok, want not", name)
		}
	}
}

func newExecutor(c *fake.Clientset) *jobs.Executor {
	return &jobs.Executor{
		Client: c,
		Spec:   testSpec(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

// TestStop: cancelling deletes the Job of every attempt the run has had, and
// asks for background propagation, without which the Pods would be orphaned
// and run on.
func TestStop(t *testing.T) {
	c := fake.NewClientset()
	e := newExecutor(c)
	r := testRun()
	other := testRun()
	other.ID = "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b12"
	// Attempts 0 and 2 have Jobs; attempt 1 never got one (its create failed).
	for _, x := range []run.Run{r, {ID: r.ID, Repo: r.Repo, Commit: r.Commit, Attempt: 2}, other} {
		if _, err := e.Execute(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	c.ClearActions()

	r.Attempt = 2
	if err := e.Stop(t.Context(), r); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}

	list, err := c.BatchV1().Jobs(ns).List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != jobs.JobName(other.ID, 0) {
		t.Errorf("%d jobs left, want only the other run's", len(list.Items))
	}
	deletes := 0
	for _, a := range c.Actions() {
		del, ok := a.(k8stesting.DeleteAction)
		if !ok {
			continue
		}
		deletes++
		if p := del.GetDeleteOptions().PropagationPolicy; p == nil || *p != metav1.DeletePropagationBackground {
			t.Errorf("delete %s: propagation policy = %v, want Background", del.GetName(), p)
		}
	}
	if deletes != 3 {
		t.Errorf("%d deletes, want 3: one per attempt", deletes)
	}

	// Again: nothing left to delete is not an error.
	if err := e.Stop(t.Context(), r); err != nil {
		t.Errorf("second Stop() error = %v", err)
	}
}

func TestStopReportsClusterErrors(t *testing.T) {
	c := fake.NewClientset()
	c.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("down")
	})
	if err := newExecutor(c).Stop(t.Context(), testRun()); err == nil {
		t.Error("Stop() error = nil, want the cluster's")
	}
}
