// Package status publishes the state of runs to GitHub as commit statuses, so
// a PR shows what Agentic CI thinks of its head commit.
//
// Commit statuses, not check runs: creating a check run needs a GitHub App
// installation token, a status needs only a fine-grained token with "Commit
// statuses: write". A status has a state and a one-line description; the
// per-step breakdown of a check run is what a GitHub App buys (later).
package status

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

// Context is the name the status goes under in the PR's checks list.
const Context = "agentic-ci"

// DefaultAPI is the GitHub REST API.
const DefaultAPI = "https://api.github.com"

// postTimeout bounds one post: it runs inline with the transition it reports,
// and a slow GitHub must not hold up the run.
const postTimeout = 5 * time.Second

// GitHub states of a commit status.
const (
	statePending = "pending"
	stateSuccess = "success"
	stateFailure = "failure"
	stateError   = "error"
)

// Reporter posts commit statuses. A nil *Reporter, or one without a token,
// does nothing: no token, no reporting, and no error.
type Reporter struct {
	// API is the base URL of the GitHub API, DefaultAPI if empty.
	API   string
	Token string
	// HTTP is the client posts go through, a default one if nil.
	HTTP   *http.Client
	Logger *slog.Logger
}

// Report publishes r's current status. Failures are logged, never returned:
// the run's state is the truth, GitHub's copy of it is best effort (retries
// come in week 5).
func (rp *Reporter) Report(ctx context.Context, r run.Run) {
	if rp == nil || rp.Token == "" {
		return
	}
	logger := rp.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("run_id", r.ID, "repo", r.Repo, "sha", r.Commit)

	slug, ok := repoSlug(r.Repo)
	if !ok {
		logger.Debug("not a github.com repo, no status posted")
		return
	}
	state, desc := describe(r)

	// The caller's context may end with its request; the post shouldn't.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTimeout)
	defer cancel()
	if err := rp.post(ctx, slug, r.Commit, state, desc); err != nil {
		logger.Warn("post commit status", "err", err, "state", state)
		return
	}
	logger.Info("commit status posted", "state", state)
}

