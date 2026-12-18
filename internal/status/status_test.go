package status

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

type posted struct {
	Path, Auth                  string
	State, Context, Description string
}

func fakeGitHub(t *testing.T, code int) (*httptest.Server, func() []posted) {
	t.Helper()
	var mu sync.Mutex
	var got []posted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		got = append(got, posted{r.URL.Path, r.Header.Get("Authorization"), b["state"], b["context"], b["description"]})
		mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []posted { mu.Lock(); defer mu.Unlock(); return append([]posted(nil), got...) }
}

const (
	repo = "https://github.com/octo/demo.git"
	sha  = "0123456789abcdef0123456789abcdef01234567"
)

func newRun(id string) run.Run {
	return run.Run{ID: id, Repo: repo, Commit: sha, Status: run.StatusQueued, CreatedAt: time.Now(), Checks: []run.Check{}}
}

func TestReport(t *testing.T) {
	for _, tc := range []struct {
		name   string
		r      run.Run
		state  string
		prefix string
	}{
		{"queued", run.Run{Status: run.StatusQueued}, "pending", "Queued"},
		{"running", run.Run{Status: run.StatusRunning}, "pending", "Running"},
		{"succeeded", run.Run{Status: run.StatusSucceeded}, "success", "All checks"},
		{"failed", run.Run{Status: run.StatusFailed, Checks: []run.Check{{Name: "lint", Status: run.StatusSucceeded}, {Name: "test", Status: run.StatusFailed}}}, "failure", "Failed: test"},
		{"timed out", run.Run{Status: run.StatusTimedOut}, "error", "Timed out"},
		{"cancelled", run.Run{Status: run.StatusCancelled}, "error", "Cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, got := fakeGitHub(t, http.StatusCreated)
			tc.r.Repo, tc.r.Commit = repo, sha
			(&Reporter{API: srv.URL, Token: "tok"}).Report(context.Background(), tc.r)

			g := got()
			if len(g) != 1 {
				t.Fatalf("posts = %d, want 1", len(g))
			}
			p := g[0]
			if p.Path != "/repos/octo/demo/statuses/"+sha || p.Auth != "Bearer tok" ||
				p.State != tc.state || p.Context != "agentic-ci" || !strings.HasPrefix(p.Description, tc.prefix) {
				t.Errorf("posted %+v, want state %s, description %q...", p, tc.state, tc.prefix)
			}
		})
	}
}

func TestReportSkips(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusCreated)
	ctx := context.Background()
	r := newRun("a")

	(*Reporter)(nil).Report(ctx, r)
	(&Reporter{API: srv.URL}).Report(ctx, r) // no token
	other := r
	other.Repo = "https://gitlab.com/octo/demo.git"
	(&Reporter{API: srv.URL, Token: "t"}).Report(ctx, other)
	other.Repo = "https://github.com/octo.git"
	(&Reporter{API: srv.URL, Token: "t"}).Report(ctx, other)

	if g := got(); len(g) != 0 {
		t.Errorf("posted %+v, want nothing", g)
	}
}

func TestReportGitHubErrorIsNotFatal(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusForbidden)
	(&Reporter{API: srv.URL, Token: "t"}).Report(context.Background(), newRun("a"))
	if len(got()) != 1 {
		t.Error("no post attempted")
	}
}

func TestFailedDescriptionLimit(t *testing.T) {
	r := run.Run{Status: run.StatusFailed}
	for range 30 {
		r.Checks = append(r.Checks, run.Check{Name: "a-long-check-name", Status: run.StatusFailed})
	}
	if _, d := describe(r); len(d) > 140 {
		t.Errorf("description is %d characters, GitHub allows 140", len(d))
	}
}

func TestStoreReportsEveryChange(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusCreated)
	ctx := context.Background()
	s := Store{Store: run.NewMemoryStore(), Reporter: &Reporter{API: srv.URL, Token: "t"}}

	d := run.Delivery{ID: "d1", Event: "pull_request", Action: "opened"}
	r := newRun("0196c9a0-0000-7000-8000-000000000001")
	if _, created, err := s.CreateFromDelivery(ctx, d, r); err != nil || !created {
		t.Fatalf("create: %v, %v", created, err)
	}
	if _, created, _ := s.CreateFromDelivery(ctx, d, r); created {
		t.Fatal("redelivery created a run")
	}
	if _, ok, err := s.Claim(ctx, time.Minute); err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
	err := s.Finish(ctx, r.ID, run.Outcome{Status: run.StatusSucceeded})
	if err != nil {
		t.Fatal(err)
	}
	// A conflicting change reports nothing.
	if err := s.Finish(ctx, r.ID, run.Outcome{Status: run.StatusFailed}); err == nil {
		t.Fatal("second finish succeeded")
	}

	var states []string
	for _, p := range got() {
		states = append(states, p.State)
	}
	if want := "pending pending success"; strings.Join(states, " ") != want {
		t.Errorf("states = %v, want %s", states, want)
	}
}

func TestStoreTransitionReports(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusCreated)
	ctx := context.Background()
	mem := run.NewMemoryStore()
	s := Store{Store: mem, Reporter: &Reporter{API: srv.URL, Token: "t"}}
	r := newRun("0196c9a0-0000-7000-8000-000000000002")
	if _, err := mem.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, r.ID, run.StatusQueued, run.StatusFailed); err != nil {
		t.Fatal(err)
	}
	if g := got(); len(g) != 1 || g[0].State != "failure" {
		t.Errorf("posts = %+v, want one failure", g)
	}
}

