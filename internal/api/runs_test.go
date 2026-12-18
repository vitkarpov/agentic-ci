package api_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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
			name:       "invalid JSON",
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
			name:       "empty object",
			body:       `{}`,
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := run.NewMemoryStore()
			routes := newTestServer(t, store)
			req := httptest.NewRequest(http.MethodPost, "/runs", strings.NewReader(tt.body))
			rec := httptest.NewRecorder()

			routes.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("POST /runs %q: status = %d, want %d; body: %s", tt.body, rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.wantStatus != http.StatusCreated {
				assertErrorBody(t, rec)
				return
			}

			var got run.Run
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if id, err := uuid.Parse(got.ID); err != nil || id.Version() != 7 {
				t.Errorf("ID = %q, want generated UUIDv7", got.ID)
			}
			if got.Status != run.StatusQueued {
				t.Errorf("Status = %q, want %q", got.Status, run.StatusQueued)
			}
			if got.Repo != "acme/app" || got.Commit != "abc" {
				t.Errorf("Repo, Commit = %q, %q, want %q, %q", got.Repo, got.Commit, "acme/app", "abc")
			}
			wantChecks := []run.Check{
				{Name: "lint", Status: run.StatusQueued},
				{Name: "test", Status: run.StatusQueued},
			}
			if !slices.Equal(got.Checks, wantChecks) {
				t.Errorf("Checks = %+v, want %+v", got.Checks, wantChecks)
			}
		})
	}
}

func TestGetRun(t *testing.T) {
	store := run.NewMemoryStore()
	existing := run.Run{
		ID:        "019a3b2c-4d5e-7f80-9a1b-2c3d4e5f6a7b",
		Repo:      "acme/app",
		Commit:    "123",
		Status:    run.StatusQueued,
		CreatedAt: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC),
	}
	if _, err := store.Create(t.Context(), existing); err != nil {
		t.Fatalf("Create(%+v) error = %v", existing, err)
	}

	tests := []struct {
		name       string
		id         string
		wantStatus int
	}{
		{
			name:       "existing run",
			id:         existing.ID,
			wantStatus: http.StatusOK,
		},
		{
			name:       "missing run",
			id:         "019a3b2c-4d5e-7f80-9a1b-000000000000",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "malformed id",
			id:         "abc",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			routes := newTestServer(t, store)
			req := httptest.NewRequest(http.MethodGet, "/runs/"+tt.id, nil)
			rec := httptest.NewRecorder()

			routes.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Fatalf("GET /runs/%s: status = %d, want %d; body: %s", tt.id, rec.Code, tt.wantStatus, rec.Body)
			}
			if tt.wantStatus != http.StatusOK {
				assertErrorBody(t, rec)
				return
			}

			var got run.Run
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if got.ID != existing.ID {
				t.Errorf("GET /runs/%s: ID = %q, want %q", tt.id, got.ID, existing.ID)
			}
			if got.Repo != existing.Repo {
				t.Errorf("GET /runs/%s: Repo = %q, want %q", tt.id, got.Repo, existing.Repo)
			}
			if got.Commit != existing.Commit {
				t.Errorf("GET /runs/%s: Commit = %q, want %q", tt.id, got.Commit, existing.Commit)
			}
			if got.Status != existing.Status {
				t.Errorf("GET /runs/%s: Status = %q, want %q", tt.id, got.Status, existing.Status)
			}
			if !got.CreatedAt.Equal(existing.CreatedAt) {
				t.Errorf("GET /runs/%s: CreatedAt = %v, want %v", tt.id, got.CreatedAt, existing.CreatedAt)
			}
		})
	}
}

// assertErrorBody checks that the response is a JSON error with a non-empty message.
func assertErrorBody(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()

	var got struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode error response: %v; body: %s", err, rec.Body)
	}
	if got.Error == "" {
		t.Errorf("error message is empty")
	}
}

var (
	testSecret      = []byte("test-secret")
	testRunTokenKey = []byte("test-run-token-key")
)

func newTestServer(t *testing.T, store run.Store) http.Handler {
	t.Helper()
	return api.NewServer(store, slog.New(slog.DiscardHandler), testSecret, testRunTokenKey, nil).Routes()
}
