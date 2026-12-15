// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"strconv"
	"testing"
)

// Histories of sizes around that of a segment keep their last lines, and the
// last segment has room for only the lines that are left
func TestHistoryBufSegments(t *testing.T) {
	for _, size := range []uint{1, 2, history_segment_size - 1, history_segment_size, history_segment_size + 1, 2*history_segment_size + 3} {
		hb, err := NewHistoryBuf(8, size, nil)
		if err != nil {
			t.Fatal(err)
		}
		lb := NewLineBuf(8, 1, hb.TextCache())
		num := 2*size + 5
		for i := range num {
			line := lb.Line(0)
			line.ClearText(0, 8, 0)
			for x, ch := range strconv.Itoa(int(i)) {
				line.Cells[x].SetChar(ch)
			}
			if err = hb.Push(line); err != nil {
				t.Fatal(err)
			}
		}
		if hb.Count() != size {
			t.Fatalf("history of %d lines has %d lines", size, hb.Count())
		}
		for lnum := range size {
			if got, want := hb.Line(lnum).String(), strconv.Itoa(int(num-1-lnum)); got != want {
				t.Fatalf("history of %d lines: line %d is %q not %q", size, lnum, got, want)
			}
		}
		cells := 0
		for _, s := range hb.segments {
			cells += len(s.cells)
		}
		if cells != int(8*size) {
			t.Fatalf("history of %d lines has room for %d cells", size, cells)
		}
	}
}
