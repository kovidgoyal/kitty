// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"math"
	"slices"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/scrolling"
)

// The id of the smooth scroll region the rows are shown in
const region_id = 1

// Fractions of pixels scrolled by, that add up to closer than this to a whole
// number of pixels, are snapped to it, so that floating point error does not
// leave a pixel unscrolled at the end of a gesture
const pixel_snap_tolerance = 1e-6

// Positions further than this from zero are moved back to zero, by defining
// the region again, when it is not shifted, so that they stay in the range of
// positions of regions
const max_region_position = 1 << 30

// What the pager draws on, the terminal, replaced in tests
type terminal interface {
	start_update()
	end_update()
	clear_screen()
	// Draw the text at the zero based cell
	draw(x, y int, text string)
	// Define the region the rows are shown in, replacing it if it is
	// defined, it is not shifted and its position is zero
	define_region(horizontal bool, columns, rows int)
	// Write escape codes that do not depend on where the cursor is
	write(text string)
	// Scroll the region to the position, in pixels
	scroll_region_to(pos int)
	remove_region()
	// Show the cursor in the zero based cell, or hide it
	show_cursor(x, y int)
	hide_cursor()
	// Show the pointer shape over the window, until it is popped
	push_pointer_shape(shape loop.PointerShape)
	pop_pointer_shape()
}

// The terminal of the loop
type loop_terminal struct{ lp *loop.Loop }

func (self loop_terminal) start_update() { self.lp.StartAtomicUpdate() }
func (self loop_terminal) end_update()   { self.lp.EndAtomicUpdate() }
func (self loop_terminal) clear_screen() { self.lp.ClearScreenButNotGraphics() }

func (self loop_terminal) draw(x, y int, text string) {
	self.lp.MoveCursorTo(x+1, y+1)
	self.lp.QueueWriteString(text)
}

func (self loop_terminal) define_region(horizontal bool, columns, rows int) {
	self.lp.DefineSmoothScrollRegion(loop.SmoothScrollRegion{
		Id: region_id, X: 1, Y: 1, Width: uint32(columns), Height: uint32(rows),
		Horizontal: horizontal, PrivateOverflow: true,
	})
}

func (self loop_terminal) scroll_region_to(pos int) {
	self.lp.SmoothScrollTo(region_id, loop.ClampSmoothScrollPosition(pos))
}

func (self loop_terminal) remove_region() { self.lp.RemoveSmoothScrollRegion(region_id) }

func (self loop_terminal) write(text string) { self.lp.QueueWriteString(text) }

func (self loop_terminal) show_cursor(x, y int) {
	self.lp.MoveCursorTo(x+1, y+1)
	self.lp.SetCursorVisible(true)
}

func (self loop_terminal) hide_cursor() { self.lp.SetCursorVisible(false) }

func (self loop_terminal) push_pointer_shape(shape loop.PointerShape) {
	self.lp.PushPointerShape(shape)
}
func (self loop_terminal) pop_pointer_shape() { self.lp.PopPointerShape() }

// The smooth scroll region the rows are shown in, see
// docs/smooth-scrolling-protocol.rst. Scrolling moves the cells of the rows on
// the terminal, so that only the rows (or columns) that move into the region
// are drawn. A region scrolls either vertically or horizontally, so it is
// defined again when the direction of scrolling changes.
type smooth_scroll struct {
	// Whether the terminal supports smooth scrolling, and horizontally scrolling regions
	supported, horizontal_supported bool
	// Whether the region is defined, and whether it scrolls horizontally
	defined, horizontal bool
	// The size of a cell in the direction the region scrolls, in pixels
	cell int
	// The position of the region and its offset, in pixels, as in the
	// protocol docs, and the row (or column) of the rows in its first row
	// (column), counted from where the region was defined, so that the
	// position is first*cell - offset. Positions are scrolled to, rather
	// than scrolled by, so that the terminal keeps the offset what it is
	// here, even if it reset it.
	pos, offset, first int
	// The part of a pixel scrolled by that is not scrolled yet
	pending float64
}

// Define the region, scrolling in the direction, shown unshifted, which
// discards the rows the terminal kept on its sides
func (self *app) define_region(horizontal bool) {
	cell := self.cell_height
	if horizontal {
		cell = self.cell_width
	}
	self.term.define_region(horizontal, int(self.columns), int(self.view.height))
	// the images placed before can be outside the region, so they are placed in it again
	self.images.forget_positions()
	self.smooth = smooth_scroll{supported: true, horizontal_supported: self.smooth.horizontal_supported,
		defined: true, horizontal: horizontal, cell: max(1, cell)}
}

// Place the images of the frame that are not where they are to be shown, and
// delete those no longer shown, then send the virtual placements read, with
// their images, if the terminal does not have them
func (self *app) paint_images(frame Frame) {
	self.images.update(frame.Images, self.term, self.src)
	self.start_animation()
	for _, p := range self.src.VirtualPlacements(self.virtual_sent) {
		self.virtual_sent++
		if self.images.transmit(p.Image, p.Cmd.Id, self.term, self.src) {
			self.term.write(virtual_placement(&p.Cmd))
		}
	}
}

