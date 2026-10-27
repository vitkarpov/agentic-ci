package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

func TestCreateRun(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{
			name:       "valid",
			body:       `{"repo":"acme/app","commit":"abc"}`,
			wantStatus: http.StatusCreated,
		},
		{
			name:       "invalid",
			body:       `{"repo`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing commit",
			body:       `{"repo":"acme/app"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "missing repo",
			body:       `{"commit":"abc"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "empty",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := api.NewServer(run.NewMemoryStore())
			req := httptest.NewRequest("POST", "/runs", strings.NewReader(tt.body))
			rec := httptest.NewRecorder()
			srv.Routes().ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("POST /runs %q: status = %d, want %d; body: %s", tt.body, rec.Code, tt.wantStatus, rec.Body)
			}

			if tt.wantStatus == http.StatusCreated {
				var got run.Run
				if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
					t.Fatalf("decode response: %v", err)
				}
				if got.ID == "" {
					t.Errorf("ID is empty, want generated id")
				}
				if got.Status != run.StatusQueued {
					t.Errorf("Status = %q, want %q", got.Status, run.StatusQueued)
				}
				if got.Repo != "acme/app" || got.Commit != "abc" {
					t.Errorf("Repo, Commit = %q, %q, want %q, %q", got.Repo, got.Commit, "acme/app", "abc")
				}
				return
			}

			var got struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if got.Error == "" {
				t.Errorf("error message is empty")
			}
		})
	}
}
