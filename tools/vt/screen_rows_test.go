// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"slices"
	"strings"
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
	p := new_test_parser(s)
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
	p := new_test_parser(s)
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

func TestPaddedRowsAsANSI(t *testing.T) {
	src, err := NewScreen(16, 10, 10)
	if err != nil {
		t.Fatal(err)
	}
	src.SetMode(LNM, false)
	// wide, scaled, wrapped, tabs, formatting, hyperlinks and emoji
	new_test_parser(src).Parse([]byte("a中b\x1b]66;s=2;XY\x07c\x1b[44m bg \x1b[m\n\n0123456789abcdefWRAP\n\x1b[31ma\tb\x1b[m\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\\n❤️\x1b]66;s=3;Z\x07end\n\n\nlast"))
	// rows outside of the screen and its scrollback are blank
	if got := src.PaddedRowsAsANSI(-20, -19, 2, 6); !slices.Equal(got, []string{"    "}) {
		t.Fatalf("a row above the scrollback is %#v", got)
	}
	if got := src.PaddedRowsAsANSI(8, 11, 2, 6); !slices.Equal(got, []string{"st  ", "    ", "    "}) {
		t.Fatalf("the rows at the end of the screen are %#v", got)
	}
	for _, cols := range [][2]uint{{0, 16}, {2, 9}, {5, 7}, {1, 16}} {
		width := cols[1] - cols[0]
		// the rows written from the top, as when all rows are drawn, on a
		// blank screen, or one with other text
		// skip_row, if not negative, is not written
		paint := func(junk bool, skip_row int) *Screen {
			dest, err := NewScreen(width, src.lines, 0)
			if err != nil {
				t.Fatal(err)
			}
			p := new_test_parser(dest)
			if junk {
				for y := range src.lines {
					p.Parse(fmt.Appendf(nil, "\x1b[%d;1H\x1b[45m%s", y+1, strings.Repeat("J", int(width))))
				}
				// including multiline chars, whose parts in the rows not
				// written yet are replaced as well
				p.Parse([]byte("\x1b[m\x1b[2;1H\x1b]66;s=2;JK\x07\x1b[5;2H\x1b]66;s=3;L\x07"))
			}
			for y, row := range src.PaddedRowsAsANSI(0, int(src.lines), cols[0], cols[1]) {
				if y != skip_row {
					p.Parse(fmt.Appendf(nil, "\x1b[%d;1H%s", y+1, row))
				}
			}
			return dest
		}
		expected, actual := paint(false, -1), paint(true, -1)
		for y := range src.lines {
			if e, a := expected.RowsAsANSI(int(y), int(y)+1), actual.RowsAsANSI(int(y), int(y)+1); !slices.Equal(e, a) {
				t.Fatalf("columns %v, row %d is %#v not %#v", cols, y, a, e)
			}
			// a row written on its own, after the others, in place of blank
			// cells, as are the rows that scroll into view
			dest := paint(false, int(y))
			p := new_test_parser(dest)
			p.Parse(fmt.Appendf(nil, "\x1b[%d;1H%s", y+1, src.PaddedRowsAsANSI(int(y), int(y)+1, cols[0], cols[1])[0]))
			for other := range src.lines {
				if e, a := expected.RowsAsANSI(int(other), int(other)+1), dest.RowsAsANSI(int(other), int(other)+1); !slices.Equal(e, a) {
					t.Fatalf("columns %v, row %d is %#v not %#v, after writing row %d on its own", cols, other, a, e, y)
				}
			}
			// and are the cells of the rows of the source, followed by blank
			// cells, which have no formatting, reset in a different way
			visible := func(row string) string {
				row = strings.TrimRight(row, " ")
				row = strings.TrimSuffix(strings.TrimSuffix(row, "\x1b[m"), "\x1b[49m")
				return strings.TrimRight(row, " ")
			}
			if e, a := src.RectAsANSI(int(y), int(y)+1, cols[0], cols[1]), expected.RectAsANSI(int(y), int(y)+1, 0, width); visible(a[0]) != visible(e[0]) {
				t.Fatalf("columns %v, row %d is %#v not %#v", cols, y, a, e)
			}
		}
	}
}

func TestPaddedRowsAsANSIRestyled(t *testing.T) {
	s, err := NewScreen(8, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	s.SetMode(LNM, false)
	new_test_parser(s).Parse([]byte("ab\x1b[1mcd\x1b[m\nxyz"))
	// make cells 1 to 2 of the first row reverse, the others are unchanged
	restyle := func(y int, x uint, st *CellStyle) {
		if y == 0 && 1 <= x && x <= 2 {
			st.Attrs.Set_reverse(1)
		}
	}
	expected := []string{"a\x1b[7mb\x1b[22;1mc\x1b[27md\x1b[m    ", "xyz     "}
	if diff := cmp.Diff(expected, s.PaddedRowsAsANSIRestyled(0, 2, 0, 8, restyle)); diff != "" {
		t.Fatalf("restyled rows:\n%s", diff)
	}
	if diff := cmp.Diff([]string{"ab\x1b[22;1mcd\x1b[m    ", "xyz     "}, s.PaddedRowsAsANSI(0, 2, 0, 8)); diff != "" {
		t.Fatalf("rows:\n%s", diff)
	}
}
