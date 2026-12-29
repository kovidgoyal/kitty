// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"testing"
)

var _ = fmt.Print

// Check that the cells after the used ones of every row are blank, as LineBuf.used promises
func check_used_cells(t *testing.T, lb *LineBuf, msg, which, when string) {
	t.Helper()
	for row := range lb.ynum {
		for x := uint(lb.used[row]); x < lb.xnum; x++ {
			if c := lb.cells[row*lb.xnum+x]; c != (Cell{}) {
				t.Fatalf("%s %s %s: cell %d of row %d is not blank but only %d cells of the row are used: %v", msg, which, when, x, row, lb.used[row], c)
			}
		}
	}
}

func TestLineBufAddLines(t *testing.T) {
	lb := NewLineBuf(3, 2, nil)
	for range 3 {
		lb.AddLines(1)
		for y := range lb.ynum {
			if lb.line_map[y] != y {
				t.Fatalf("line_map after adding lines: %v", lb.line_map)
			}
		}
	}
	// the added lines are separate from the existing ones
	if err := lb.Line(4).SetText([]rune("xyz"), 0, 3, &Cursor{}); err != nil {
		t.Fatal(err)
	}
	if got := lb.Line(0).String(); got != "" {
		t.Fatalf("line 0 is %q", got)
	}
	if got := lb.Line(4).String(); got != "xyz" {
		t.Fatalf("line 4 is %q", got)
	}
}

func TestLineBufSetLine(t *testing.T) {
	lb := NewLineBuf(3, 2, nil)
	if err := lb.Line(0).SetText([]rune("abc"), 0, 3, &Cursor{}); err != nil {
		t.Fatal(err)
	}
	cp, err := lb.CreateLineCopy(0)
	if err != nil {
		t.Fatal(err)
	}
	if err = lb.SetLine(1, cp); err != nil {
		t.Fatal(err)
	}
	if got := lb.Line(1).String(); got != "abc" {
		t.Fatalf("line 1 is %q", got)
	}
	if err = lb.SetLine(2, cp); err == nil {
		t.Fatal("SetLine() did not fail for an out of bounds line")
	}
	st := lb.TextCache().Styles
	st.GCEnd(st.GCBegin(0), false)
	if err = lb.SetLine(1, cp); err != ErrStaleStyles {
		t.Fatalf("SetLine() with a stale copy returned: %v", err)
	}
}

// Check that the cells after the used ones of every line of the history are blank. Only the first ynum slots of the
// segments can hold lines, the others are never written.
func check_used_history_cells(t *testing.T, hb *HistoryBuf, msg, when string) {
	t.Helper()
	for si, seg := range hb.segments {
		for i := range min(uint(history_segment_size), hb.ynum-uint(si)*history_segment_size) {
			for x := uint(seg.used[i]); x < hb.xnum; x++ {
				if c := seg.cells[i*hb.xnum+x]; c != (Cell{}) {
					t.Fatalf("%s history %s: cell %d of line %d of segment %d is not blank but only %d cells of it are used: %v", msg, when, x, i, si, seg.used[i], c)
				}
			}
		}
	}
}