func TestStoreReapReports(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusCreated)
	ctx := context.Background()
	mem := run.NewMemoryStore()
	s := Store{Store: mem, Reporter: &Reporter{API: srv.URL, Token: "t"}}
	r := newRun("0196c9a0-0000-7000-8000-000000000003")
	if _, err := mem.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	// Claimed behind the decorator's back: only Reap's post is under test.
	if _, ok, err := mem.Claim(ctx, time.Millisecond); err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
	time.Sleep(20 * time.Millisecond)

	reaped, err := s.Reap(ctx, run.RetryPolicy{})
	if err != nil || len(reaped) != 1 {
		t.Fatalf("Reap() = %v, %v, want one run", reaped, err)
	}
	// A PR that stayed on "Running checks" forever is what this is for.
	g := got()
	if len(g) != 1 || g[0].State != "error" || g[0].Description != "Timed out" {
		t.Errorf("posts = %+v, want one error \"Timed out\"", g)
	}

	// Nothing left to reap: nothing posted.
	if reaped, err := s.Reap(ctx, run.RetryPolicy{}); err != nil || len(reaped) != 0 {
		t.Fatalf("second Reap() = %v, %v, want none", reaped, err)
	}
	if g := got(); len(g) != 1 {
		t.Errorf("posts = %+v, want still one", g)
	}
}

// A requeued run goes back to pending: "Timed out" or "Failed" on a PR whose
// check is about to run again would be a lie, and so would "Running checks".
func TestStoreFailAndReapReportRetries(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusCreated)
	ctx := context.Background()
	mem := run.NewMemoryStore()
	s := Store{Store: mem, Reporter: &Reporter{API: srv.URL, Token: "t"}}
	policy := run.RetryPolicy{MaxAttempts: 2}

	// Fail: queued again, then, with no attempts left, failed.
	r := newRun("0196c9a0-0000-7000-8000-000000000004")
	if _, err := mem.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := mem.Claim(ctx, time.Minute); err != nil || !ok {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	f := run.Failure{Attempt: 0, Class: run.ClassInfraError, Reason: "evicted", Status: run.StatusFailed}
	if _, err := s.Fail(ctx, r.ID, f, policy); err != nil {
		t.Fatal(err)
	}
	g := got()
	if len(g) != 1 || g[0].State != "pending" || !strings.Contains(g[0].Description, "attempt 2") {
		t.Fatalf("posts after a retried Fail = %+v, want one pending, attempt 2", g)
	}
	if _, ok, err := mem.Claim(ctx, time.Minute); err != nil || !ok {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	f.Attempt = 1
	if _, err := s.Fail(ctx, r.ID, f, policy); err != nil {
		t.Fatal(err)
	}
	if g := got(); len(g) != 2 || g[1].State != "failure" {
		t.Fatalf("posts after the last Fail = %+v, want a failure second", g)
	}

	// Reap: queued again, with a lease that's over.
	r = newRun("0196c9a0-0000-7000-8000-000000000005")
	if _, err := mem.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := mem.Claim(ctx, time.Millisecond); err != nil || !ok {
		t.Fatalf("Claim() = %t, %v", ok, err)
	}
	time.Sleep(20 * time.Millisecond)
	if reaped, err := s.Reap(ctx, policy); err != nil || len(reaped) != 1 {
		t.Fatalf("Reap() = %v, %v, want one run", reaped, err)
	}
	if g := got(); len(g) != 3 || g[2].State != "pending" {
		t.Errorf("posts after Reap = %+v, want a pending third", g)
	}
}

// A cancelled run's commit must not stay "pending" for good: both ways of
// cancelling report, though neither goes through Transition.
func TestStoreCancelAndSupersedeReport(t *testing.T) {
	srv, got := fakeGitHub(t, http.StatusCreated)
	ctx := context.Background()
	mem := run.NewMemoryStore()
	s := Store{Store: mem, Reporter: &Reporter{API: srv.URL, Token: "t"}}

	r := newRun("0196c9a0-0000-7000-8000-000000000006")
	if _, err := mem.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Cancel(ctx, r.ID, run.ReasonCancelled); err != nil {
		t.Fatal(err)
	}
	g := got()
	if len(g) != 1 || g[0].State != "error" || g[0].Description != "Cancelled" {
		t.Fatalf("posts after Cancel = %+v, want one error \"Cancelled\"", g)
	}
	// Refused: nothing changed, nothing posted.
	if _, err := s.Cancel(ctx, r.ID, run.ReasonCancelled); err == nil {
		t.Fatal("second Cancel() error = nil")
	}
	if g := got(); len(g) != 1 {
		t.Fatalf("posts after a refused Cancel = %+v, want still one", g)
	}

	old := newRun("0196c9a0-0000-7000-8000-000000000007")
	old.PR, old.Commit = 7, "1111111111111111111111111111111111111111"
	by := newRun("0196c9a0-0000-7000-8000-000000000008")
	by.PR, by.CreatedAt = 7, old.CreatedAt.Add(time.Second)
	for _, x := range []run.Run{old, by} {
		if _, err := mem.Create(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	if cancelled, err := s.Supersede(ctx, by); err != nil || len(cancelled) != 1 {
		t.Fatalf("Supersede() = %v, %v, want one run", cancelled, err)
	}
	g = got()
	if len(g) != 2 || g[1].State != "error" || !strings.Contains(g[1].Description, "superseded") ||
		!strings.HasSuffix(g[1].Path, "/"+old.Commit) {
		t.Errorf("posts after Supersede = %+v, want an error for the old commit, superseded", g)
	}
}
