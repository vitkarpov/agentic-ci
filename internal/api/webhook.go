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

func (s *Server) githubHook(w http.ResponseWriter, r *http.Request) {
	var maxGitHubBodySize = int64(25 << 20)
	r.Body = http.MaxBytesReader(w, r.Body, maxGitHubBodySize)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid body")
	}
	if !verifySignature(s.secret, body, r.Header.Get("X-Hub-Signature-256")) {
		s.writeError(w, http.StatusUnauthorized, "invalid signature")
	}

	event := r.Header.Get("X-GitHub-Event")
	if event == "ping" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return
	}
	if event != "pull_request" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		return
	}

	var req pullRequestEvent
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.PullRequest.Head.SHA == "" || req.Repository.FullName == "" {
		s.writeError(w, http.StatusBadRequest, "invalid commit or repo")
		return
	}

	if !slices.Contains([]string{"opened", "synchronize", "reopened"}, req.Action) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	rn, err := s.queueRun(r.Context(), req.Repository.FullName, req.PullRequest.Head.SHA)
	if err != nil {
		s.logger.Error("save run", "err", err, "run_id", rn.ID)
		s.writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.logger.Info("run queued from webhook", "delivery", r.Header.Get("X-GitHub-Delivery"), "repo", rn.Repo, "sha", rn.Commit, "run_id", rn.ID)

	s.writeJSON(w, http.StatusCreated, rn)
}
