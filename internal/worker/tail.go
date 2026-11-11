package worker

import (
	"sync"
	"unicode/utf8"
)

// tail is an io.Writer that keeps only the last max bytes written to it.
// Safe for concurrent use: stdout and stderr of a command write to it from
// different goroutines.
type tail struct {
	mu        sync.Mutex
	max       int
	buf       []byte
	truncated bool
}

func newTail(maxBytes int) *tail {
	return &tail{max: maxBytes}
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	t.buf = append(t.buf, p...)
	// Trim when it's twice the limit, not on every write: copying max bytes
	// per write would be quadratic.
	if len(t.buf) > 2*t.max {
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-t.max:]...)
		t.truncated = true
	}
	return n, nil
}

// String returns the last max bytes, starting at a UTF-8 character boundary,
// and whether anything before them was dropped.
func (t *tail) String() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, truncated := t.buf, t.truncated
	if len(b) > t.max {
		b, truncated = b[len(b)-t.max:], true
	}
	if truncated {
		// The cut may have split a character; JSON would turn its pieces
		// into U+FFFD.
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.RuneStart(b[0]); i++ {
			b = b[1:]
		}
	}
	return string(b), truncated
}
