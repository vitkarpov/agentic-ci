package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// runStep runs the commands of s one after another in o.Dir and stops at the
// first that doesn't exit with 0.
func runStep(ctx context.Context, o Options, s step) (st Step) {
	st = Step{Name: s.name, Commands: display(s.cmds), Status: StatusPassed, ExitCode: -1}
	out := newTail(o.MaxOutput)
	start := time.Now()
	defer func() {
		st.DurationMS = time.Since(start).Milliseconds()
		st.Output, st.OutputTruncated = out.String()
	}()

	for _, args := range s.cmds {
		err := command(ctx, o.Dir, args, out).Run()
		st.ExitCode = exitCode(err)
		var exitErr *exec.ExitError
		switch {
		case err == nil:
			continue
		case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
			st.Status = StatusTimedOut
			st.Error = fmt.Sprintf("%s: killed at the deadline", args[0])
		case ctx.Err() != nil:
			st.Status = StatusError
			st.Error = fmt.Sprintf("%s: interrupted: %v", args[0], context.Cause(ctx))
		case errors.As(err, &exitErr) && st.ExitCode >= 0:
			st.Status = StatusFailed
			if s.infra {
				st.Status = StatusError
			}
			st.Error = fmt.Sprintf("%s: exit code %d", strings.Join(args, " "), st.ExitCode)
		default:
			// Didn't start, e.g. not in PATH, or killed by someone else,
			// e.g. the OOM killer.
			st.Status = StatusError
			st.Error = fmt.Sprintf("%s: %v", args[0], err)
		}
		return st
	}
	return st
}

// command returns args as a command that writes all its output to out and,
// when ctx ends, is killed together with every process it started.
func command(ctx context.Context, dir string, args []string, out *tail) *exec.Cmd {
	// The commands are ours, see steps; only the repo and the commit come
	// from outside, and Options.Validate checks them.
	cmd := exec.CommandContext(ctx, args[0], args[1:]...) // #nosec G204
	cmd.Dir = dir
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.Env = append(os.Environ(),
		// Fail instead of waiting for a password nobody will type.
		"GIT_TERMINAL_PROMPT=0",
	)
	// Its own process group: go test runs the test binaries as children,
	// and killing only go would leave them running, holding the output
	// pipe open, and Wait would wait for them.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		// SIGKILL right away, not SIGTERM: a check has nothing to save, and
		// our own grace period is short.
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// If something escaped the group and still holds the pipe, stop
	// waiting for it.
	cmd.WaitDelay = time.Second
	return cmd
}

// exitCode is the exit code from cmd.Run's error, or -1 if the process
// didn't exit by itself.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() // -1 if killed by a signal
	}
	return -1
}
