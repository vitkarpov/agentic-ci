package api_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/run"
)

func sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func prEvent(action, repo, sha string) string {
	return fmt.Sprintf(`{"action":%q,"pull_request":{"head":{"sha":%q}},"repository":{"full_name":%q}}`,
		action, sha, repo)
}

// countingStore wraps a Store and counts Create calls, so tests can check
// that rejected requests didn't create anything.
type countingStore struct {
	run.Store
	creates int
}

func (s *countingStore) Create(ctx context.Context, r run.Run) (run.Run, error) {
	s.creates++
	return s.Store.Create(ctx, r)
}

func TestGitHubHook(t *testing.T) {
	opened := prEvent("opened", "acme/app", "abc123")

	tests := []struct {
		name        string
		event       string
		body        string
		signature   string // "" = sign body with testSecret
		noSignature bool   // don't send the signature header at all
		wantStatus  int
	}{
		{
			name:       "opened",
			event:      "pull_request",
			body:       opened,
			wantStatus: http.StatusCreated,
		},
		{
			name:       "synchronize",
			event:      "pull_request",
			body:       prEvent("synchronize", "acme/app", "abc123"),
			wantStatus: http.StatusCreated,
		},
		{
			name:       "reopened",
			event:      "pull_request",
			body:       prEvent("reopened", "acme/app", "abc123"),
			wantStatus: http.StatusCreated,
		},
		{
			name:       "wrong secret",
			event:      "pull_request",
			body:       opened,
			signature:  sign([]byte("wrong-secret"), []byte(opened)),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:        "no signature header",
			event:       "pull_request",
			body:        opened,
			noSignature: true,
			wantStatus:  http.StatusUnauthorized,
		},
		{
			name:       "garbage signature",
			event:      "pull_request",
			body:       opened,
			signature:  "sha256=00",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "tampered body",
			event:      "pull_request",
			body:       prEvent("opened", "evil/app", "abc123"),
			signature:  sign(testSecret, []byte(opened)),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "unsigned ping",
			event:      "ping",
			body:       `{"zen":"Keep it logically awesome."}`,
			signature:  "sha256=00",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "ping",
			event:      "ping",
			body:       `{"zen":"Keep it logically awesome."}`,
			wantStatus: http.StatusOK,
		},
		{
			name:       "other event",
			event:      "issues",
			body:       `{"action":"opened"}`,
			wantStatus: http.StatusAccepted,
		},
		{
			name:       "closed",
			event:      "pull_request",
			body:       prEvent("closed", "acme/app", "abc123"),
			wantStatus: http.StatusAccepted,
		},
		{
			name:       "invalid JSON",
			event:      "pull_request",
			body:       `{"action`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing sha",
			event:      "pull_request",
			body:       prEvent("opened", "acme/app", ""),
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing repo",
			event:      "pull_request",
			body:       prEvent("opened", "", "abc123"),
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "body too large",
			event:      "pull_request",
			body:       strings.Repeat("a", 25<<20+1),
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &countingStore{Store: run.NewMemoryStore()}
			srv := newTestServer(t, store)

			req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(tt.body))
			req.Header.Set("X-GitHub-Event", tt.event)
			if !tt.noSignature {
				sig := tt.signature
				if sig == "" {
					sig = sign(testSecret, []byte(tt.body))
				}
				req.Header.Set("X-Hub-Signature-256", sig)
			}
			rec := httptest.NewRecorder()

			srv.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("POST /webhooks/github (%s): status = %d, want %d; body: %.200s",
					tt.event, rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.wantStatus != http.StatusCreated {
				if store.creates != 0 {
					t.Errorf("store.Create called %d times, want 0", store.creates)
				}
				if tt.wantStatus >= http.StatusBadRequest {
					assertErrorBody(t, rec)
				}
				return
			}

			var got run.Run
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got.Repo != "acme/app" || got.Commit != "abc123" {
				t.Errorf("Repo, Commit = %q, %q, want %q, %q", got.Repo, got.Commit, "acme/app", "abc123")
			}
			if got.Status != run.StatusQueued {
				t.Errorf("Status = %q, want %q", got.Status, run.StatusQueued)
			}

			saved, err := store.GetByID(t.Context(), got.ID)
			if err != nil {
				t.Fatalf("GetByID(%q) error = %v, want saved run", got.ID, err)
			}
			if saved.Repo != got.Repo || saved.Commit != got.Commit {
				t.Errorf("saved run = %+v, want %+v", saved, got)
			}
		})
	}
}
