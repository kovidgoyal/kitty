// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package benchmark

import (
	"strings"
	"testing"

	"golang.org/x/sys/unix"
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

func TestBenchmarkHostScreenSize(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		columns, lines           int
		terminal                 unix.Winsize
		want_columns, want_lines int
	}{
		{"neither specified", 0, 0, unix.Winsize{Col: 103, Row: 34}, 103, 34},
		{"both specified", 120, 40, unix.Winsize{Col: 103, Row: 34}, 120, 40},
		{"columns only", 120, 0, unix.Winsize{Col: 103, Row: 34}, 120, 34},
		{"lines only", 0, 40, unix.Winsize{Col: 103, Row: 34}, 103, 40},
		{"columns only without a terminal", 120, 0, unix.Winsize{}, 120, 25},
		{"lines only without a terminal", 0, 40, unix.Winsize{}, 80, 40},
		{"defaults without a terminal", 0, 0, unix.Winsize{}, 80, 25},
		{"terminal reports columns only", 0, 0, unix.Winsize{Col: 103}, 103, 25},
		{"terminal reports lines only", 0, 0, unix.Winsize{Row: 34}, 80, 34},
		{"terminal exceeds pty pixel limits", 0, 0, unix.Winsize{Col: 65535, Row: 65535}, 6553, 3276},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := HostOptions{Columns: tc.columns, Lines: tc.lines}
			opts.resolve_screen_size(tc.terminal)
			if opts.Columns != tc.want_columns || opts.Lines != tc.want_lines {
				t.Fatalf("resolved size %dx%d, want %dx%d", opts.Columns, opts.Lines, tc.want_columns, tc.want_lines)
			}
		})
	}
}
