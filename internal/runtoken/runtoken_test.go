package runtoken_test

import (
	"testing"

	"github.com/vitkarpov/agentic-ci/internal/runtoken"
)

func TestValid(t *testing.T) {
	key := []byte("0123456789abcdef")
	const id = "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b11"
	token := runtoken.New(key, id)

	if !runtoken.Valid(key, id, token) {
		t.Fatal("Valid(own token) = false")
	}
	for name, tt := range map[string]struct {
		key   []byte
		id    string
		token string
	}{
		"other run":   {key, "0196f6a2-6f5b-7c3e-9a51-6c1f0f6f2b12", token},
		"other key":   {[]byte("fedcba9876543210"), id, token},
		"no key":      {nil, id, runtoken.New(nil, id)},
		"empty token": {key, id, ""},
		"truncated":   {key, id, token[:len(token)-1]},
	} {
		if runtoken.Valid(tt.key, tt.id, tt.token) {
			t.Errorf("%s: Valid() = true, want false", name)
		}
	}
}
