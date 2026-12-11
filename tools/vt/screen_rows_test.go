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

func TestRectAsANSI(t *testing.T) {
	s, err := NewScreen(12, 4, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.SetMode(LNM, false)
	p := NewParser(s)
	// a wide char at 1-2, two chars of scale two at 4-5 and 6-7, and a tab from 1 to 8 in the third row
	p.Parse([]byte("a中b\x1b]66;s=2;XY\x07c\n\na\tb\x1b[31mred"))
	for _, tc := range []struct {
		min_y, y_limit, x_start, x_limit int
		expected                         []string
	}{
		// chars cut by the sides are written as the parts in the rectangle
		{0, 3, 2, 12, []string{"\x1b]66;w=2:x=1;中\ab\x1b]66;s=2;XY\ac", "  ", "      b\x1b[31mred\x1b[m"}},
		{0, 3, 0, 2, []string{"a\x1b]66;w=2:c=1;中\a", "  ", "a "}},
		{0, 3, 5, 7, []string{"\x1b]66;w=1:s=2:x=1;X\a\x1b]66;w=1:s=2:c=1;Y\a", "", "  "}},
		// and by the top or bottom
		{1, 2, 5, 8, []string{"\x1b]66;w=1:s=2:x=1:y=1;X\a\x1b]66;w=1:s=2:y=1;Y\a"}},
		// tabs are written as spaces
		{2, 3, 3, 9, []string{"     b"}},
		{2, 3, 0, 12, []string{"a       b\x1b[31mred\x1b[m"}},
		// an empty range of columns gives empty rows
		{0, 2, 5, 5, []string{"", ""}},
	} {
		if diff := cmp.Diff(tc.expected, s.RectAsANSI(tc.min_y, tc.y_limit, uint(tc.x_start), uint(tc.x_limit))); diff != "" {
			t.Fatalf("rect %v:\n%s", tc, diff)
		}
	}
}