func (rp *Reporter) post(ctx context.Context, slug, sha, state, desc string) error {
	api := strings.TrimRight(rp.API, "/")
	if api == "" {
		api = DefaultAPI
	}
	body, err := json.Marshal(map[string]string{"state": state, "context": Context, "description": desc})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("%s/repos/%s/statuses/%s", api, slug, url.PathEscape(sha)), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+rp.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")

	client := rp.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("github: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

// repoSlug returns "owner/name" of a github.com clone URL such as
// https://github.com/owner/name.git.
func repoSlug(cloneURL string) (string, bool) {
	u, err := url.Parse(cloneURL)
	if err != nil || u.Host != "github.com" {
		return "", false
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", false
	}
	return parts[0] + "/" + parts[1], true
}

// describe maps a run to a GitHub state and a description (at most 140
// characters). Timed out and cancelled are "error": the checks didn't reach a
// verdict about the code.
func describe(r run.Run) (state, desc string) {
	switch r.Status {
	case run.StatusQueued:
		if r.Attempt > 0 {
			return statePending, fmt.Sprintf("Queued again after an infrastructure failure (attempt %d)", r.Attempt+1)
		}
		return statePending, "Queued"
	case run.StatusRunning:
		return statePending, "Running checks"
	case run.StatusSucceeded:
		return stateSuccess, "All checks passed"
	case run.StatusFailed:
		return stateFailure, failedDescription(r)
	case run.StatusTimedOut:
		return stateError, "Timed out"
	case run.StatusCancelled:
		if strings.HasPrefix(r.Reason, "superseded") {
			return stateError, "Cancelled: superseded by a newer commit"
		}
		return stateError, "Cancelled"
	}
	return stateError, "Unknown status " + string(r.Status)
}

// failedDescription names the failed checks, if the run has any.
func failedDescription(r run.Run) string {
	var names []string
	for _, c := range r.Checks {
		if c.Status == run.StatusFailed || c.Status == run.StatusTimedOut {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return "Run failed"
	}
	d := "Failed: " + strings.Join(names, ", ")
	if len(d) > 140 {
		d = d[:137] + "..."
	}
	return d
}

// Store reports every status change of the runs in the store it wraps.
// Wrapping the store, not hooking the handlers, because runs finish in three
// places: the worker's report, the Job watcher and the dispatcher. Every
// method of run.Store that moves a run is overridden here: one that isn't
// falls through to the embedded store and reports nothing.
type Store struct {
	run.Store
	Reporter *Reporter
}

// CreateFromDelivery posts "pending" for a new run. A redelivery created
// nothing and posts nothing.
func (s Store) CreateFromDelivery(ctx context.Context, d run.Delivery, r run.Run) (run.Run, bool, error) {
	rn, created, err := s.Store.CreateFromDelivery(ctx, d, r)
	if err == nil && created {
		s.Reporter.Report(ctx, rn)
	}
	return rn, created, err
}

// Transition posts the new status of the run.
func (s Store) Transition(ctx context.Context, id string, from, to run.Status) error {
	if err := s.Store.Transition(ctx, id, from, to); err != nil {
		return err
	}
	s.report(ctx, id)
	return nil
}

// Finish posts the final status of the run.
func (s Store) Finish(ctx context.Context, id string, o run.Outcome) error {
	if err := s.Store.Finish(ctx, id, o); err != nil {
		return err
	}
	s.report(ctx, id)
	return nil
}

// Claim posts "running" for the claimed run.
func (s Store) Claim(ctx context.Context, d time.Duration) (run.Lease, bool, error) {
	l, ok, err := s.Store.Claim(ctx, d)
	if err == nil && ok {
		s.Reporter.Report(ctx, l.Run)
	}
	return l, ok, err
}

// Fail posts the status the run was left in: "queued again" if it's tried
// once more, else its final one. The run comes back whole, so there's no read
// to report it.
func (s Store) Fail(ctx context.Context, id string, f run.Failure, p run.RetryPolicy) (run.Run, error) {
	r, err := s.Store.Fail(ctx, id, f, p)
	if err == nil {
		s.Reporter.Report(ctx, r)
	}
	return r, err
}

// Reap posts the new status of every run it moved: "timed out", or "queued
// again" for a run that's tried once more. They come back whole, so there's no
// read to report them. Reported even if Reap failed halfway: the runs it did
// return are moved in the store.
func (s Store) Reap(ctx context.Context, p run.RetryPolicy) ([]run.Run, error) {
	reaped, err := s.Store.Reap(ctx, p)
	for _, r := range reaped {
		s.Reporter.Report(ctx, r)
	}
	return reaped, err
}

// Cancel posts "cancelled" for the run. It comes back whole, so there's no
// read to report it.
func (s Store) Cancel(ctx context.Context, id, reason string) (run.Run, error) {
	r, err := s.Store.Cancel(ctx, id, reason)
	if err == nil {
		s.Reporter.Report(ctx, r)
	}
	return r, err
}

// Supersede posts "cancelled" for every run it cancelled: each is of an older
// commit of the pull request, whose status would otherwise stay "pending" for
// good. Reported even if Supersede failed halfway, like Reap.
func (s Store) Supersede(ctx context.Context, by run.Run) ([]run.Run, error) {
	cancelled, err := s.Store.Supersede(ctx, by)
	for _, r := range cancelled {
		s.Reporter.Report(ctx, r)
	}
	return cancelled, err
}

func (s Store) report(ctx context.Context, id string) {
	if s.Reporter == nil || s.Reporter.Token == "" {
		return
	}
	r, err := s.GetByID(ctx, id)
	if err != nil {
		s.Reporter.logger().Warn("load run for commit status", "run_id", id, "err", err)
		return
	}
	s.Reporter.Report(ctx, r)
}

func (rp *Reporter) logger() *slog.Logger {
	if rp.Logger != nil {
		return rp.Logger
	}
	return slog.Default()
}
