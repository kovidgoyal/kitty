// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// When the pager shows the scrollback of a kitty window, kitty copies the
// images of the window to the window of the pager and writes only their
// placements in the text of the scrollback, each where it starts, with the
// source rectangle written in full, see grman_pager_placements() in
// kitty/graphics.c. So the pager places the images as if their data was
// transmitted already, and knows the size of an image without it. Other input
// transmits its images, which the source keeps as the terminal would, and
// notes the image each command placed, with its size, see vt.Images. The
// pager transmits an image to the terminal when it first places it. The pager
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

// The placement ids the pager gives the images it places start after this,
// as programs usually use small ones, which the virtual placements of the
// input keep, see virtual_placement()
const first_placement_id = 1 << 30

// The most virtual placements sent to the terminal, see Source.VirtualPlacements()
const max_virtual_placements = 4096

// A placement of an image in the input, at the cell of the row of a window and
// of the column of the line when lines are not wrapped, otherwise of the row
type placement struct {
	// The number of the graphics command that placed the image, counting
	// from 1, which identifies the placement whatever the layout
	n        int
	row, col int
	// The image to transmit to the terminal, zero if it has it, see vt.Images
	image uint64
	g     vt.GraphicsCommand
}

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
	g := p.cmd(cw, ch)
	w, h := display_size(&g, cw, ch)
	rows = int(math.Ceil((float64(g.Cell_y_offset) + h) / float64(ch)))
	cols = int(math.Ceil((float64(g.Cell_x_offset) + w) / float64(cw)))
	return max(1, rows), max(1, cols)
}

// The command that placed the image, with its offsets in the first cell
// within the cell, as the terminal makes them, see handle_put_command()
func (p *placement) cmd(cw, ch int) vt.GraphicsCommand {
	g := p.g
	g.Cell_x_offset = min(g.Cell_x_offset, uint32(max(1, cw)-1))
	g.Cell_y_offset = min(g.Cell_y_offset, uint32(max(1, ch)-1))
	return g
}

// An image shown in the view, placed at the cell x, y of the view by the escape code cmd
type shown_image struct {
	n     int
	id    uint32
	image uint64
	x, y  int
	cmd   string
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
	g := p.cmd(cw, ch)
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
	ans = shown_image{n: p.n, id: g.Id, image: p.image, x: x, y: y, cmd: fmt.Sprintf(
		"x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,X=%d,Y=%d,z=%d", hz.src, v.src, hz.size, v.size, hz.cells, v.cells, hz.offset, v.offset, g.Z_index)}
	ans.cmd += sampling_key(&g)
	return ans, true
}

// The images placed in the terminal, by the number of their placement, and the
// placement ids they were given, so that only the images that moved or
// changed are placed again, and those no longer shown are deleted, and the
// images transmitted to it, by their id on it
type images_state struct {
	// Whether the terminal supports zstd compression of image data
	use_zstd bool
	// How the data of images is sent to it
	media graphics.VerifiedMedia
	// The animation of the picture shown, if it is one, see animation.go
	animation *animation
	placed    map[int]shown_image
	ids       map[int]uint32
	next_id   uint32
	sent      map[uint32]uint64
}

func (self *images_state) init() {
	if self.placed == nil {
		self.placed, self.ids, self.sent = map[int]shown_image{}, map[int]uint32{}, map[uint32]uint64{}
	}
}

// The formats of the graphics protocol that vt.Images gives pixels in
var pixel_formats = map[uint32]graphics.GRT_f{
	24: graphics.GRT_format_rgb, 32: graphics.GRT_format_rgba, 8: graphics.GRT_format_indexed, 16: graphics.GRT_format_indexed_alpha}

// Transmit the image to the terminal with the id, unless it has it, returns
// false if the image no longer exists
func (self *images_state) transmit(image uint64, id uint32, term terminal, src *Source) bool {
	self.init()
	if image == 0 || self.sent[id] == image {
		return true
	}
	data, format, width, height, ok := src.ImagePixels(image)
	if !ok {
		return false
	}
	gc := graphics.GraphicsCommand{UseZstd: self.use_zstd}
	gc.SetAction(graphics.GRT_action_transmit).SetQuiet(graphics.GRT_quiet_silent).SetImageId(id).SetFormat(
		pixel_formats[format]).SetDataWidth(uint64(width)).SetDataHeight(uint64(height))
	term.write(self.media.Transmit(gc, data))
	self.sent[id] = image
	// the image the terminal had with the id, if any, was replaced, with its placements
	for k, s := range self.placed {
		if s.id == id {
			delete(self.placed, k)
		}
	}
	return true
}

// Update the images on the terminal to the images shown, transmitting those it does not have
func (self *images_state) update(shown []shown_image, term terminal, src *Source) {
	self.init()
	var del strings.Builder
	seen := make(map[int]bool, len(shown))
	for _, s := range shown {
		if old, ok := self.placed[s.n]; ok && old == s {
			seen[s.n] = true
			continue
		}
		if !self.transmit(s.image, s.id, term, src) {
			continue
		}
		seen[s.n] = true
		pid, ok := self.ids[s.n]
		if !ok {
			self.next_id++
			pid = first_placement_id + self.next_id
			self.ids[s.n] = pid
		}
		term.draw(s.x, s.y, fmt.Sprintf("\x1b_Ga=p,q=2,C=1,i=%d,p=%d,%s\x1b\\", s.id, pid, s.cmd))
		self.placed[s.n] = s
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

// Delete the images placed in the terminal and forget those transmitted to
// it, as the input they are of was replaced. Placement ids are not used again.
func (self *images_state) reset(term terminal) {
	self.stop_animation()
	self.update(nil, term, nil)
	clear(self.ids)
	clear(self.sent)
}

// The terminal deleted the images transmitted to it, as it does when the
// pager is suspended, so they are transmitted again when they are shown
func (self *images_state) lost() {
	self.stop_animation()
	clear(self.placed)
	clear(self.sent)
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

// The k key of the put command, if it has one
func sampling_key(g *vt.GraphicsCommand) string {
	if g.Sampling_mode != 0 {
		return fmt.Sprintf(",k=%d", g.Sampling_mode)
	}
	return ""
}

// The escape code that creates the virtual placement of the command
func virtual_placement(g *vt.GraphicsCommand) string {
	return fmt.Sprintf("\x1b_Ga=p,U=1,q=2,i=%d,p=%d,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d%s\x1b\\",
		g.Id, g.Placement_id, g.X_offset, g.Y_offset, g.Width, g.Height, g.Num_cells, g.Num_lines, sampling_key(g))
}
