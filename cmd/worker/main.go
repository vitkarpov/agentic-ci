// Worker checks one commit: fetches it, runs build, lint and test, and prints
// the result as one line of JSON to stdout. Progress goes to stderr.
//
// It exits with 0 when the checks ran to the end, whether they passed or
// failed: a failing test is a result, not a crash. Any other exit code means
// there is no verdict: bad arguments, the commit couldn't be fetched, the
// deadline or SIGTERM. The JSON is printed in every case but bad arguments.
//
// With -result-url the result is also POSTed there, with the run token from
// $AGENTIC_CI_RUN_TOKEN: that's how the control plane gets it from a Job.
// Failing to deliver it doesn't change the exit code: the status is in the
// -status-file too.
//
//	worker -repo https://github.com/google/uuid -commit 0f11ee69...
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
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

// reportTimeout is how long delivering the result may take, retries
// included. Within the Pod's grace period after SIGTERM (10 s), so that the
// JSON still gets printed and the termination message written.
const reportTimeout = 8 * time.Second

func main() {
	os.Exit(run())
}

func run() int {
	var (
		opts       worker.Options
		timeout    time.Duration
		statusFile string
		resultURL  string
	)
	flag.StringVar(&opts.Repo, "repo", "", "repository URL, https")
	flag.StringVar(&opts.Commit, "commit", "", "full SHA-1 of the commit to check")
	flag.StringVar(&opts.Dir, "dir", "", "empty directory to check out into (default: a new temporary directory)")
	flag.DurationVar(&timeout, "timeout", 10*time.Minute, "deadline for all the steps")
	flag.StringVar(&statusFile, "status-file", "", "file to write the overall status to, e.g. /dev/termination-log (default: none)")
	flag.StringVar(&resultURL, "result-url", "", "URL to POST the result to, with the token from $"+worker.TokenEnv+" (default: none)")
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

	// Before any command runs: the code under check must not get the token.
	token := os.Getenv(worker.TokenEnv)
	if resultURL != "" && token == "" {
		fmt.Fprintf(os.Stderr, "worker: -result-url needs $%s\n", worker.TokenEnv)
		return exitUsage
	}
	if err := worker.HideFromChecks(); err != nil {
		logger.Error("hide the run token", "error", err)
		return exitNoVerdict
	}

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
	if resultURL != "" {
		report(logger, resultURL, token, res)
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

// report delivers res to the control plane. Not with ctx: after SIGTERM or
// the deadline it's done, and that's exactly when the result matters.
func report(logger *slog.Logger, url, token string, res worker.Result) {
	ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
	defer cancel()
	r := &worker.Reporter{
		URL:     url,
		Token:   token,
		Client:  &http.Client{Timeout: 3 * time.Second},
		Backoff: 500 * time.Millisecond,
	}
	if err := r.Report(ctx, res); err != nil {
		logger.Error("report result", "url", url, "error", err)
		return
	}
	logger.Info("result reported", "url", url)
}
