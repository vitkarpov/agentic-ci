package runtoken_test

import (
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/runtoken"
)

func TestValid(t *testing.T) {
	key := []byte("0123456789abcdef")
	const id = "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b11"
	token := runtoken.New(key, id, 0)

	if !runtoken.Valid(key, id, 0, token) {
		t.Fatal("Valid(own token) = false")
	}
	for name, tt := range map[string]struct {
		key     []byte
		id      string
		attempt int
		token   string
	}{
		"other run":     {key, "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b12", 0, token},
		"other attempt": {key, id, 1, token},
		"other key":     {[]byte("fedcba9876543210"), id, 0, token},
		"no key":        {nil, id, 0, runtoken.New(nil, id, 0)},
		"empty token":   {key, id, 0, ""},
		"truncated":     {key, id, 0, token[:len(token)-1]},
	} {
		if runtoken.Valid(tt.key, tt.id, tt.attempt, tt.token) {
			t.Errorf("%s: Valid() = true, want false", name)
		}
	}
}
