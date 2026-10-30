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
)

type pullRequestEvent struct {
	Action      string `json:"action"`
	PullRequest struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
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
	logger := s.logger.With("delivery", r.Header.Get("X-GitHub-Delivery"), "event", event)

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
	if req.PullRequest.Head.SHA == "" || req.Repository.FullName == "" {
		s.writeError(w, http.StatusBadRequest, "invalid commit or repo")
		return
	}

	rn, err := s.queueRun(r.Context(), req.Repository.FullName, req.PullRequest.Head.SHA)
	if err != nil {
		logger.Error("create run", "err", err)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	logger.Info("run queued from webhook", "repo", rn.Repo, "sha", rn.Commit, "run_id", rn.ID)

	s.writeJSON(w, http.StatusCreated, rn)
}
