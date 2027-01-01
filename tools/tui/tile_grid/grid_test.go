// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tile_grid

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

func TestTileGridLayout(t *testing.T) {
	rows := Layout(3, 7, Section{"A", 2}, Section{"empty", 0}, Section{"B", 5})
	expected := []Row{{Header: "A"}, {Items: []int{0, 1}, TileHeight: 7}, {Header: "B"}, {Items: []int{2, 3, 4}, TileHeight: 7}, {Items: []int{5, 6}, TileHeight: 7}}
	if diff := cmp.Diff(expected, rows); diff != "" {
		t.Fatalf("Incorrect layout:\n%s", diff)
	}
	if n := len(Layout(3, 7, Section{"", 7})); n != 3 {
		t.Fatalf("Incorrect number of rows without headers: %d", n)
	}
	for _, tc := range []struct{ idx, amt, expected int }{
		{0, 1, 2}, {1, 1, 3}, {2, -1, 0}, {4, -1, 1}, {4, 1, 6}, {3, 1, 6}, {2, 1, 5},
		{0, 10, 5}, {6, -10, 1}, {0, -1, 0}, {6, 1, 6}, {9, 1, 9},
	} {
		if actual := MoveVertically(rows, tc.idx, tc.amt); actual != tc.expected {
			t.Errorf("Moving %d from %d gave %d instead of %d", tc.amt, tc.idx, actual, tc.expected)
		}
	}
	g := Grid{}
	g.SetRows(rows)
	if diff := cmp.Diff([]int{0, 1, 8, 9, 16}, g.lines.offsets); diff != "" || g.lines.total != 23 {
		t.Fatalf("Incorrect offsets: %d\n%s", g.lines.total, diff)
	}
	for line, expected := range map[int][2]int{-1: {-1, 0}, 0: {0, 0}, 1: {1, 0}, 7: {1, 6}, 8: {2, 0}, 22: {4, 6}, 23: {-1, 0}} {
		if r, k := g.RowAt(line); r != expected[0] || k != expected[1] {
			t.Fatalf("Incorrect row for line %d: (%d, %d) != %v", line, r, k, expected)
		}
	}
	// 3 columns of width 10 centered in the 41 - 3 cells available
	g.SetGeometry(5, 10, 3, 10, loop.ScreenSize{WidthCells: 41, HeightCells: 20, CellWidth: 10, CellHeight: 20})
	for _, tc := range []struct{ x, y, idx, tx, ty int }{
		{5, 6, 0, 0, 0}, {16, 8, 1, 1, 2}, {4, 6, -1, 0, 0}, {5, 5, -1, 0, 0}, {5, 4, -1, 0, 0}, {25, 6, -1, 0, 0}, {34, 14, 4, 9, 0}, {34, 15, -1, 0, 0},
	} {
		if idx, tx, ty := g.TileAt(tc.x, tc.y); idx != tc.idx || tx != tc.tx || ty != tc.ty {
			t.Errorf("Incorrect tile at (%d, %d): %d (%d, %d)", tc.x, tc.y, idx, tx, ty)
		}
	}
	empty := Grid{}
	if r, _ := empty.RowAt(0); r != -1 {
		t.Fatalf("Empty grid has a row")
	}
	// Scrolling a row into view
	for _, tc := range []struct{ top, bottom, pos, viewport, expected int }{
		{10, 17, 5, 15, -1},
		{10, 17, 12, 15, 10},
		{10, 17, 0, 15, 2},
		// Rows taller than the viewport show their top
		{10, 30, 0, 15, 10},
	} {
		if got := target_for_row(tc.top, tc.bottom, tc.pos, tc.viewport); got != tc.expected {
			t.Fatalf("Incorrect scroll target for %v: %d", tc, got)
		}
	}
}
