package api

import (
	"strings"
	"testing"
)

func TestVerifySignature(t *testing.T) {
	const (
		secret = "It's a Secret to Everybody"
		body   = "Hello, World!"
		valid  = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	)

	tests := []struct {
		name   string
		secret string
		body   string
		header string
		want   bool
	}{
		{
			name:   "github example",
			secret: secret,
			body:   body,
			header: valid,
			want:   true,
		},
		{
			name:   "wrong secret",
			secret: "other",
			body:   body,
			header: valid,
		},
		{
			name:   "tampered body",
			secret: secret,
			body:   "Hello, World?",
			header: valid,
		},
		{
			name:   "empty header",
			secret: secret,
			body:   body,
			header: "",
		},
		{
			name:   "no sha256=",
			secret: secret,
			body:   body,
			header: "757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17",
		},
		{
			name:   "sha1=",
			secret: secret,
			body:   body,
			header: "sha1=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17",
		},
		{
			name:   "non-hex",
			secret: secret,
			body:   body,
			header: "sha256=zzz",
		},
		{
			name:   "truncated",
			secret: secret,
			body:   body,
			header: valid[:len(valid)-2],
		},
		{
			name:   "uppercase hex",
			secret: secret,
			body:   body,
			header: "sha256=" + strings.ToUpper(strings.TrimPrefix(valid, "sha256=")),
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := verifySignature([]byte(tt.secret), []byte(tt.body), tt.header)
			if got != tt.want {
				t.Errorf("verifySignature(%q, %q, %q) = %v, want %v", tt.secret, tt.body, tt.header, got, tt.want)
			}
		})
	}
}