// The row of the window, rows after the end of the input are blank
func (self *app) row_at(rows []string, y int) string {
	if y < len(rows) {
		return rows[y]
	}
	return self.blank_row
}

// Draw the rows that are not on the screen
func (self *app) paint(rows []string) {
	for y, p := range self.painted {
		if row := self.row_at(rows, y); p != row {
			self.term.draw(0, y, row)
			self.painted[y] = row
		}
	}
}

// Whether the rows differ from the ones on the screen
func (self *app) rows_changed(rows []string) bool {
	for y, p := range self.painted {
		if p != self.row_at(rows, y) {
			return true
		}
	}
	return false
}

// The number of whole pixels to scroll by, adding pixels to the part of a
// pixel not scrolled yet
func (self *smooth_scroll) whole_pixels(pixels float64) int {
	self.pending += pixels
	if r := math.Round(self.pending); math.Abs(self.pending-r) < pixel_snap_tolerance {
		self.pending = 0
		return int(r)
	}
	d := int(self.pending)
	self.pending -= float64(d)
	return d
}

// Scroll the rows by pixels, horizontally or vertically, positive values
// scrolling towards the end of the input or of the lines
func (self *app) scroll_smoothly(horizontal bool, pixels float64) (err error) {
	sm, v := &self.smooth, self.view
	self.term.start_update()
	defer self.term.end_update()
	if !sm.defined || sm.horizontal != horizontal {
		self.define_region(horizontal)
	}
	d := sm.whole_pixels(pixels)
	if d == 0 {
		return nil
	}
	// the rows (columns) the cells move by, see the protocol docs
	shift, offset := scrolling.RowShift(sm.offset, sm.cell, d)
	if shift == 0 {
		// no cells move, so nothing has to be drawn
		sm.pos, sm.offset = sm.pos+d, offset
		self.term.scroll_region_to(sm.pos)
		return nil
	}
	var moved int
	if horizontal {
		moved, err = v.ScrollColumns(shift)
	} else {
		moved, err = v.ScrollRows(shift)
	}
	if err != nil {
		return err
	}
	if moved == shift {
		sm.pos, sm.offset = sm.pos+d, offset
	} else {
		// at the start or end, the region is scrolled only as far as the
		// view, which is not shifted
		sm.pos, sm.offset, sm.pending = (sm.first+moved)*sm.cell, 0, 0
	}
	sm.first += moved
	self.term.scroll_region_to(sm.pos)
	self.images.moved(moved, horizontal)
	// the rows of the hyperlink underlined under the mouse before the cells moved
	hovered := self.rows_with_link(&self.frame, self.hovered_link(&self.frame))
	self.sync_hover()
	frame, err := self.render()
	if err != nil {
		return err
	}
	self.frame = frame
	self.frame_shown()
	if horizontal {
		if err = self.paint_columns(moved); err != nil {
			return err
		}
		// the cells on the screen are the rows, as the columns of the rows
		// that were on the screen before moved with them
		for y := range self.painted {
			self.painted[y] = self.row_at(frame.Rows, y)
		}
		// except for the underline of the hyperlink under the mouse, which
		// does not move with the cells, so the rows with the hyperlink
		// underlined before or now are drawn again
		hovered = append(hovered, self.rows_with_link(&frame, self.hovered_link(&frame))...)
		slices.Sort(hovered)
		for _, y := range slices.Compact(hovered) {
			if y < len(self.painted) {
				self.term.draw(0, y, self.painted[y])
			}
		}
	} else {
		self.move_painted_rows(moved)
		self.paint(frame.Rows)
	}
	self.paint_status(frame)
	if sm.offset == 0 && max(sm.pos, -sm.pos) > max_region_position {
		self.define_region(horizontal)
	}
	// after the region is defined again, as that places the images again
	self.paint_images(frame)
	self.paint_scrollbar(&frame)
	return nil
}

// The rows on the screen moved up by n rows, down if negative, the rows that
// moved into the window are not known
func (self *app) move_painted_rows(n int) {
	p := self.painted
	if n > 0 {
		n = min(n, len(p))
		copy(p, p[n:])
		clear(p[len(p)-n:])
	} else if n < 0 {
		n = min(-n, len(p))
		copy(p[n:], p)
		clear(p[:n])
	}
}

// Draw the columns that moved into the window, after the cells moved left by
// n columns, right if negative
func (self *app) paint_columns(n int) error {
	w := int(self.columns)
	count := min(max(n, -n), w)
	if count == 0 {
		return nil
	}
	from := 0
	if n > 0 {
		from = w - count
	}
	cols, err := self.view.RenderColumns(uint(from), uint(from+count))
	if err != nil {
		return err
	}
	blank := strings.Repeat(" ", count)
	for y := range self.painted {
		text := blank
		if y < len(cols) {
			text = cols[y]
		}
		self.term.draw(from, y, text)
	}
	return nil
}
