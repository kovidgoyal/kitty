// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package tile_grid

import (
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/scrolling"
)

// Grid is a grid of tiles, scrolled smoothly, pixel by pixel, using the
// smooth scrolling protocol, by a scrolling.Scroller whose lines are the
// lines of cells of the grid. Scrolling does not change the current item,
// which can be scrolled out of view. There is a scroll indicator in the
// column after the grid. Call SetRows() and SetGeometry() before drawing it.
type Grid struct {
	Scroller  scrolling.Scroller
	Indicator scrolling.Indicator
	// The number of lines to scroll per wheel click, when the terminal does not report it
	LinesPerClick float64
	Rows          []Row
	// The zero based column of the left edge of the tiles in the first
	// column and the width of a tile
	Left, TileWidth int

	lines row_lines
}

// SetRows sets the rows of the grid, call SetGeometry() afterwards
func (g *Grid) SetRows(rows []Row) {
	g.Rows = rows
	g.lines = new_row_lines(rows)
	g.Scroller.SetNumLines(g.lines.total)
}

// SetGeometry places the grid in the specified zero based rows of the
// screen, with columns of the specified width centered horizontally. The
// scroll indicator is in the last column of the screen.
func (g *Grid) SetGeometry(top, height, ncols, tile_width int, sz loop.ScreenSize) {
	x := IndicatorColumn(int(sz.WidthCells))
	g.TileWidth = tile_width
	g.Left = 1 + max(0, AvailableWidth(int(sz.WidthCells))-ncols*tile_width)/2
	// The scroll region is the grid, up to the scroll indicator
	g.Scroller.SetGeometry(0, top, x, max(0, height), int(sz.CellHeight))
	g.Indicator.SetGeometry(x, top, max(0, height), int(sz.CellWidth), int(sz.CellHeight))
}

// IndicatorColumn returns the zero based column of the scroll indicator, the rightmost column
func IndicatorColumn(screen_width int) int { return max(0, screen_width-1) }

// AvailableWidth is the width available for tiles, which start in the second
// column and end with an empty column before the scroll indicator
func AvailableWidth(screen_width int) int { return max(1, IndicatorColumn(screen_width)-2) }

// RowAt returns the index of the row containing the specified line of the
// grid and the line in that row, or -1 if the line is outside the grid
func (g *Grid) RowAt(line int) (row, line_in_row int) { return g.lines.row_at(line) }

func (g *Grid) DrawIndicator(lp *loop.Loop) {
	g.Indicator.SetFromScroller(&g.Scroller)
	g.Indicator.Draw(lp)
}

// ScrollTo scrolls the grid to the specified position in pixels, must be
// called inside an atomic update
func (g *Grid) ScrollTo(lp *loop.Loop, pos int) {
	if g.Scroller.ScrollTo(lp, pos) {
		g.DrawIndicator(lp)
	}
}

// Contains returns whether the zero based cell is in the area of the grid,
// including the scroll indicator
func (g *Grid) Contains(x, y int) bool {
	top := g.Scroller.Top()
	return y >= top && y < top+g.Scroller.Height() && x >= 0 && x <= g.Scroller.Width()
}

// TileAt returns the index of the item whose tile is displayed at the
// specified zero based cell and the position of the cell in the tile, or -1
func (g *Grid) TileAt(x, y int) (idx, tile_x, tile_y int) {
	if !g.Contains(x, y) || x >= g.Scroller.Width() || x < g.Left || g.TileWidth < 1 {
		return -1, 0, 0
	}
	r, k := g.RowAt(g.Scroller.LineAtRow(y - g.Scroller.Top()))
	if r < 0 {
		return -1, 0, 0
	}
	c := (x - g.Left) / g.TileWidth
	if items := g.Rows[r].Items; c < len(items) {
		return items[c], (x - g.Left) % g.TileWidth, k
	}
	return -1, 0, 0
}

// HandleMouse handles dragging the thumb of the scroll indicator, clicking in
// its track and the mouse wheel over the grid. Returns true if the event was
// consumed. Must be called inside an atomic update.
func (g *Grid) HandleMouse(lp *loop.Loop, ev *loop.MouseEvent) bool {
	if len(g.Rows) == 0 {
		g.StopMouse()
		return false
	}
	consumed, changed := g.Indicator.HandleMouse(ev, scrolling.IndicatorActions{
		ScrollTo: func(pos int) { g.ScrollTo(lp, pos) },
		Page: func(direction int) {
			g.ScrollTo(lp, g.Scroller.Position()+direction*max(1, g.Scroller.Height()-1)*g.Scroller.CellHeight())
		},
	})
	if changed {
		g.DrawIndicator(lp)
	}
	if on_indicator, _ := g.Indicator.HitTest(ev); consumed || on_indicator {
		return true
	}
	if g.Contains(ev.Cell.X, ev.Cell.Y) {
		if is_wheel, scrolled := g.Scroller.HandleWheel(lp, ev, max(1, g.LinesPerClick)); is_wheel {
			if scrolled {
				g.DrawIndicator(lp)
			}
			return true
		}
	}
	return false
}

// StopMouse stops dragging and hovering the scroll indicator, for instance, when the grid is not shown
func (g *Grid) StopMouse() { g.Indicator.Dragging, g.Indicator.Hovering = false, false }

// UpdatePointerShape sets the shape of the mouse pointer, which is at the
// specified zero based cell, for the grid and the scroll indicator. Outside
// them it does nothing.
func (g *Grid) UpdatePointerShape(lp *loop.Loop, x, y int) {
	ps := loop.DEFAULT_POINTER
	idx, _, _ := g.TileAt(x, y)
	switch {
	case g.Indicator.Dragging:
		ps = loop.GRABBING_POINTER
	case g.Indicator.Hovering:
		ps = loop.GRAB_POINTER
	case idx > -1:
		ps = loop.POINTER_POINTER
	default:
		if !g.Contains(x, y) {
			return
		}
	}
	if ps == loop.DEFAULT_POINTER {
		lp.ClearPointerShapes()
	} else if cur, has := lp.CurrentPointerShape(); !has || cur != ps {
		lp.PopPointerShape()
		lp.PushPointerShape(ps)
	}
}

// EnsureVisible scrolls the grid so that the specified item is visible. When
// scrolling up to it, the header of its section is shown too. Must be called
// inside an atomic update, after the grid is drawn.
func (g *Grid) EnsureVisible(lp *loop.Loop, idx int) {
	r, _ := PositionOf(g.Rows, idx)
	if r < 0 {
		return
	}
	ch := g.Scroller.CellHeight()
	top, bottom := g.lines.offsets[r], g.lines.offsets[r]+g.Rows[r].Height()
	pos := g.Scroller.Position()
	if top*ch < pos && r > 0 && g.Rows[r-1].IsHeader() {
		top = g.lines.offsets[r-1]
	}
	// Positions in pixels, so that a row partially visible is scrolled into view
	if target := target_for_row(top*ch, bottom*ch, pos, g.Scroller.Height()*ch); target > -1 {
		g.ScrollTo(lp, target)
	}
}
