package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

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
