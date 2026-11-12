// Worker checks one commit: fetches it, runs build, lint and test, and prints
// the result as one line of JSON to stdout. Progress goes to stderr.
//
// It exits with 0 when the checks ran to the end, whether they passed or
// failed: a failing test is a result, not a crash. Any other exit code means
// there is no verdict: bad arguments, the commit couldn't be fetched, the
// deadline or SIGTERM. The JSON is printed in every case but bad arguments.
//
//	worker -repo https://github.com/google/uuid -commit 0f11ee69...
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/worker"
)

var version = "dev"

// Exit codes.
const (
	exitVerdict   = 0 // the checks ran to the end: passed or failed
	exitNoVerdict = 1 // they didn't, see the JSON
	exitUsage     = 2 // bad arguments, no JSON
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		opts       worker.Options
		timeout    time.Duration
		statusFile string
	)
	flag.StringVar(&opts.Repo, "repo", "", "repository URL, https")
	flag.StringVar(&opts.Commit, "commit", "", "full SHA-1 of the commit to check")
	flag.StringVar(&opts.Dir, "dir", "", "empty directory to check out into (default: a new temporary directory)")
	flag.DurationVar(&timeout, "timeout", 10*time.Minute, "deadline for all the steps")
	flag.StringVar(&statusFile, "status-file", "", "file to write the overall status to, e.g. /dev/termination-log (default: none)")
	flag.IntVar(&opts.MaxOutput, "max-output", worker.DefaultMaxOutput, "bytes of output kept per step, the last ones")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("version", version)

	if opts.Dir == "" {
		dir, err := os.MkdirTemp("", "checkout-")
		if err != nil {
			logger.Error("create checkout directory", "error", err)
			return exitNoVerdict
		}
		defer func() { _ = os.RemoveAll(dir) }()
		opts.Dir = dir
	}
	if err := opts.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "worker:", err)
		flag.Usage()
		return exitUsage
	}
	if timeout <= 0 {
		fmt.Fprintln(os.Stderr, "worker: -timeout must be positive")
		return exitUsage
	}
	opts.Logger = logger

	// SIGTERM is how Kubernetes stops the Pod: at activeDeadlineSeconds,
	// on Job deletion, on node drain. Without a handler, as PID 1 we'd
	// ignore it and lose everything to the SIGKILL 30 s later. With it, the
	// running step is killed and the JSON still gets out.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	logger.Info("checking", "repo", opts.Repo, "commit", opts.Commit, "timeout", timeout.String())
	res := worker.Run(ctx, opts)
	logger.Info("checked", "status", res.Status, "duration_ms", res.DurationMS)

	// In a Job, the status goes to the termination message: a few bytes
	// the control plane reads from the Pod status, unlike the JSON, which
	// it would have to fish out of the logs.
	if statusFile != "" {
		if err := os.WriteFile(statusFile, []byte(res.Status), 0o600); err != nil {
			logger.Error("write status file", "error", err)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(res); err != nil {
		logger.Error("write result", "error", err)
		return exitNoVerdict
	}
	if !res.Status.Verdict() {
		return exitNoVerdict
	}
	return exitVerdict
}
