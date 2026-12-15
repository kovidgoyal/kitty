// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"strings"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// Images are shown when the pager shows the scrollback of a kitty window.
// kitty copies the images of the window to the window of the pager and writes
// only their placements in the text of the scrollback, each where it starts,
// with the source rectangle written in full, see grman_pager_placements() in
// kitty/graphics.c. So the pager places the images as if their data was
// transmitted already, and knows the size of an image without it. The pager
// lays the placements out with the text, and places the images that are in
// the view in the terminal, clipped to the view. Virtual placements, which
// images shown with Unicode placeholders use, are sent to the terminal as
// they are read, the placeholders are text.

// The smallest height of a cell in pixels, used to bound the rows that an
// image takes up when reading the input, as the size of a cell is not known then
const min_cell_height = 8

// The most rows an image is assumed to take up when looking for the images
// placed above the rows shown, so that input with absurdly tall images does
// not make the pager lay out all of it. kitty images are at most 10000 pixels
// high. The rows of taller images far below their start are not shown.
const max_image_rows_reach = 10000/min_cell_height + 2

// The most virtual placements sent to the terminal, see Source.VirtualPlacements()
const max_virtual_placements = 4096

// A placement of an image in the input, at the cell of the row of a window and
// of the column of the line when lines are not wrapped, otherwise of the row
type placement struct {
	key      placement_key
	row, col int
	g        vt.GraphicsCommand
}

// What identifies a placement in the input, whatever its layout: the line and
// the number of placements before it in the line
type placement_key struct{ line, n int }

// The rows an image placed by the command can take up at most, up to max_image_rows_reach
func max_image_rows(g *vt.GraphicsCommand) int {
	var ans float64
	switch {
	case g.Num_lines > 0:
		ans = float64(g.Num_lines)
	case g.Num_cells > 0:
		// assuming a cell is no wider than it is tall
		ans = math.Ceil(float64(g.Num_cells)*float64(g.Height)/float64(max(1, g.Width))) + 1
	default:
		ans = float64(g.Height/min_cell_height) + 2
	}
	return int(min(ans, max_image_rows_reach))
}

// The size of the image in pixels, as kitty draws it, see grman_update_layers()
func display_size(g *vt.GraphicsCommand, cw, ch int) (w, h float64) {
	sw, sh := float64(max(1, g.Width)), float64(max(1, g.Height))
	switch {
	case g.Num_lines > 0:
		h = float64(int(g.Num_lines)*ch - int(g.Cell_y_offset))
		if g.Num_cells > 0 {
			w = float64(int(g.Num_cells)*cw - int(g.Cell_x_offset))
		} else {
			w = h * sw / sh
		}
	case g.Num_cells > 0:
		w = float64(int(g.Num_cells)*cw - int(g.Cell_x_offset))
		h = w * sh / sw
	default:
		w, h = sw, sh
	}
	return
}

// The number of rows and columns the image takes up
func (p *placement) extent(cw, ch int) (rows, cols int) {
	w, h := display_size(&p.g, cw, ch)
	rows = int(math.Ceil((float64(p.g.Cell_y_offset) + h) / float64(ch)))
	cols = int(math.Ceil((float64(p.g.Cell_x_offset) + w) / float64(cw)))
	return max(1, rows), max(1, cols)
}

// An image shown in the view, placed at the cell x, y of the view by the escape code cmd
type shown_image struct {
	key  placement_key
	id   uint32
	x, y int
	cmd  string
}

// An image in one direction, horizontal or vertical, as it is clipped: the
// number of cells set by its placement, zero if none, its offset in its first
// cell and its size as drawn, in pixels, its source rectangle, and the size
// of a cell. The source rectangle is cut in proportion to the pixels drawn
// that are cut, and the number of cells, if set, by the cells cut, so that
// the image is drawn at the same scale.
type clip_axis struct {
	cells, offset, src, size uint32
	display                  float64
	cell                     int
}

// Cut n cells from the start
func (a *clip_axis) cut_start(n int) {
	cut := float64(n*a.cell) - float64(a.offset)
	a.offset = 0
	if a.cells > 0 {
		a.cells = uint32(max(0, int(a.cells)-n))
	}
	a.cut(cut, true)
}

