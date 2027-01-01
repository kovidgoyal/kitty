// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package choose_app

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/tile_grid"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// tile_geometry is the size of a tile in cells. A tile has a one cell
// border, which is drawn only for the current tile, the icon and the lines
// for the name.
type tile_geometry struct {
	icon_rows, name_lines, content_width int
}

func (t tile_geometry) width() int  { return t.content_width + 2 }
func (t tile_geometry) height() int { return t.icon_rows + t.name_lines + 2 }

const (
	default_icon_rows  = 3
	default_tile_width = 16
	// The largest scale supported by the text sizing protocol, used to draw
	// placeholders for missing icons
	max_icon_rows = 7
	// Narrower tiles cannot show useful names
	min_tile_width = 8
	max_tile_width = 64
)

func new_tile_geometry(icon_rows, width int) tile_geometry {
	return tile_geometry{icon_rows: icon_rows, name_lines: 2, content_width: width - 2}
}

var default_tile_geometry = new_tile_geometry(default_icon_rows, default_tile_width)

func num_grid_columns(width int, tiles tile_geometry) int {
	return max(1, width/tiles.width())
}

// layout_grid arranges the matching items into rows. With sections, the
// recommended items and the others are placed in separate sections.
func layout_grid(items []*item, with_sections bool, ncols int, tiles tile_geometry) []tile_grid.Row {
	if !with_sections {
		return tile_grid.Layout(ncols, tiles.height(), tile_grid.Section{Count: len(items)})
	}
	num_recommended := 0
	for num_recommended < len(items) && items[num_recommended].recommended {
		num_recommended++
	}
	return tile_grid.Layout(
		ncols, tiles.height(), tile_grid.Section{Header: "Recommended", Count: num_recommended},
		tile_grid.Section{Header: utils.IfElse(num_recommended > 0, "Other applications", "All applications"), Count: len(items) - num_recommended})
}

// The id of the smooth scroll region of the grid
const grid_region_id = 1

// The number of lines of the grid the terminal keeps on each side of the
// smooth scroll region, enough for a row of tiles, so that it is restored
// when changing the direction of scrolling
const grid_region_capacity = 8

// The number of lines to scroll per wheel click, when the terminal does not report it
const grid_lines_per_click = 3

// tile_at returns the index of the item whose tile is displayed at the
// specified zero based cell, or -1
func (h *Handler) tile_at(x, y int) int {
	if h.in_command_mode {
		return -1
	}
	idx, _, _ := h.grid.TileAt(x, y)
	return idx
}

// handle_grid_mouse handles scrolling the grid with the mouse, returning true
// if the event was consumed. Must be called inside an atomic update.
func (h *Handler) handle_grid_mouse(ev *loop.MouseEvent) bool {
	if h.in_command_mode {
		h.grid.StopMouse()
		return false
	}
	return h.grid.HandleMouse(h.lp, ev)
}
