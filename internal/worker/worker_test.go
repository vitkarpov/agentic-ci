package worker_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/worker"
)

// The checks run go and git for real, on repositories created on the fly:
// what's tested is mostly how the worker handles what they do.

const goMod = "module example.com/m\n\ngo 1.27\n"

const okTest = `package m

import "testing"

func TestOK(t *testing.T) {}
`

func TestRun(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  worker.Status
		steps map[string]worker.Status
		// Strings that the output of a step must contain.
		output map[string]string
	}{
		{
			name:  "passes",
			files: map[string]string{"go.mod": goMod, "m_test.go": okTest},
			want:  worker.StatusPassed,
			steps: map[string]worker.Status{
				"checkout": worker.StatusPassed, "build": worker.StatusPassed,
				"lint": worker.StatusPassed, "test": worker.StatusPassed,
			},
		},
		{
			name: "failing test is a verdict",
			files: map[string]string{"go.mod": goMod, "m_test.go": `package m

import "testing"

func TestBoom(t *testing.T) { t.Fatal("boom") }
`},
			want: worker.StatusFailed,
			steps: map[string]worker.Status{
				"build": worker.StatusPassed, "lint": worker.StatusPassed, "test": worker.StatusFailed,
			},
			output: map[string]string{"test": "boom"},
		},
		{
			name:  "broken build doesn't stop the other steps",
			files: map[string]string{"go.mod": goMod, "m.go": "package m\n\nfunc F() int { return \"no\" }\n"},
			want:  worker.StatusFailed,
			steps: map[string]worker.Status{
				"build": worker.StatusFailed, "lint": worker.StatusFailed, "test": worker.StatusFailed,
			},
			output: map[string]string{"build": "cannot use"},
		},
		{
			// go test runs a part of vet itself, printf included.
			name: "vet finds what build doesn't",
			files: map[string]string{"go.mod": goMod, "m.go": `package m

import "fmt"

func F() string { return fmt.Sprintf("%d", "no") }
`},
			want: worker.StatusFailed,
			steps: map[string]worker.Status{
				"build": worker.StatusPassed, "lint": worker.StatusFailed, "test": worker.StatusFailed,
			},
			output: map[string]string{"lint": "Sprintf format %d"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo, commit := newRepo(t, tt.files)

			res := worker.Run(t.Context(), options(t, repo, commit))

			if res.Status != tt.want {
				t.Errorf("status = %q, want %q\n%s", res.Status, tt.want, dump(res))
			}
			if res.Repo != repo || res.Commit != commit {
				t.Errorf("repo, commit = %q, %q, want %q, %q", res.Repo, res.Commit, repo, commit)
			}
			for name, want := range tt.steps {
				if got := step(t, res, name).Status; got != want {
					t.Errorf("step %s: status = %q, want %q", name, got, want)
				}
			}
			for name, want := range tt.output {
				if got := step(t, res, name).Output; !strings.Contains(got, want) {
					t.Errorf("step %s: output doesn't contain %q:\n%s", name, want, got)
				}
			}
		})
	}
}

func TestRunStepFields(t *testing.T) {
	t.Parallel()
	repo, commit := newRepo(t, map[string]string{"go.mod": goMod, "m_test.go": `package m

import "testing"

func TestBoom(t *testing.T) { t.Fatal("boom") }
`})

	res := worker.Run(t.Context(), options(t, repo, commit))

	names := make([]string, len(res.Steps))
	for i, s := range res.Steps {
		names[i] = s.Name
	}
	if got, want := strings.Join(names, ","), "checkout,build,lint,test"; got != want {
		t.Errorf("steps = %s, want %s", got, want)
	}
	if res.StartedAt.IsZero() || res.StartedAt.Location() != time.UTC {
		t.Errorf("started_at = %v, want a UTC time", res.StartedAt)
	}

	test := step(t, res, "test")
	if test.ExitCode != 1 {
		t.Errorf("test exit code = %d, want 1", test.ExitCode)
	}
	if test.Error == "" {
		t.Error("failed test step has no error")
	}
	if test.DurationMS <= 0 {
		t.Errorf("test duration = %d ms, want > 0", test.DurationMS)
	}
	if got, want := strings.Join(test.Commands, ";"), "go test ./..."; got != want {
		t.Errorf("test commands = %q, want %q", got, want)
	}
	if co := step(t, res, "checkout"); co.ExitCode != 0 || len(co.Commands) != 3 {
		t.Errorf("checkout: exit code %d, %d commands, want 0 and 3", co.ExitCode, len(co.Commands))
	}
}

