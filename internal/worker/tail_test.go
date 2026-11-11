package worker

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTail(t *testing.T) {
	tests := []struct {
		name      string
		max       int
		writes    []string
		want      string
		truncated bool
	}{
		{"empty", 4, nil, "", false},
		{"fits", 4, []string{"ab", "cd"}, "abcd", false},
		{"keeps the end", 4, []string{"abc", "def"}, "cdef", true},
		{"many small writes", 3, strings.Split("abcdefghij", ""), "hij", true},
		{"one big write", 3, []string{"abcdefghij"}, "hij", true},
		// "é" is 2 bytes: a 3-byte cut of "aéé" starts in the middle of the
		// first one.
		{"doesn't split a character", 3, []string{"aéé"}, "é", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tl := newTail(tt.max)
			for _, w := range tt.writes {
				if n, err := tl.Write([]byte(w)); n != len(w) || err != nil {
					t.Fatalf("Write(%q) = %d, %v", w, n, err)
				}
			}
			got, truncated := tl.String()
			if got != tt.want || truncated != tt.truncated {
				t.Errorf("String() = %q, %v, want %q, %v", got, truncated, tt.want, tt.truncated)
			}
			if !utf8.ValidString(got) {
				t.Errorf("String() = %q, not valid UTF-8", got)
			}
		})
	}
}
