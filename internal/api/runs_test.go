package api_test

import (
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
				t.Errorf("POST /run with (body=%+v) status expects %v but %v received", tt.body, tt.wantStatus, rec.Code)
			}
		})
	}
}
