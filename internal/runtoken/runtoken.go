// Package runtoken issues and checks the tokens a worker reports a run's
// result with: POST /runs/{id}/result, Authorization: Bearer <token>.
//
// A token is HMAC-SHA256 of the run ID and the attempt under a key only the
// control plane has. Nothing is stored: the control plane recomputes the
// token to check it, and a token is good for one attempt of one run only: a
// worker of an attempt that was given up on, whose run has been queued again,
// can't report for the new one. It doesn't expire, but a run accepts one
// result, while it's running.
package runtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

// MinKeyLen is the shortest key New accepts: 128 bits.
const MinKeyLen = 16

// domain separates these MACs from any other use of the same key.
const domain = "agentic-ci run result\x00"

// New returns the token of attempt of run id under key.
func New(key []byte, id string, attempt int) string {
	mac := hmac.New(sha256.New, key)
	// The ID is a UUID and has no NUL: id and attempt can't run together.
	mac.Write([]byte(domain + id + "\x00" + strconv.Itoa(attempt)))
	return hex.EncodeToString(mac.Sum(nil))
}

// Valid reports whether token is the token of attempt of run id under key. With an
// empty key nothing is valid: a control plane without a key accepts no
// results.
func Valid(key []byte, id string, attempt int, token string) bool {
	if len(key) == 0 {
		return false
	}
	// Constant time: a byte-by-byte compare that stops at the first
	// mismatch would let a caller guess the token a byte at a time.
	return hmac.Equal([]byte(New(key, id, attempt)), []byte(token))
}
