// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
)

var _ = fmt.Print

func TestRowsAsANSIMultilineChars(t *testing.T) {
	s, err := NewScreen(10, 4, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.SetMode(LNM, false)
	p := NewParser(s)
	p.Parse([]byte("x\x1b]66;s=2;ab\x07\n\nnext"))
	for _, tc := range []struct {
		min_y, y_limit int
		expected       []string
	}{
		// the whole char is written with the row it starts in
		{0, 3, []string{"x\x1b]66;s=2;ab\a", " ", "next"}},
		// the rows outside the range are not written, so the part of the char
		// in the range is written
		{1, 3, []string{" \x1b]66;w=1:s=2:y=1;a\a\x1b]66;w=1:s=2:y=1;b\a", "next"}},
		{0, 1, []string{"x\x1b]66;w=1:s=2:r=1;a\a\x1b]66;w=1:s=2:r=1;b\a"}},
	} {
		if diff := cmp.Diff(tc.expected, s.RowsAsANSI(tc.min_y, tc.y_limit)); diff != "" {
			t.Fatalf("rows %d to %d:\n%s", tc.min_y, tc.y_limit, diff)
		}
	}
}
