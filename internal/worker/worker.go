// Package worker checks out one commit and runs its checks: build, lint and
// test. It is what runs inside a Kubernetes Job; the result is a Result, not
// a log.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Status is the outcome of a step or of the whole check.
type Status string

// Statuses of a step and of a Result.
const (
	// StatusPassed means the step ran and succeeded.
	StatusPassed Status = "passed"
	// StatusFailed means the step ran and found a problem in the code: a
	// test failed, the build broke. It's a verdict, not a malfunction.
	StatusFailed Status = "failed"
	// StatusTimedOut means the step was killed at the deadline.
	StatusTimedOut Status = "timed_out"
	// StatusError means the step couldn't run or was interrupted: the
	// commit couldn't be fetched, the binary is missing, the worker got
	// SIGTERM. Says nothing about the code.
	StatusError Status = "error"
	// StatusSkipped means the step didn't run because an earlier one made
	// it pointless (no checkout) or the time ran out.
	StatusSkipped Status = "skipped"
)

// Verdict reports whether s is a verdict about the code, passed or failed,
// as opposed to the checks not having run to the end.
func (s Status) Verdict() bool {
	return s == StatusPassed || s == StatusFailed
}

// Step is the result of one step.
type Step struct {
	Name string `json:"name"`
	// Commands are the commands the step runs, in order, as shell-like
	// strings for humans.
	Commands []string `json:"commands"`
	Status   Status   `json:"status"`
	// ExitCode is the exit code of the last command run, or -1 if it didn't
	// exit by itself: it wasn't started or was killed.
	ExitCode   int   `json:"exit_code"`
	DurationMS int64 `json:"duration_ms"`
	// Output is the combined stdout and stderr of the step's commands. Only
	// the last Options.MaxOutput bytes are kept: an error is usually at
	// the end.
	Output          string `json:"output"`
	OutputTruncated bool   `json:"output_truncated,omitempty"`
	// Error explains StatusError and StatusTimedOut.
	Error string `json:"error,omitempty"`
}

// Result is the result of checking one commit.
type Result struct {
	Repo       string    `json:"repo"`
	Commit     string    `json:"commit"`
	Status     Status    `json:"status"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int64     `json:"duration_ms"`
	Steps      []Step    `json:"steps"`
}

// Options configure Run.
type Options struct {
	// Repo is the repository URL: https, or file for tests.
	Repo string
	// Commit is the full 40-character SHA-1 of the commit to check.
	Commit string
	// Dir is the directory to check out into. It must exist and be empty.
	Dir string
	// MaxOutput is how many bytes of output each step keeps, the last ones.
	MaxOutput int
	Logger    *slog.Logger
}

// DefaultMaxOutput is the default for Options.MaxOutput.
const DefaultMaxOutput = 16 << 10

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Validate checks Repo and Commit. They end up on git's command line, so
// anything that git could take for an option is rejected.
func (o Options) Validate() error {
	if !shaRe.MatchString(o.Commit) {
		return fmt.Errorf("commit %q: want 40 lowercase hex digits", o.Commit)
	}
	u, err := url.Parse(o.Repo)
	if err != nil {
		return fmt.Errorf("repo %q: %w", o.Repo, err)
	}
	if u.Scheme != "https" && u.Scheme != "file" {
		return fmt.Errorf("repo %q: want an https or file URL", o.Repo)
	}
	if o.Dir == "" {
		return errors.New("dir is empty")
	}
	return nil
}

// step is a step to run: its commands run one after another in the checkout,
// and the first one that fails fails the step.
type step struct {
	name string
	cmds [][]string
	// required: if the step doesn't pass, the steps after it are skipped.
	required bool
	// infra: a command exiting non-zero means the step couldn't do its
	// job, StatusError, not that the code is bad, StatusFailed.
	infra bool
}

func steps(o Options) []step {
	return []step{
		{
			name: "checkout",
			// Not git clone: it takes a branch or a tag, and we need exactly
			// this commit. GitHub serves any commit by SHA.
			cmds: [][]string{
				{"git", "init", "--quiet", "."},
				{"git", "fetch", "--quiet", "--depth", "1", o.Repo, o.Commit},
				{"git", "checkout", "--quiet", "FETCH_HEAD"},
			},
			required: true,
			infra:    true,
		},
		// Build first: it's the cheapest signal, and if it fails, so will
		// the rest. They still run: their output may say more.
		{name: "build", cmds: [][]string{{"go", "build", "./..."}}},
		{name: "lint", cmds: [][]string{{"go", "vet", "./..."}}},
		{name: "test", cmds: [][]string{{"go", "test", "./..."}}},
	}
}

// Run checks out o.Commit into o.Dir and runs the steps until ctx ends. It
// always returns a Result: a failure to run a step is recorded in the step,
// not returned. Validate o first.
func Run(ctx context.Context, o Options) Result {
	if o.MaxOutput <= 0 {
		o.MaxOutput = DefaultMaxOutput
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}

	start := time.Now()
	res := Result{Repo: o.Repo, Commit: o.Commit, StartedAt: start.UTC()}
	skip := false
	for _, s := range steps(o) {
		var st Step
		switch {
		case skip:
			st = skipped(s, "an earlier step didn't pass")
		case ctx.Err() != nil:
			st = skipped(s, "stopped before it started: "+context.Cause(ctx).Error())
		default:
			o.Logger.Info("step started", "step", s.name)
			st = runStep(ctx, o, s)
			o.Logger.Info("step finished", "step", s.name, "status", st.Status, "duration_ms", st.DurationMS)
		}
		if s.required && st.Status != StatusPassed {
			skip = true
		}
		res.Steps = append(res.Steps, st)
	}
	res.Status = overall(res.Steps)
	res.DurationMS = time.Since(start).Milliseconds()
	return res
}

func skipped(s step, why string) Step {
	return Step{Name: s.name, Commands: display(s.cmds), Status: StatusSkipped, ExitCode: -1, Error: why}
}

// overall is the status of the whole check. Anything but passed or failed in
// any step means the checks didn't run to the end, and that wins: a partial
// "failed" would hide that the rest wasn't checked. A required step that
// failed, e.g. checkout, means the same.
func overall(steps []Step) Status {
	worst := StatusPassed
	for _, s := range steps {
		switch s.Status {
		case StatusTimedOut:
			return StatusTimedOut
		case StatusError, StatusSkipped:
			worst = StatusError
		case StatusFailed:
			if worst == StatusPassed {
				worst = StatusFailed
			}
		}
	}
	return worst
}

func display(cmds [][]string) []string {
	out := make([]string, len(cmds))
	for i, c := range cmds {
		out[i] = strings.Join(c, " ")
	}
	return out
}
