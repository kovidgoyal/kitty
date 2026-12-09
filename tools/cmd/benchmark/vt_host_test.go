// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"strings"
	"testing"
)

func TestBenchmarkHostTail(t *testing.T) {
	tail := make([]byte, 8)
	var all strings.Builder
	tail_len := 0
	for _, chunk := range []string{"ab", "cdefg", "hi", "jklmnopqrstu", "v", "wxyz", "0123456"} {
		tail_len = append_to_tail(tail, tail_len, []byte(chunk))
		all.WriteString(chunk)
		s := all.String()
		if expected := s[max(0, len(s)-len(tail)):]; string(tail[:tail_len]) != expected {
			t.Fatalf("After appending %q the tail is %q instead of %q", chunk, tail[:tail_len], expected)
		}
	}
}