func TestRunUnknownCommit(t *testing.T) {
	t.Parallel()
	repo, _ := newRepo(t, map[string]string{"go.mod": goMod})

	res := worker.Run(t.Context(), options(t, repo, strings.Repeat("ab", 20)))

	if res.Status != worker.StatusError {
		t.Errorf("status = %q, want %q\n%s", res.Status, worker.StatusError, dump(res))
	}
	co := step(t, res, "checkout")
	// A failed fetch is not a verdict about the code.
	if co.Status != worker.StatusError || co.ExitCode == 0 || !strings.Contains(co.Error, "git fetch") {
		t.Errorf("checkout = %+v, want a git fetch error", co)
	}
	for _, name := range []string{"build", "lint", "test"} {
		if s := step(t, res, name); s.Status != worker.StatusSkipped || s.ExitCode != -1 {
			t.Errorf("step %s = %+v, want skipped with exit code -1", name, s)
		}
	}
}

func TestRunNoDir(t *testing.T) {
	t.Parallel()
	repo, commit := newRepo(t, map[string]string{"go.mod": goMod})
	o := options(t, repo, commit)
	o.Dir = filepath.Join(o.Dir, "missing")

	res := worker.Run(t.Context(), o)

	if co := step(t, res, "checkout"); co.Status != worker.StatusError || co.ExitCode != -1 {
		t.Errorf("checkout = %+v, want an error with exit code -1", co)
	}
	if res.Status != worker.StatusError {
		t.Errorf("status = %q, want %q", res.Status, worker.StatusError)
	}
}

// hangingTest returns a test that starts "sleep <seconds>", a child process
// that outlives go test unless the whole process group is killed and holds
// the output pipe open, and then hangs. Tests use different seconds so that
// they can find their own sleep with pgrep.
func hangingTest(seconds string) string {
	return strings.ReplaceAll(hangingTestTmpl, "SECONDS", seconds)
}

const hangingTestTmpl = `package m

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestHang(t *testing.T) {
	cmd := exec.Command("sleep", "SECONDS")
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Hour)
}
`

func TestRunDeadline(t *testing.T) {
	t.Parallel()
	repo, commit := newRepo(t, map[string]string{"go.mod": goMod, "m_test.go": hangingTest("3601")})
	o := options(t, repo, commit)
	// Enough for checkout, build and vet; the test hangs.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	start := time.Now()
	res := worker.Run(ctx, o)
	elapsed := time.Since(start)

	if res.Status != worker.StatusTimedOut {
		t.Errorf("status = %q, want %q\n%s", res.Status, worker.StatusTimedOut, dump(res))
	}
	test := step(t, res, "test")
	if test.Status != worker.StatusTimedOut || test.ExitCode != -1 {
		t.Errorf("test = %+v, want timed out with exit code -1", test)
	}
	// Without killing the group, the sleep would hold the pipe, and Run
	// would wait for WaitDelay on top; with leaks, for an hour.
	if elapsed > 11*time.Second {
		t.Errorf("Run took %v after a 10s deadline", elapsed)
	}
	if hasProcess(t, "sleep 3601") {
		t.Error("the test's child process outlived Run")
	}
}

func TestRunInterrupted(t *testing.T) {
	t.Parallel()
	repo, commit := newRepo(t, map[string]string{"go.mod": goMod, "m_test.go": hangingTest("3602")})
	o := options(t, repo, commit)
	ctx, cancel := context.WithCancelCause(t.Context())
	sigterm := errors.New("terminated")

	done := make(chan worker.Result)
	go func() { done <- worker.Run(ctx, o) }()
	// Cancel once the test step is under way: the hang is in it.
	waitFor(t, func() bool { return hasProcess(t, "sleep 3602") }, 30*time.Second)
	cancel(sigterm)
	res := <-done

	if res.Status != worker.StatusError {
		t.Errorf("status = %q, want %q\n%s", res.Status, worker.StatusError, dump(res))
	}
	test := step(t, res, "test")
	if test.Status != worker.StatusError || !strings.Contains(test.Error, "terminated") {
		t.Errorf("test = %+v, want an error mentioning the cause", test)
	}
	if hasProcess(t, "sleep 3602") {
		t.Error("the test's child process outlived Run")
	}
}

func TestRunNoTimeLeft(t *testing.T) {
	t.Parallel()
	repo, commit := newRepo(t, map[string]string{"go.mod": goMod})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	res := worker.Run(ctx, options(t, repo, commit))

	for _, s := range res.Steps {
		if s.Status != worker.StatusSkipped {
			t.Errorf("step %s: status = %q, want skipped", s.Name, s.Status)
		}
	}
	if res.Status != worker.StatusError {
		t.Errorf("status = %q, want %q", res.Status, worker.StatusError)
	}
}

func TestRunTruncatesOutput(t *testing.T) {
	t.Parallel()
	repo, commit := newRepo(t, map[string]string{"go.mod": goMod, "m_test.go": `package m

import (
	"strings"
	"testing"
)

func TestLoud(t *testing.T) {
	t.Log(strings.Repeat("x", 10000))
	t.Fatal("THE END")
}
`})
	o := options(t, repo, commit)
	o.MaxOutput = 1000

	res := worker.Run(t.Context(), o)

	test := step(t, res, "test")
	if !test.OutputTruncated || len(test.Output) > 1000 {
		t.Errorf("output: %d bytes, truncated %v, want at most 1000 and truncated", len(test.Output), test.OutputTruncated)
	}
	if !strings.Contains(test.Output, "THE END") {
		t.Errorf("output lost its end:\n%s", test.Output)
	}
	if co := step(t, res, "checkout"); co.OutputTruncated {
		t.Error("quiet checkout step is marked truncated")
	}
}

func TestValidate(t *testing.T) {
	sha := strings.Repeat("a", 40)
	tests := []struct {
		name string
		o    worker.Options
		ok   bool
	}{
		{"https", worker.Options{Repo: "https://github.com/a/b", Commit: sha, Dir: "/x"}, true},
		{"file", worker.Options{Repo: "file:///tmp/r", Commit: sha, Dir: "/x"}, true},
		{"option as repo", worker.Options{Repo: "--upload-pack=touch /tmp/pwned", Commit: sha, Dir: "/x"}, false},
		{"ssh", worker.Options{Repo: "ssh://git@github.com/a/b", Commit: sha, Dir: "/x"}, false},
		{"scp-like", worker.Options{Repo: "git@github.com:a/b", Commit: sha, Dir: "/x"}, false},
		{"short sha", worker.Options{Repo: "https://github.com/a/b", Commit: "abc123", Dir: "/x"}, false},
		{"branch", worker.Options{Repo: "https://github.com/a/b", Commit: "main", Dir: "/x"}, false},
		{"uppercase sha", worker.Options{Repo: "https://github.com/a/b", Commit: strings.Repeat("A", 40), Dir: "/x"}, false},
		{"option as commit", worker.Options{Repo: "https://github.com/a/b", Commit: "--" + sha[2:], Dir: "/x"}, false},
		{"no dir", worker.Options{Repo: "https://github.com/a/b", Commit: sha}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.o.Validate()
			if (err == nil) != tt.ok {
				t.Errorf("Validate() = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// newRepo creates a git repository with files in one commit and returns its
// file URL and the commit SHA.
func newRepo(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "init", "--quiet")
	git(t, dir, "add", ".")
	git(t, dir, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "--quiet", "-m", "init")
	return "file://" + dir, git(t, dir, "rev-parse", "HEAD")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) // #nosec G204 -- test helper
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func options(t *testing.T, repo, commit string) worker.Options {
	o := worker.Options{Repo: repo, Commit: commit, Dir: t.TempDir()}
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	return o
}

func step(t *testing.T, res worker.Result, name string) worker.Step {
	t.Helper()
	for _, s := range res.Steps {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no step %q in %s", name, dump(res))
	return worker.Step{}
}

func dump(res worker.Result) string {
	var b strings.Builder
	for _, s := range res.Steps {
		b.WriteString(s.Name + ": " + string(s.Status) + " " + s.Error + "\n" + s.Output + "\n")
	}
	return b.String()
}

// hasProcess reports whether a process with args in its command line is
// running.
func hasProcess(t *testing.T, args string) bool {
	t.Helper()
	out, err := exec.Command("pgrep", "-f", args).Output() // #nosec G204 -- test helper
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false // no match
	}
	if err != nil {
		t.Fatalf("pgrep: %v", err)
	}
	return len(out) > 0
}

func waitFor(t *testing.T, cond func() bool, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
