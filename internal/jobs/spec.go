// Package jobs executes runs as Kubernetes Jobs: one Job per run, running the
// worker image (cmd/worker) with resource limits, a deadline and no access to
// the cluster API.
package jobs

import (
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/vitkarpov/agentic-ci/internal/run"
	"github.com/vitkarpov/agentic-ci/internal/runtoken"
	"github.com/vitkarpov/agentic-ci/internal/worker"
)

// Labels on every Job and its Pod.
const (
	LabelApp   = "app.kubernetes.io/name"
	LabelRunID = "agentic-ci.dev/run-id"

	appName = "agentic-ci-check"
)

// Spec is what goes into every Job besides the run itself.
type Spec struct {
	Namespace      string
	Image          string
	ServiceAccount string
	// Timeout is the worker's own deadline for all the steps (-timeout).
	// The Job's activeDeadlineSeconds is Timeout plus DeadlineMargin: the
	// worker should hit its deadline first and still report.
	Timeout   time.Duration
	Resources corev1.ResourceRequirements
	// TTLAfterFinished is how long a finished Job and its Pod are kept
	// before Kubernetes deletes them.
	TTLAfterFinished time.Duration
	// ControlPlaneURL is where the worker reaches the control plane from
	// the Pod, to POST the result to /runs/{id}/result.
	ControlPlaneURL string
	// TokenKey signs the run token the worker reports with, see runtoken.
	TokenKey []byte
}

// DeadlineMargin is added to Spec.Timeout for activeDeadlineSeconds: image
// pull, Pod start and the worker's shutdown after its own deadline.
const DeadlineMargin = 30 * time.Second

// terminationGracePeriod is how long the worker has after SIGTERM: it only
// kills the running step and prints the result.
const terminationGracePeriod = 10

// DefaultResources are the requests and limits of a worker container.
func DefaultResources() corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("500m"),
			corev1.ResourceMemory: resource.MustParse("512Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1"),
			corev1.ResourceMemory: resource.MustParse("1Gi"),
			// The checkout, GOCACHE and module cache live on the node's
			// disk; without a limit a check could fill it for everyone.
			corev1.ResourceEphemeralStorage: resource.MustParse("2Gi"),
		},
	}
}

// JobName is the name of the Job of run id. It's derived from the run, not
// generated: creating the Job again for the same run, after a dispatcher
// restart, finds the existing one instead of starting a second.
func JobName(runID string) string {
	return "run-" + runID
}

// ActiveDeadline is the Job's activeDeadlineSeconds for s.
func (s Spec) ActiveDeadline() time.Duration {
	return s.Timeout + DeadlineMargin
}

// Job returns the Job that checks r.
func (s Spec) Job(r run.Run) *batchv1.Job {
	labels := map[string]string{
		LabelApp:   appName,
		LabelRunID: r.ID,
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      JobName(r.ID),
			Namespace: s.Namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			// A failing check exits 0. Non-zero means no verdict, and a
			// retry of a broken fetch or a deadline gives the same.
			BackoffLimit:            ptr(int32(0)),
			ActiveDeadlineSeconds:   ptr(int64(s.ActiveDeadline() / time.Second)),
			TTLSecondsAfterFinished: ptr(int32(s.TTLAfterFinished / time.Second)), //nolint:gosec // bounded by Validate
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       s.podSpec(r),
			},
		},
	}
}

func (s Spec) podSpec(r run.Run) corev1.PodSpec {
	return corev1.PodSpec{
		RestartPolicy: corev1.RestartPolicyNever,
		// The checked code is untrusted: no token for the cluster API, even
		// though the service account has no rights anyway.
		ServiceAccountName:           s.ServiceAccount,
		AutomountServiceAccountToken: ptr(false),
		// No SERVICE_HOST/PORT variables of every Service in the namespace.
		EnableServiceLinks:            ptr(false),
		TerminationGracePeriodSeconds: ptr(int64(terminationGracePeriod)),
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot:   ptr(true),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Containers: []corev1.Container{{
			Name:  "worker",
			Image: s.Image,
			// Pulled from the registry once per node. The image is
			// referenced by digest (make worker-push), so a cached copy is
			// always the right one.
			ImagePullPolicy: corev1.PullIfNotPresent,
			Args: []string{
				"-repo=" + r.Repo,
				"-commit=" + r.Commit,
				"-timeout=" + s.Timeout.String(),
				"-status-file=" + corev1.TerminationMessagePathDefault,
				"-result-url=" + s.ResultURL(r.ID),
			},
			// A literal, not a Secret: there are no Secrets in this
			// namespace on purpose (the chart's templates/policy.yaml). It's readable by
			// whoever can read Jobs here, which is the control plane and
			// admins, and it's only good for this run while it runs.
			Env:       []corev1.EnvVar{{Name: worker.TokenEnv, Value: runtoken.New(s.TokenKey, r.ID)}},
			Resources: s.Resources,
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: ptr(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			TerminationMessagePath:   corev1.TerminationMessagePathDefault,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		}},
	}
}

// ResultURL is where the worker of run id reports its result.
func (s Spec) ResultURL(id string) string {
	return strings.TrimSuffix(s.ControlPlaneURL, "/") + "/runs/" + id + "/result"
}

// Validate reports whether s can produce a valid Job.
func (s Spec) Validate() error {
	switch {
	case s.Namespace == "":
		return fmt.Errorf("namespace is empty")
	case s.Image == "":
		return fmt.Errorf("image is empty")
	case s.ServiceAccount == "":
		return fmt.Errorf("service account is empty")
	case s.Timeout < time.Second:
		return fmt.Errorf("timeout %s: must be at least 1s", s.Timeout)
	case s.TTLAfterFinished < 0 || s.TTLAfterFinished/time.Second > math.MaxInt32:
		return fmt.Errorf("TTL after finished %s: must be between 0 and %d s", s.TTLAfterFinished, math.MaxInt32)
	case len(s.TokenKey) < runtoken.MinKeyLen:
		return fmt.Errorf("token key: must be at least %d bytes", runtoken.MinKeyLen)
	}
	u, err := url.Parse(s.ControlPlaneURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("control plane URL %q: want http(s)://host[:port]", s.ControlPlaneURL)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }
