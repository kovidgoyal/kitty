// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"testing"
)

// Empty regions must not mark the cells of blank lines as used. That is internal to the Go Screen, the rest of the
// behavior of DECCARA is tested by deccara_redraw in screen_tests.json
func TestDECCARAEmptyRegionUsedCells(t *testing.T) {
	for name, seq := range map[string]string{
		"rectangle": "\x1b[2*x\x1b[3;5;4;2;1$r",
		"stream":    "\x1b[3;5;3;2;1$r",
	} {
		s, err := NewScreen(6, 4, 0)
		if err != nil {
			t.Fatal(err)
		}
		new_test_parser(s).Parse([]byte(seq))
		for y := range s.lines {
			if used := s.linebuf.used_cells(y); used != 0 {
				t.Errorf("%s: line %d has %d used cells, expected none", name, y, used)
			}
		}
	}
}