// Keep only the first n cells
func (a *clip_axis) keep(n int) {
	limit := float64(n*a.cell) - float64(a.offset)
	if a.display <= limit {
		return
	}
	if a.cells > 0 {
		a.cells = uint32(n)
	}
	a.cut(a.display-limit, false)
}

// Cut px pixels as drawn from the start or the end
func (a *clip_axis) cut(px float64, at_start bool) {
	if px <= 0 {
		return
	}
	if px >= a.display {
		a.display, a.size = 0, 0
		return
	}
	src := uint32(math.Round(px * float64(a.size) / a.display))
	if at_start {
		a.src += src
	}
	a.size -= min(a.size, src)
	a.display -= px
}

// The image placed at the cell x, y of a view of width columns and height
// rows, clipped to the view, or false if none of it is in it
func (p *placement) shown(x, y, columns, height, cw, ch int) (ans shown_image, ok bool) {
	g := p.g
	rows, cols := p.extent(cw, ch)
	if y >= height || x >= columns || y+rows <= 0 || x+cols <= 0 {
		return
	}
	dw, dh := display_size(&g, cw, ch)
	v := clip_axis{cells: g.Num_lines, offset: g.Cell_y_offset, src: g.Y_offset, size: g.Height, display: dh, cell: ch}
	hz := clip_axis{cells: g.Num_cells, offset: g.Cell_x_offset, src: g.X_offset, size: g.Width, display: dw, cell: cw}
	if y < 0 {
		v.cut_start(-y)
		y = 0
	}
	if x < 0 {
		hz.cut_start(-x)
		x = 0
	}
	v.keep(height - y)
	hz.keep(columns - x)
	if v.size == 0 || hz.size == 0 {
		return
	}
	ans = shown_image{key: p.key, id: g.Id, x: x, y: y, cmd: fmt.Sprintf(
		"x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,X=%d,Y=%d,z=%d", hz.src, v.src, hz.size, v.size, hz.cells, v.cells, hz.offset, v.offset, g.Z_index)}
	return ans, true
}

// The images placed in the terminal, by the key of their placement, and the
// placement ids they were given, so that only the images that moved or
// changed are placed again, and those no longer shown are deleted
type images_state struct {
	placed  map[placement_key]shown_image
	ids     map[placement_key]uint32
	next_id uint32
}

// Update the images on the terminal to the images shown
func (self *images_state) update(shown []shown_image, term terminal) {
	if self.placed == nil {
		self.placed, self.ids = map[placement_key]shown_image{}, map[placement_key]uint32{}
	}
	var del strings.Builder
	seen := make(map[placement_key]bool, len(shown))
	for _, s := range shown {
		seen[s.key] = true
		if old, ok := self.placed[s.key]; ok && old == s {
			continue
		}
		pid, ok := self.ids[s.key]
		if !ok {
			self.next_id++
			pid = self.next_id
			self.ids[s.key] = pid
		}
		term.draw(s.x, s.y, fmt.Sprintf("\x1b_Ga=p,q=2,C=1,i=%d,p=%d,%s\x1b\\", s.id, pid, s.cmd))
		self.placed[s.key] = s
	}
	for k, s := range self.placed {
		if !seen[k] {
			fmt.Fprintf(&del, "\x1b_Ga=d,d=i,q=2,i=%d,p=%d\x1b\\", s.id, self.ids[k])
			delete(self.placed, k)
		}
	}
	if del.Len() > 0 {
		term.write(del.String())
	}
}

// The images on the terminal moved with the rows, by n rows up, or columns
// left when horizontal, see app.scroll_smoothly()
func (self *images_state) moved(n int, horizontal bool) {
	for k, s := range self.placed {
		if horizontal {
			s.x -= n
		} else {
			s.y -= n
		}
		self.placed[k] = s
	}
}

// Where the images are on the terminal is not known, so they are all placed
// again, at a position that no image shown has
func (self *images_state) forget_positions() {
	for k, s := range self.placed {
		s.x = math.MinInt
		self.placed[k] = s
	}
}

// The escape code that creates the virtual placement of the command
func virtual_placement(g *vt.GraphicsCommand) string {
	return fmt.Sprintf("\x1b_Ga=p,U=1,q=2,i=%d,p=%d,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d\x1b\\",
		g.Id, g.Placement_id, g.X_offset, g.Y_offset, g.Width, g.Height, g.Num_cells, g.Num_lines)
}
