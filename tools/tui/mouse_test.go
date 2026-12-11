// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tui

import (
	"fmt"
	"testing"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// A line with cells from 0 to 9, lines are ordered by y
type test_line struct{ y int }

func (self test_line) LessThan(other LinePos) bool { return self.y < other.(test_line).y }
func (self test_line) Equal(other LinePos) bool    { return self.y == other.(test_line).y }
func (self test_line) MinX() int                   { return 0 }
func (self test_line) MaxX() int                   { return 9 }

func TestMouseSelectionLineBounds(t *testing.T) {
	const cell_width = 10
	// a mouse event at the left or right half of the cell x
	at := func(x int, left bool) *loop.MouseEvent {
		ev := &loop.MouseEvent{}
		ev.Cell.X, ev.Pixel.X = x, x*cell_width+cell_width-1
		if left {
			ev.Pixel.X = x * cell_width
		}
		return ev
	}
	line := test_line{0}
	for _, tc := range []struct {
		start_x, end_x       int
		start_left, end_left bool
		first, last          int
	}{
		// from the left half of a cell to its right half selects it, in either direction
		{3, 3, true, false, 3, 3},
		{3, 3, false, true, 3, 3},
		// within a half of a cell selects nothing
		{3, 3, true, true, -1, -1},
		{3, 3, false, false, -1, -1},
		// the cells whose middles are passed, in either direction
		{2, 5, false, true, 3, 4},
		{5, 2, true, false, 3, 4},
		{2, 5, true, false, 2, 5},
		{5, 2, false, true, 2, 5},
		// passing the middle of a single cell selects it
		{2, 4, false, true, 3, 3},
		{4, 2, true, false, 3, 3},
		// passing no middles selects nothing
		{2, 3, false, true, -1, -1},
		{3, 2, true, false, -1, -1},
		// starting beyond the end of the line includes its last cell
		{12, 5, true, true, 5, 9},
		{12, 5, false, true, 5, 9},
	} {
		var ms MouseSelection
		ms.StartNewSelection(at(tc.start_x, tc.start_left), line, 0, 0, cell_width, cell_width)
		ms.Update(at(tc.end_x, tc.end_left), line)
		if first, last := ms.LineBounds(line); first != tc.first || last != tc.last {
			t.Errorf("selecting from cell %d (left half: %v) to cell %d (left half: %v) selected %d to %d, not %d to %d",
				tc.start_x, tc.start_left, tc.end_x, tc.end_left, first, last, tc.first, tc.last)
		}
	}
}
