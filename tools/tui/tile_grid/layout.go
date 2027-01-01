// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

// Package tile_grid implements a smoothly scrolled grid of tiles of the same
// size, arranged in sections with headers.
package tile_grid

import (
	"sort"
)

// Row is either a section header or a row of tiles
type Row struct {
	Header string
	// The indices of the items whose tiles are in this row
	Items []int
	// The height of a row of tiles
	TileHeight int
}

func (r Row) IsHeader() bool { return r.Header != "" }
func (r Row) Height() int {
	if r.IsHeader() {
		return 1
	}
	return r.TileHeight
}

// Section is a number of consecutive items, with an optional header
type Section struct {
	Header string
	Count  int
}

// Layout arranges the items in the sections into rows. Empty sections are not shown.
func Layout(ncols, tile_height int, sections ...Section) (rows []Row) {
	ncols = max(1, ncols)
	start := 0
	for _, s := range sections {
		if s.Count < 1 {
			continue
		}
		if s.Header != "" {
			rows = append(rows, Row{Header: s.Header})
		}
		end := start + s.Count
		for start < end {
			r := Row{TileHeight: tile_height}
			for ; start < end && len(r.Items) < ncols; start++ {
				r.Items = append(r.Items, start)
			}
			rows = append(rows, r)
		}
	}
	return
}

// PositionOf returns the row and column of the item with the specified index, or -1, -1
func PositionOf(rows []Row, idx int) (row, col int) {
	for r, gr := range rows {
		for c, i := range gr.Items {
			if i == idx {
				return r, c
			}
		}
	}
	return -1, -1
}

// tile_row_from returns the index of the first row of tiles at or after
// (delta > 0) or at or before (delta < 0) the specified row, or -1
func tile_row_from(rows []Row, r, delta int) int {
	for ; r >= 0 && r < len(rows); r += delta {
		if !rows[r].IsHeader() {
			return r
		}
	}
	return -1
}

// MoveVertically returns the index of the item amt rows of tiles below (or
// above if negative) the item idx, keeping the column if possible. Stops at
// the first or last row.
func MoveVertically(rows []Row, idx, amt int) int {
	r, c := PositionOf(rows, idx)
	if r < 0 {
		return idx
	}
	delta := 1
	if amt < 0 {
		delta = -1
	}
	for range max(amt, -amt) {
		next := tile_row_from(rows, r+delta, delta)
		if next < 0 {
			break
		}
		r = next
	}
	items := rows[r].Items
	return items[min(c, len(items)-1)]
}

// row_lines is the geometry of the grid as lines of cells, its rows having
// different heights
type row_lines struct {
	// offsets[i] is the line at the top of row i
	offsets []int
	total   int // the number of lines in all rows
}

func new_row_lines(rows []Row) (ans row_lines) {
	ans.offsets = make([]int, len(rows))
	for i, r := range rows {
		ans.offsets[i] = ans.total
		ans.total += r.Height()
	}
	return
}

// row_at returns the row of the grid containing the specified line and the
// line in that row, or -1 if the line is outside the grid
func (g row_lines) row_at(line int) (row, line_in_row int) {
	if line < 0 || line >= g.total {
		return -1, 0
	}
	row = sort.Search(len(g.offsets), func(i int) bool { return g.offsets[i] > line }) - 1
	return row, line - g.offsets[row]
}

// target_for_row returns the scroll position at which the row with the
// specified top and bottom is entirely visible in a viewport of the specified
// height, scrolling as little as possible from the position pos, or -1 if it
// is already visible
func target_for_row(top, bottom, pos, viewport int) int {
	switch {
	case top < pos:
		return top
	case bottom > pos+viewport:
		return min(top, bottom-viewport)
	}
	return -1
}