func TestLineBufUsedCells(t *testing.T) {
	s, err := NewScreen(10, 3, 10)
	if err != nil {
		t.Fatal(err)
	}
	p := new_test_parser(s)
	check := func(y, expected uint) {
		t.Helper()
		if q := s.linebuf.used_cells(y); q != expected {
			t.Fatalf("used cells of line %d: %d != %d", y, q, expected)
		}
		check_used_cells(t, s.linebuf, "TestLineBufUsedCells", "main", "")
		check_used_history_cells(t, s.historybuf, "TestLineBufUsedCells", "")
	}
	check(0, 0)
	p.Parse([]byte("abc"))
	check(0, 3)
	p.Parse([]byte("\r\n世界"))
	check(1, 4)
	p.Parse([]byte("\r\n\r\nx"))
	// scrolled once: the line with abc is in the history and the lines moved up
	check(0, 4)
	check(1, 0)
	check(2, 1)
	if got := s.historybuf.Line(0).String(); got != "abc" {
		t.Fatalf("history line: %q", got)
	}
	// the history slots that lines are pushed into have no cells left from the lines that were there before
	for range 30 {
		p.Parse([]byte("\r\nabcdefghij"))
	}
	p.Parse([]byte("\r\n\r\n\r\nz"))
	check(2, 1)
	for i := range uint(3) {
		if got := s.historybuf.Line(i).String(); got != "" && got != "abcdefghij" {
			t.Fatalf("history line %d: %q", i, got)
		}
	}
	// erasing with the default style leaves no cells used, with another style the blank cells have it
	p.Parse([]byte("\x1b[2J"))
	check(2, 0)
	p.Parse([]byte("\x1b[41m\x1b[2J"))
	check(2, 10)
	if c := s.linebuf.Line(2).Cells[9]; c.W2.Style_idx() == 0 {
		t.Fatalf("erased cell does not have the style of the cursor: %v", c)
	}
	// garbage collection and reading the rows of the history do not mark all the cells of its lines as used
	p.Parse([]byte("\x1b[m\r\nab\r\n\r\n\r\n"))
	hb := s.historybuf
	newest_history_used := func() uint {
		seg, i := hb.segment_for(hb.index_of(0))
		return uint(seg.used[i])
	}
	if q := newest_history_used(); q != 2 {
		t.Fatalf("used cells of the newest history line: %d != 2", q)
	}
	s.GarbageCollectTextCache()
	s.GarbageCollectStyleTable()
	s.garbage_collect_hyperlink_pool(true)
	_ = hb.row_cells(0)
	if q := newest_history_used(); q != 2 {
		t.Fatalf("used cells of the newest history line after garbage collection: %d != 2", q)
	}
	check(2, 0)
}

func TestUnlimitedScrollback(t *testing.T) {
	s, err := NewScreen(10, 3, UnlimitedScrollback)
	if err != nil {
		t.Fatal(err)
	}
	s.SetMode(LNM, false)
	// more lines than fit in a few segments, every other one too long for a row
	const n = 3*history_segment_size + 7
	line := func(i int) string {
		if i%2 == 0 {
			return fmt.Sprintf("%d", i)
		}
		return fmt.Sprintf("%d-123456789", i)
	}
	for i := range n {
		s.Draw([]rune(line(i) + "\n"))
	}
	check := func(columns uint) {
		t.Helper()
		// the rows from the oldest, joining the rows that continue a line
		var lines []string
		for y := -int(s.ScrollbackCount()); y < int(s.Cursor.Y); y++ {
			text := s.range_line(y).String()
			if s.IsRowContinued(y) {
				lines[len(lines)-1] += text
			} else {
				lines = append(lines, text)
			}
		}
		if len(lines) != n {
			t.Fatalf("%d lines at %d columns, not %d", len(lines), columns, n)
		}
		for i, l := range lines {
			if l != line(i) {
				t.Fatalf("line %d at %d columns is %q, not %q", i, columns, l, line(i))
			}
		}
	}
	check(10)
	for _, columns := range []uint{4, 13, 10} {
		if err := s.Resize(3, columns); err != nil {
			t.Fatal(err)
		}
		check(columns)
	}
}

// At least the specified cells are copied, and nothing is written outside the line, whatever its alignment
func TestCopyCellsToHistory(t *testing.T) {
	const padding = 8
	marker := Cell{Ch: 1, W1: 2, W2: 3}
	src := make([]Cell, 40+padding)
	for i := range src {
		src[i] = Cell{Ch: Ch(100 + i), W1: CellWord1(200 + i), W2: CellWord2(300 + i)}
	}
	buf := make([]Cell, len(src)+2*padding)
	for offset := range padding {
		for width := range 40 {
			for num := range width + 1 {
				for i := range buf {
					buf[i] = marker
				}
				from, start := src[offset/2:offset/2+width], padding+offset
				copy_cells_to_history(buf[start:start+width], from, uint(num))
				finish_history_writes()
				for i, c := range buf {
					x := i - start
					in_line := 0 <= x && x < width
					// the cells of the line from num on can also be copied, even partially, as they are blank in actual use
					if (in_line && x < num && c != from[x]) || (!in_line && c != marker) {
						t.Fatalf("offset: %d width: %d num: %d: wrong cell at %d: %v", offset, width, num, x, c)
					}
				}
			}
		}
	}
}
