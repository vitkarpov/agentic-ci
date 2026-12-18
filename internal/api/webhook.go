package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

type pullRequestEvent struct {
	Action string `json:"action"`
	// The PR's number within the repository. With the clone URL it's what a
	// later push to the same PR finds this run by.
	Number      int `json:"number"`
	PullRequest struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Repository struct {
		// What the worker fetches from, e.g.
		// https://github.com/google/uuid.git. Not full_name, google/uuid:
		// that's a name, not something git can fetch.
		CloneURL string `json:"clone_url"`
	} `json:"repository"`
}

// verifySignature reports whether header is a valid "sha256=<hex>" HMAC of body.
func verifySignature(secret, body []byte, header string) bool {
	v, found := strings.CutPrefix(header, "sha256=")
	if !found {
		return false
	}

	got, err := hex.DecodeString(v)
	if err != nil {
		return false
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

const maxGitHubBodySize int64 = 25 << 20

func (s *Server) githubHook(w http.ResponseWriter, r *http.Request) {
	event := r.Header.Get("X-GitHub-Event")
	delivery := r.Header.Get("X-GitHub-Delivery")
	logger := s.logger.With("delivery", delivery, "event", event)

	r.Body = http.MaxBytesReader(w, r.Body, maxGitHubBodySize)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if !verifySignature(s.secret, body, r.Header.Get("X-Hub-Signature-256")) {
		logger.Warn("invalid webhook signature")
		s.writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}

	if event == "ping" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if event != "pull_request" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	var req pullRequestEvent
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if !slices.Contains([]string{"opened", "synchronize", "reopened"}, req.Action) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if req.PullRequest.Head.SHA == "" || req.Repository.CloneURL == "" {
		s.writeError(w, http.StatusBadRequest, "invalid commit or repo")
		return
	}
	// The deduplication key: GitHub reuses it when it redelivers. Without
	// it a redelivery would queue a second run.
	if delivery == "" {
		s.writeError(w, http.StatusBadRequest, "missing X-GitHub-Delivery header")
		return
	}

	d := run.Delivery{ID: delivery, Event: event, Action: req.Action}
	queued := newQueuedRun(req.Repository.CloneURL, req.PullRequest.Head.SHA)
	// Never negative in the store; a payload without a number is a run of no
	// PR, which supersedes nothing.
	queued.PR = max(req.Number, 0)
	rn, created, err := s.store.CreateFromDelivery(r.Context(), d, queued)
	if err != nil {
		logger.Error("create run", "err", err, "run_id", queued.ID)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	// Also for a redelivery: if the first try created the run and died before
	// this, here is where it's caught up. It only ever cancels older runs.
	s.supersede(r.Context(), logger, rn)
	if !created {
		// Same body as the first time: the redelivery is answered as if
		// it were the original request, only the status says it's not new.
		logger.Info("duplicate delivery, run already queued", "run_id", rn.ID)
		s.writeJSON(w, http.StatusOK, rn)
		return
	}
	logger.Info("run queued from webhook", "repo", rn.Repo, "sha", rn.Commit, "run_id", rn.ID, "pr", rn.PR)

	s.writeJSON(w, http.StatusCreated, rn)
}
