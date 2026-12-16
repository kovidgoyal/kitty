// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"math"
	"strings"
)

var _ = fmt.Print

// Smooth scroll regions, see docs/smooth-scrolling-protocol.rst. An
// application designates up to max_smooth_scroll_regions rectangles of the
// screen for smooth scrolling and then scrolls them by amounts in pixels,
// vertically or horizontally. The cells in a rectangle are moved by whole rows
// (columns) and the rectangle is rendered shifted by the remaining fraction of
// a row (column). The row (column) that enters the rectangle in the direction
// of the scroll is always in the rectangle, so that the application can draw
// it before it becomes visible. The partially visible row (column) at the
// other edge comes from the overflow buffers. Rows (columns) that move out of
// the rectangle are pushed onto the overflow buffer on that side and rows
// (columns) that move into it are popped from the overflow buffer on their
// side, or are blank for the application to draw, if it is empty. When a
// vertically scrolled rectangle spans the full width of the main screen and
// starts at its top, the scrollback is the overflow buffer above it, just as
// when scrolling with SU, unless the application opts out. Below, before means
// above or to the left of a rectangle and after means below it or to its
// right.
//
// A port of the "Smooth scroll regions" section of screen.c. Not ported: the
// bidi levels and layout of rows, which the Go Screen does not reorder (the
// places C updates them are marked "bidi:"), and rendering, including the
// copies of the regions kept while rendering is paused.

const (
	max_smooth_scroll_regions = 4
	// Positions are limited to [-smooth_scroll_max_position, smooth_scroll_max_position], the values that can be
	// specified with the P key
	smooth_scroll_max_position = math.MaxInt32
)

// A smooth scroll region. Matches SmoothScrollRegion
type smooth_scroll_region struct {
	id uint32
	// The rectangle [left, right) x [top, bottom) in cells
	left, top, right, bottom uint
	// The maximum number of rows (columns) kept in each of the overflow buffers
	capacity uint
	// The number of rows (columns) currently kept before and after the rectangle
	num_before, num_after uint
	// The distance in pixels from the top (left) edge of the rectangle to the top (left) of its first row (column)
	// of cells. Its magnitude is less than the cell height (width). When positive, the row (column) before the
	// rectangle is partially visible, when negative, the one after it.
	offset int
	// Scrolled horizontally rather than vertically
	horizontal bool
	// Do not use the scrollback as the overflow buffer above the rectangle
	private_overflow bool
	// The position of the region in pixels, the sum of the amounts it was scrolled by, starting from the position
	// it was defined with, and the index of the row (column) of content in its first row (column), where row n
	// starts at position n * cell height (width). Normally, offset == first_row * cell height - position. The
	// terminal resetting the offset, see discard_overflow(), changes neither, so that scrolling to an absolute
	// position restores the offset the program expects.
	position, first_row int64
	// The number of rows moved from the rectangle into the scrollback, when it is the overflow buffer. Only these
	// rows are taken back from it.
	pushed_to_history uint
	// For vertical scrolling, rows [0, capacity) are the rows above the rectangle, nearest first, and rows
	// [capacity, 2 * capacity) the rows below it, nearest first, each of the width of the rectangle. For horizontal
	// scrolling, row i of the rectangle has its columns to the left in row i, of capacity cells with the nearest
	// last, and its columns to the right in row height + i, with the nearest first.
	overflow *LineBuf
}

// The smooth scroll regions of a screen. Matches SmoothScroll
type smooth_scroll_state struct {
	// C also has offsets_changed, telling the renderer to upload the offsets again, not ported as the Go Screen has
	// no renderer: the layers of images are computed again on every call of UpdateLayers()
	regions []smooth_scroll_region
	// The screen buffer the regions are on, regions are removed when switching buffers
	linebuf *LineBuf
}

// The state of a smooth scroll region, for tests and the host
type SmoothScrollRegion struct {
	Id                                                      uint32
	Left, Top, Right, Bottom, Capacity, NumBefore, NumAfter uint
	Offset                                                  int
	PrivateOverflow, UsesHistory, Horizontal                bool
	Position, FirstRow                                      int64
}

func (r *smooth_scroll_region) width() uint  { return r.right - r.left }
func (r *smooth_scroll_region) height() uint { return r.bottom - r.top }

// The row of the overflow buffer of a vertically scrolled region holding the i-th nearest row above or below the
// rectangle
func (r *smooth_scroll_region) slot(before bool, i uint) uint {
	if before {
		return i
	}
	return r.capacity + i
}

// The cells of the overflow buffer of a horizontally scrolled region for row i of the rectangle, to the left of it,
// with the nearest last, or to its right, with the nearest first
func (r *smooth_scroll_region) overflow_row_cells(before bool, i uint) []Cell {
	if before {
		return r.overflow.cells_for_line(i)
	}
	return r.overflow.cells_for_line(r.height() + i)
}

// Whether the rows [top, bottom] intersect the rectangle
func (r *smooth_scroll_region) rows_intersect(top, bottom uint) bool {
	return r.top <= bottom && top < r.bottom
}

func (self *Screen) ssr_is_full_width(r *smooth_scroll_region) bool {
	return r.left == 0 && r.right == self.columns
}

// Whether the scrollback is the overflow buffer above the region
func (self *Screen) ssr_uses_history(r *smooth_scroll_region) bool {
	return !r.horizontal && !r.private_overflow && r.top == 0 && self.ssr_is_full_width(r) && self.IsMainLineBuf() &&
		self.historybuf.Ynum() > 0
}

// Division rounding towards negative infinity
func floor_div(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// The height (width) of a row (column) in pixels
func (self *Screen) ssr_cell_length(horizontal bool) int64 {
	if horizontal {
		return int64(max(1, self.CellWidth))
	}
	return int64(max(1, self.CellHeight))
}

func clamp_smooth_scroll_position(position int64) int64 {
	return max(-smooth_scroll_max_position, min(smooth_scroll_max_position, position))
}

func (self *Screen) ssr_for_id(id uint32) *smooth_scroll_region {
	for i := range self.smooth_scroll.regions {
		if self.smooth_scroll.regions[i].id == id {
			return &self.smooth_scroll.regions[i]
		}
	}
	return nil
}

func (self *Screen) ssr_mark_row_dirty(y uint) {
	self.linebuf.MarkLineDirty(y)
	self.IsDirty = true
}

// Vertical scrolling

// Copy the cells of the rectangle in row y to the slot of the overflow buffer
func (self *Screen) ssr_copy_row_to_slot(r *smooth_scroll_region, y, slot uint) {
	copy(r.overflow.cells_for_line(slot), self.linebuf.cells_for_line_readonly(y)[r.left:r.right])
	src := self.linebuf.attrs[y]
	dest := &r.overflow.attrs[slot]
	if self.ssr_is_full_width(r) {
		*dest = src
	} else {
		*dest = 0
		dest.Set_has_image_placeholders(src.Has_image_placeholders())
		// the kept row carries the line's settings
		line_attrs_set_bidi(dest, src)
	}
	dest.Set_has_dirty_text(1)
	// bidi: C keeps the levels of the row in the slot here
}

// Copy the slot of the overflow buffer to the cells of the rectangle in row y
func (self *Screen) ssr_copy_slot_to_row(r *smooth_scroll_region, slot, y uint) {
	copy(self.linebuf.cells_for_line(y)[r.left:r.right], r.overflow.cells_for_line_readonly(slot))
	src := r.overflow.attrs[slot]
	dest := &self.linebuf.attrs[y]
	if self.ssr_is_full_width(r) {
		*dest = src
	} else {
		dest.Set_has_image_placeholders(dest.Has_image_placeholders() | src.Has_image_placeholders())
		if self.bidi_records {
			self.ssr_carry_bidi_record(r, y, r.overflow.cells_for_line_readonly(slot), src)
		}
	}
	self.ssr_mark_row_dirty(y)
}

// Copy the cells of the rectangle in row src_y to row dest_y. Only used for rectangles narrower than the screen, full
// width rows are moved by rotating the line map.
func (self *Screen) ssr_copy_row_to_row(r *smooth_scroll_region, src_y, dest_y uint) {
	copy(self.linebuf.cells_for_line(dest_y)[r.left:r.right], self.linebuf.cells_for_line_readonly(src_y)[r.left:r.right])
	a := &self.linebuf.attrs[dest_y]
	a.Set_has_image_placeholders(a.Has_image_placeholders() | self.linebuf.attrs[src_y].Has_image_placeholders())
	if self.bidi_records {
		self.ssr_carry_bidi_record(r, dest_y, self.linebuf.cells_for_line_readonly(src_y)[r.left:r.right], self.linebuf.attrs[src_y])
	}
	self.ssr_mark_row_dirty(dest_y)
}

// A row of a region narrower than the screen that holds no text outside it
// takes the settings of the text moved onto it, the cells moved: the record of
// the row it came from, none when that has none. Blank cells moved in drop its
// record and keep the direction a leading mark set for the row's first text. A
// row with text outside keeps its own, so that the text the scroll did not
// move is laid out as before. ssr_carry_bidi_record()
func (self *Screen) ssr_carry_bidi_record(r *smooth_scroll_region, y uint, moved []Cell, src LineAttrs) {
	c := self.linebuf.cells_for_line_readonly(y)
	for x := range r.left {
		if c[x].HasText() {
			return
		}
	}
	for x := r.right; x < self.columns; x++ {
		if c[x].HasText() {
			return
		}
	}
	has_text := false
	for i := range moved {
		if moved[i].HasText() {
			has_text = true
			break
		}
	}
	a := &self.linebuf.attrs[y]
	if has_text && src.Bidi_stamp() != 0 {
		line_attrs_set_bidi(a, src)
	} else if has_text || a.Bidi_stamp() != 0 {
		line_attrs_set_bidi(a, 0)
	}
}

func (self *Screen) ssr_blank_row(r *smooth_scroll_region, y uint) {
	if self.ssr_is_full_width(r) {
		self.linebuf.ClearLine(y, true)
	} else {
		clear(self.linebuf.cells_for_line_untracked(y)[r.left:r.right])
		if self.bidi_records {
			self.ssr_carry_bidi_record(r, y, nil, 0)
		}
	}
	self.ssr_mark_row_dirty(y)
}

// Make room for a new nearest row in an overflow buffer, discarding its farthest row if it is full, and return the
// slot for the new row
func (r *smooth_scroll_region) push_slot(before bool) uint {
	base := r.slot(before, 0)
	r.overflow.ReverseIndex(base, base+r.capacity-1)
	n := &r.num_after
	if before {
		n = &r.num_before
	}
	if *n < r.capacity {
		*n++
	}
	return base
}

// Remove the nearest row of an overflow buffer, after it has been copied out
func (r *smooth_scroll_region) pop_slot(before bool) {
	base := r.slot(before, 0)
	// Cleared so that it does not keep text cache entries and styles alive
	r.overflow.ClearLine(base, true)
	r.overflow.Index(base, base+r.capacity-1)
	n := &r.num_after
	if before {
		n = &r.num_before
	}
	if *n > 0 {
		*n--
	}
}

func (r *smooth_scroll_region) clear_overflow(before bool) {
	n := &r.num_after
	if before {
		n = &r.num_before
	}
	if r.horizontal {
		start := uint(0)
		if before {
			start = r.capacity - *n
		}
		for i := uint(0); i < r.height() && *n > 0; i++ {
			clear(r.overflow_row_cells(before, i)[start : start+*n])
		}
	} else {
		for i := range *n {
			r.overflow.ClearLine(r.slot(before, i), true)
		}
	}
	*n = 0
}

// Multicell chars

// Remove the parts of a multicell char, whose cells on screen are in the columns [x_start, x_limit) of the rows
// [rows_start, rows_limit), that are in the overflow buffers of a smooth scroll region. Must be called before the
// cells of the char on screen are removed. Matches ssr_nuke_overflow_parts()
func (self *Screen) ssr_nuke_overflow_parts(x_start, x_limit uint, rows_start, rows_limit int, ch rune) {
	// the char extends into the scrollback, which is never the overflow buffer of a region it is in
	if rows_start < 0 {
		return
	}
	// The cells are in a screen buffer temporarily made current, which the regions are not on
	if self.linebuf != self.smooth_scroll.linebuf {
		return
	}
	nuke := func(cells []Cell, start, limit uint) {
		for i := start; i < limit; i++ {
			cells[i].SetChar(ch)
			cells[i].clear_multicell()
		}
	}
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if x_start < r.left || x_limit > r.right {
			continue
		}
		if r.horizontal {
			y_start, y_limit := max(uint(rows_start), r.top), min(uint(rows_limit), r.bottom)
			for y := y_start; y < y_limit; y++ {
				cp := self.linebuf.cells_for_line_readonly(y)
				if x_start == r.left && r.num_before > 0 && cp[x_start].W2.Is_multicell() != 0 {
					edge := cp[x_start]
					oc := r.overflow_row_cells(true, y-r.top)
					for n, cx := uint(0), uint(edge.W2.X()); n < r.num_before && cx > 0; n, cx = n+1, cx-1 {
						col := r.capacity - 1 - n
						if !oc[col].continues_multicell_char_horizontally(&edge, uint8(cx-1)) {
							break
						}
						nuke(oc, col, col+1)
					}
					r.overflow.MarkLineDirty(y - r.top)
				}
				if x_limit == r.right && r.num_after > 0 && cp[x_limit-1].W2.Is_multicell() != 0 {
					edge := cp[x_limit-1]
					oc := r.overflow_row_cells(false, y-r.top)
					for n, cx := uint(0), uint(edge.W2.X())+1; n < r.num_after && cx < edge.multicell_x_limit(); n, cx = n+1, cx+1 {
						if !oc[n].continues_multicell_char_horizontally(&edge, uint8(cx)) {
							break
						}
						nuke(oc, n, n+1)
					}
					r.overflow.MarkLineDirty(r.height() + y - r.top)
				}
			}
			continue
		}
		cx, cx_limit := x_start-r.left, x_limit-r.left
		if uint(rows_start) == r.top && r.num_before > 0 {
			edge := self.linebuf.cells_for_line_readonly(r.top)[x_start]
			for n, ry := uint(0), uint(edge.W2.Y()); n < r.num_before && ry > 0; n, ry = n+1, ry-1 {
				slot := r.slot(true, n)
				cells := r.overflow.cells_for_line(slot)
				if !cells[cx].continues_multicell_char(&edge, uint8(ry-1)) {
					break
				}
				nuke(cells, cx, cx_limit)
				r.overflow.MarkLineDirty(slot)
			}
		}
		if uint(rows_limit) == r.bottom && r.num_after > 0 {
			edge := self.linebuf.cells_for_line_readonly(r.bottom - 1)[x_start]
			for n, ry := uint(0), uint(edge.W2.Y())+1; n < r.num_after && ry < uint(edge.W1.Scale()); n, ry = n+1, ry+1 {
				slot := r.slot(false, n)
				cells := r.overflow.cells_for_line(slot)
				if !cells[cx].continues_multicell_char(&edge, uint8(ry)) {
					break
				}
				nuke(cells, cx, cx_limit)
				r.overflow.MarkLineDirty(slot)
			}
		}
	}
}

// Whether the multicell char, whose top row is rows_start on screen and whose cell in column x of it is ref,
// continues into the overflow buffer below a vertically scrolled smooth scroll region. Matches
// ssr_char_continues_into_overflow_below()
func (self *Screen) ssr_char_continues_into_overflow_below(ref *Cell, x uint, rows_start, rows_limit int) bool {
	if len(self.smooth_scroll.regions) == 0 || self.linebuf != self.smooth_scroll.linebuf || rows_start < 0 {
		return false
	}
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if r.horizontal || r.num_after == 0 || rows_limit != int(r.bottom) || x < r.left || x >= r.right {
			continue
		}
		nearest := r.overflow.cells_for_line_readonly(r.slot(false, 0))
		if nearest[x-r.left].continues_multicell_char(ref, uint8(int(ref.W2.Y())+rows_limit-rows_start)) {
			return true
		}
	}
	return false
}

// Remove multicell chars that cross the edges of the rectangle into cells outside it, as moving the cells of the
// rectangle would tear them. Chars that continue into the overflow buffers or, at the top of the main screen, into
// the scrollback when it is the overflow buffer, are kept. Matches ssr_nuke_straddling_chars()
func (self *Screen) ssr_nuke_straddling_chars(r *smooth_scroll_region) {
	for y := r.top; y < r.bottom; y++ {
		cp := self.linebuf.cells_for_line_readonly(y)
		if c := &cp[r.left]; r.left > 0 && c.W2.Is_multicell() != 0 && c.W2.X() > 0 &&
			cp[r.left-1].continues_multicell_char_horizontally(c, c.W2.X()-1) {
			self.nuke_multicell_char_at(r.left, y, false)
		}
		cp = self.linebuf.cells_for_line_readonly(y)
		if c := &cp[r.right-1]; r.right < self.columns && c.W2.Is_multicell() != 0 && uint(c.W2.X())+1 < c.multicell_x_limit() &&
			cp[r.right].continues_multicell_char_horizontally(c, c.W2.X()+1) {
			self.nuke_multicell_char_at(r.right-1, y, false)
		}
	}
	if !self.multiline_chars_used {
		return
	}
	// The row above the rectangle is on screen or, at the top of the main screen, in the scrollback
	above := int(r.top) - 1
	has_row_above := !self.ssr_uses_history(r) && (above >= 0 || (self.IsMainLineBuf() && -above <= int(self.historybuf.Count())))
	if has_row_above {
		for x := r.left; x < r.right; x++ {
			c := self.linebuf.cells_for_line_readonly(r.top)[x]
			if c.W2.Is_multicell() != 0 && c.W2.Y() > 0 && self.range_line(above).Cells[x].continues_multicell_char(&c, c.W2.Y()-1) {
				self.nuke_multicell_char_at(x, r.top, false)
			}
		}
	}
	if r.bottom < self.lines {
		for x := r.left; x < r.right; x++ {
			c := self.linebuf.cells_for_line_readonly(r.bottom - 1)[x]
			if c.W2.Is_multicell() != 0 && uint(c.W2.Y())+1 < uint(c.W1.Scale()) &&
				self.linebuf.cells_for_line_readonly(r.bottom)[x].continues_multicell_char(&c, c.W2.Y()+1) {
				self.nuke_multicell_char_at(x, r.bottom-1, false)
			}
		}
	}
}

// Move the selection with its text when its cells move left or right by one column
func move_selection_by_one_column(s *Selection, left bool) {
	m := func(x *uint) {
		if left {
			if *x > 0 {
				*x--
			}
		} else {
			*x++
		}
	}
	m(&s.start.X)
	m(&s.end.X)
	m(&s.input_start.X)
	m(&s.input_current.X)
	m(&s.initial_extent.start.X)
	m(&s.initial_extent.end.X)
}

// Selections inside the rectangle move with its cells, selections that cross its edges or move out of it into an
// overflow buffer are cleared. When the scrollback moves with the rows of the rectangle, via_history, it is treated
// as part of the rectangle, as for scrolling with SU. Matches ssr_move_selections()
func (self *Screen) ssr_move_selections(r *smooth_scroll_region, forward, via_history bool) {
	top := int(r.top)
	if via_history {
		top = math.MinInt
	}
	sels := &self.selections
	for i := range sels.items {
		s := &sels.items[i]
		if s.is_empty() {
			continue
		}
		start, end := int(s.start.Y)-int(s.start_scrolled_by), int(s.end.Y)-int(s.end_scrolled_by)
		stop, sbottom := min(start, end), max(start, end)
		xmin, xmax := uint(0), self.columns-1
		if start == end || s.rectangle_select {
			xmin, xmax = min(s.start.X, s.end.X), max(s.start.X, s.end.X)
		}
		if sbottom < top || stop >= int(r.bottom) || xmax < r.left || xmin >= r.right {
			continue
		}
		inside := stop >= top && sbottom < int(r.bottom) && xmin >= r.left && xmax < r.right
		var moves_out bool
		if r.horizontal {
			if forward {
				moves_out = xmin == r.left
			} else {
				moves_out = xmax == r.right-1
			}
		} else {
			if forward {
				moves_out = stop == int(r.top) && !via_history
			} else {
				moves_out = sbottom == int(r.bottom)-1
			}
		}
		if !inside || moves_out {
			sels.clear()
			return
		}
		if r.horizontal {
			move_selection_by_one_column(s, forward)
		} else {
			self.move_selection_by_one_row(s, forward)
		}
	}
}

// Move the cells of the rectangle by one row, up when up is true. Matches ssr_shift_by_one_row()
func (self *Screen) ssr_shift_by_one_row(r *smooth_scroll_region, up bool) {
	full_width, uses_history := self.ssr_is_full_width(r), self.ssr_uses_history(r)
	// Whether the scrollback moves with the rows of the rectangle, with a row moving into it or being taken back
	// from it. Only rows that moved into it from the rectangle are taken back, so that scrolling back never takes
	// lines that were in the scrollback before, for example, the output of commands run before the program.
	via_history := uses_history && (up || (r.pushed_to_history > 0 && self.historybuf.Count() > 0))
	top, last := r.top, r.bottom-1
	self.ssr_nuke_straddling_chars(r)
	if len(self.selections.items) > 0 {
		self.ssr_move_selections(r, up, via_history)
	}
	self.url_ranges.clear()
	if full_width {
		self.last_visited_prompt_index(top, last, up, via_history)
	}
	if up {
		// The top row leaves, a row enters at the bottom
		if full_width {
			if !via_history {
				self.ssr_copy_row_to_slot(r, top, r.push_slot(true))
			}
			// bidi: C moves the seams of the bidi records here, bidi_index_up_seams()
			self.linebuf.Index(top, last)
			// The row that left is now at the bottom
			if via_history {
				lb := self.linebuf
				self.historybuf.push(Line{Attrs: lb.attrs[last], Cells: lb.cells_for_line_readonly(last)[:lb.used_cells(last)], text_cache: lb.text_cache})
				// The scrollback drops its oldest line when full
				r.pushed_to_history = min(r.pushed_to_history+1, self.historybuf.Ynum())
				// Keep a scrolled back viewport anchored on the same content
				if self.scrolled_by > 0 && self.scrolled_by < self.historybuf.Count() {
					self.scrolled_by++
				}
			}
		} else {
			self.ssr_copy_row_to_slot(r, top, r.push_slot(true))
			for y := top; y < last; y++ {
				self.ssr_copy_row_to_row(r, y+1, y)
			}
		}
		if r.num_after == 0 {
			self.ssr_blank_row(r, last)
		} else {
			self.ssr_copy_slot_to_row(r, r.slot(false, 0), last)
			r.pop_slot(false)
		}
	} else {
		// The bottom row leaves, a row enters at the top
		self.ssr_copy_row_to_slot(r, last, r.push_slot(false))
		if full_width {
			self.linebuf.ReverseIndex(top, last)
			// bidi: C moves the seams of the bidi records here, bidi_index_down_seams()
		} else {
			for y := last; y > top; y-- {
				self.ssr_copy_row_to_row(r, y-1, y)
			}
		}
		entered_blank := true
		if via_history {
			if line, ok := self.historybuf.Pop(); ok {
				r.pushed_to_history--
				self.main_linebuf.set_line(top, line)
				self.ssr_mark_row_dirty(top)
				// Keep a scrolled back viewport anchored on the same content
				if self.scrolled_by > 0 {
					self.scrolled_by--
				}
				entered_blank = false
			}
		} else if r.num_before > 0 {
			self.ssr_copy_slot_to_row(r, r.slot(true, 0), top)
			r.pop_slot(true)
			entered_blank = false
		}
		if entered_blank {
			self.ssr_blank_row(r, top)
		}
	}
	self.ssr_move_images(r, up, via_history)
	self.IsDirty = true
}

// Move the cells of the rectangle by one column, left when left is true. Matches ssr_shift_by_one_column()
func (self *Screen) ssr_shift_by_one_column(r *smooth_scroll_region, left bool) {
	self.ssr_nuke_straddling_chars(r)
	if len(self.selections.items) > 0 {
		self.ssr_move_selections(r, left, false)
	}
	self.url_ranges.clear()
	k, first, last := r.capacity, r.left, r.right-1
	entered_blank := r.num_before == 0
	if left {
		entered_blank = r.num_after == 0
	}
	for i := range r.height() {
		y := r.top + i
		c := self.linebuf.cells_for_line(y)
		cb, ca := r.overflow_row_cells(true, i), r.overflow_row_cells(false, i)
		if left {
			// The leftmost column leaves, onto the overflow buffer on the left, whose nearest column is its last
			copy(cb, cb[1:k])
			cb[k-1] = c[first]
			copy(c[first:last], c[first+1:last+1])
			// A column enters on the right, from the overflow buffer on the right, whose nearest column is its first
			if entered_blank {
				c[last] = Cell{}
			} else {
				if self.bidi_records && ca[0].HasText() {
					self.bidi_line_gets_text(y)
				}
				c[last] = ca[0]
				copy(ca, ca[1:k])
				ca[k-1] = Cell{}
			}
		} else {
			// The rightmost column leaves, onto the overflow buffer on the right
			copy(ca[1:k], ca)
			ca[0] = c[last]
			copy(c[first+1:last+1], c[first:last])
			// A column enters on the left, from the overflow buffer on the left
			if entered_blank {
				c[first] = Cell{}
			} else {
				if self.bidi_records && cb[k-1].HasText() {
					self.bidi_line_gets_text(y)
				}
				c[first] = cb[k-1]
				copy(cb[1:k], cb)
				cb[0] = Cell{}
			}
		}
		has_image_placeholders := self.linebuf.attrs[y].Has_image_placeholders()
		for _, a := range []*LineAttrs{&r.overflow.attrs[i], &r.overflow.attrs[r.height()+i]} {
			a.Set_has_image_placeholders(a.Has_image_placeholders() | has_image_placeholders)
			a.Set_has_dirty_text(1)
		}
		self.ssr_mark_row_dirty(y)
	}
	pushed, popped := &r.num_after, &r.num_before
	if left {
		pushed, popped = &r.num_before, &r.num_after
	}
	if *pushed < k {
		*pushed++
	}
	if *popped > 0 {
		*popped--
	}
	self.ssr_move_images(r, left, false)
	self.IsDirty = true
}

// The rows (columns) in the rectangle no longer adjoin the rows (columns) in the overflow buffers, so discard them
// and render the rectangle unshifted. Matches ssr_discard_overflow()
func (self *Screen) ssr_discard_overflow(r *smooth_scroll_region) {
	r.clear_overflow(true)
	r.clear_overflow(false)
	self.ssr_release_images(r, !self.ssr_uses_history(r))
	r.offset = 0
}

// Images displayed using Unicode placeholders are split at the edges of regions, see render_line_graphics(), so
// render the lines with placeholders again. Their cell images are replaced when they are rendered, until then they
// move with the cells of the region. Matches ssr_dirty_line_graphics()
func (self *Screen) ssr_dirty_line_graphics(r *smooth_scroll_region) {
	for y := r.top; y < r.bottom; y++ {
		if self.linebuf.attrs[y].Has_image_placeholders() != 0 {
			self.linebuf.MarkLineDirty(y)
			self.IsDirty = true
		}
	}
}

func (self *Screen) ssr_remove_at(idx int) {
	ss := &self.smooth_scroll
	r := &ss.regions[idx]
	self.ssr_discard_overflow(r)
	self.ssr_dirty_line_graphics(r)
	// bidi: C marks the rows of the region to be laid out again here, ssr_dirty_bidi_rows()
	ss.regions = append(ss.regions[:idx], ss.regions[idx+1:]...)
}

// Remove all the smooth scroll regions. Matches screen_smooth_scroll_remove_all()
func (self *Screen) SmoothScrollRemoveAll() {
	for n := len(self.smooth_scroll.regions); n > 0; n = len(self.smooth_scroll.regions) {
		self.ssr_remove_at(n - 1)
	}
}

// Remove the smooth scroll region, returns false if there is none with the id. Matches screen_smooth_scroll_remove()
func (self *Screen) SmoothScrollRemove(id uint32) bool {
	for i := range self.smooth_scroll.regions {
		if self.smooth_scroll.regions[i].id == id {
			self.ssr_remove_at(i)
			return true
		}
	}
	return false
}

// Define a smooth scroll region, replacing the one with the same id, if any. Returns false, changing nothing, if
// the rectangle [left, right) x [top, bottom), capacity or position are invalid, it overlaps another region or
// there are too many regions. Matches screen_smooth_scroll_define()
func (self *Screen) SmoothScrollDefine(id uint32, left, top, right, bottom, capacity uint, private_overflow, horizontal bool, position int64) bool {
	if id == 0 || left >= right || top >= bottom || right > self.columns || bottom > self.lines {
		return false
	}
	length := bottom - top
	if horizontal {
		length = right - left
	}
	if capacity == 0 || capacity > length {
		return false
	}
	// The offset of a new region is zero, so its position must be at the start of a row (column) for it to match
	// the offset
	cell_length := self.ssr_cell_length(horizontal)
	if position != clamp_smooth_scroll_position(position) || position%cell_length != 0 {
		return false
	}
	for i := range self.smooth_scroll.regions {
		q := &self.smooth_scroll.regions[i]
		if q.id != id && left < q.right && q.left < right && top < q.bottom && q.top < bottom {
			return false
		}
	}
	self.SmoothScrollRemove(id)
	if len(self.smooth_scroll.regions) >= max_smooth_scroll_regions {
		return false
	}
	var overflow *LineBuf
	if horizontal {
		overflow = NewLineBuf(capacity, 2*(bottom-top), self.text_cache)
	} else {
		overflow = NewLineBuf(right-left, 2*capacity, self.text_cache)
	}
	self.smooth_scroll.linebuf = self.linebuf
	self.smooth_scroll.regions = append(self.smooth_scroll.regions, smooth_scroll_region{
		id: id, left: left, top: top, right: right, bottom: bottom, capacity: capacity, horizontal: horizontal,
		private_overflow: private_overflow, position: position, first_row: floor_div(position, cell_length), overflow: overflow,
	})
	r := &self.smooth_scroll.regions[len(self.smooth_scroll.regions)-1]
	self.ssr_dirty_line_graphics(r)
	// bidi: C marks the rows of the region to be laid out again here, ssr_dirty_bidi_rows()
	return true
}

// Move the cells of the region by shift rows (columns), positive for up (left), and set its offset to new_offset.
// Returns the number of rows (columns) the cells were moved by. Matches ssr_apply_scroll()
func (self *Screen) ssr_apply_scroll(r *smooth_scroll_region, shift int64, new_offset int) int {
	r.offset = new_offset
	r.first_row += shift
	// Shifting by more than the rows (columns) in the rectangle and the overflow buffer only moves blank ones.
	// When the scrollback is the overflow buffer it would fill it with blank rows, so stop when every row of the
	// rectangle has moved into it.
	forward := shift > 0
	length := int64(r.height())
	if r.horizontal {
		length = int64(r.width())
	}
	limit := length + int64(r.capacity)
	if forward && self.ssr_uses_history(r) {
		limit = length
	}
	n := shift
	if !forward {
		n = -shift
	}
	for n = min(n, limit); n > 0; n-- {
		if r.horizontal {
			self.ssr_shift_by_one_column(r, forward)
		} else {
			self.ssr_shift_by_one_row(r, forward)
		}
	}
	self.IsDirty = true
	return int(max(math.MinInt32, min(math.MaxInt32, shift)))
}

// Scroll the region by delta_pixels, positive values move the content up (left), that is, towards the end of the
// content, as for scroll wheel events. Returns the number of rows (columns) by which the cells were moved, positive
// for up (left), and false if there is no region with the id. The rows (columns) that entered the rectangle at the
// edge in the direction of the scroll are the ones the application must draw. Matches screen_smooth_scroll()
func (self *Screen) SmoothScroll(id uint32, delta_pixels int32) (cells_shifted int, ok bool) {
	r := self.ssr_for_id(id)
	if r == nil {
		return 0, false
	}
	if delta_pixels == 0 {
		return 0, true
	}
	h := self.ssr_cell_length(r.horizontal)
	// offset is the position of the first row (column) of the rectangle relative to its top (left) edge. Moving
	// the content by delta moves it to offset - delta. The row (column) entering in the direction of the scroll
	// must be in the rectangle, so for scrolls forward the offset must be in [0, h) and for scrolls backward in
	// (-h, 0].
	moved := int64(r.offset) - int64(delta_pixels)
	var shift int64
	if delta_pixels > 0 {
		if moved < 0 {
			shift = (-moved + h - 1) / h
		}
	} else if moved > 0 {
		shift = -((moved + h - 1) / h)
	}
	r.position = clamp_smooth_scroll_position(r.position + int64(delta_pixels))
	return self.ssr_apply_scroll(r, shift, int(moved+shift*h)), true
}

// Scroll the region to the absolute position. The rows (columns) of the region and its offset are computed from
// the position alone, as they would be by scrolling to it from the current position, without the terminal having
// reset the offset in between. This repairs the offset after such resets and makes it impossible for the program
// and the terminal to disagree about it. Returns as SmoothScroll(). Matches screen_smooth_scroll_to()
func (self *Screen) SmoothScrollTo(id uint32, position int64) (cells_shifted int, ok bool) {
	r := self.ssr_for_id(id)
	if r == nil {
		return 0, false
	}
	position = clamp_smooth_scroll_position(position)
	h := self.ssr_cell_length(r.horizontal)
	// The row entering in the direction of the scroll must be in the rectangle, so scrolling forward leaves the
	// first row at or after the position and scrolling backward at or before it. When the position is unchanged
	// the first row is kept, if possible.
	floor_row := floor_div(position, h)
	ceil_row := floor_row
	if floor_row*h != position {
		ceil_row++
	}
	forward := r.first_row >= ceil_row
	if position != r.position {
		forward = position > r.position
	}
	target_row := floor_row
	if forward {
		target_row = ceil_row
	}
	r.position = position
	return self.ssr_apply_scroll(r, target_row-r.first_row, int(target_row*h-position)), true
}

// The lines [top, bottom] of the screen were scrolled by one line, or lines were inserted or deleted in them.
// Regions whose rows were moved no longer adjoin their overflow buffers, except when the lines are moved up into
// the scrollback and it is the overflow buffer above the region, in which case only the rows below the region are
// discarded. Matches ssr_lines_moved()
func (self *Screen) ssr_lines_moved(top, bottom uint, up, via_history bool) {
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if !r.rows_intersect(top, bottom) {
			continue
		}
		if up && via_history && top == 0 && bottom+1 >= r.bottom && self.ssr_uses_history(r) {
			// The top row of the rectangle moves into the scrollback, as if the region was scrolled by a row
			r.pushed_to_history = min(r.pushed_to_history+1, self.historybuf.Ynum())
			r.first_row++
			r.position = clamp_smooth_scroll_position(r.position + self.ssr_cell_length(false))
			r.clear_overflow(false)
			self.ssr_release_images(r, false)
			r.offset = max(r.offset, 0)
		} else {
			self.ssr_discard_overflow(r)
		}
	}
}

// The cells of row y from column x to the end of the row were moved sideways, by inserting or deleting chars, so
// horizontally scrolled regions containing them no longer adjoin the columns in their overflow buffers. Matches
// ssr_row_cells_moved()
func (self *Screen) ssr_row_cells_moved(x, y uint) {
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if r.horizontal && r.top <= y && y < r.bottom && x < r.right {
			self.ssr_discard_overflow(r)
		}
	}
}

// Matches ssr_screen_erased()
func (self *Screen) ssr_screen_erased() {
	for i := range self.smooth_scroll.regions {
		self.ssr_discard_overflow(&self.smooth_scroll.regions[i])
	}
}

// The state of the smooth scroll regions, in the order they were defined
func (self *Screen) SmoothScrollRegions() []SmoothScrollRegion {
	ans := make([]SmoothScrollRegion, len(self.smooth_scroll.regions))
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		ans[i] = SmoothScrollRegion{
			Id: r.id, Left: r.left, Top: r.top, Right: r.right, Bottom: r.bottom, Capacity: r.capacity,
			NumBefore: r.num_before, NumAfter: r.num_after, Offset: r.offset, PrivateOverflow: r.private_overflow,
			UsesHistory: self.ssr_uses_history(r), Horizontal: r.horizontal, Position: r.position, FirstRow: r.first_row,
		}
	}
	return ans
}

// The text of the rows in an overflow buffer of a region, nearest first, or for a horizontally scrolled region the
// columns to the left (before) or right of each row, in order from left to right. False if there is no region with
// the id. Matches smooth_scroll_overflow() of screen.c
func (self *Screen) SmoothScrollOverflow(id uint32, before bool) ([]string, bool) {
	r := self.ssr_for_id(id)
	if r == nil {
		return nil, false
	}
	n := r.num_after
	if before {
		n = r.num_before
	}
	if r.horizontal {
		ans := make([]string, r.height())
		for y := range r.height() {
			cells := r.overflow_row_cells(before, y)
			if before {
				cells = cells[r.capacity-n:]
			} else {
				cells = cells[:n]
			}
			ans[y] = Line{Cells: cells, text_cache: self.text_cache}.String()
		}
		return ans, true
	}
	ans := make([]string, n)
	for i := range n {
		ans[i] = r.overflow.Line(r.slot(before, i)).String()
	}
	return ans, true
}

// A query for the state of a region, a=q with i=<id>, replies with the id and, if the region exists, its position,
// offset and the number of rows (columns) kept on each side of it. Matches ssr_reply_to_region_query()
func (self *Screen) ssr_reply_to_region_query(id uint32) {
	reply := fmt.Sprintf("%d;a=q:i=%d", smooth_scroll_code, id)
	if r := self.ssr_for_id(id); r != nil {
		before := r.num_before
		if self.ssr_uses_history(r) {
			before = min(r.pushed_to_history, self.historybuf.Count())
		}
		reply += fmt.Sprintf(":P=%d:r=%d:b=%d:f=%d", r.position, r.offset, before, r.num_after)
	}
	self.write_osc(reply)
}

// A query, a=q, replies with the maximum number of regions. A feature query, a=q with e=<action>, replies with e and
// every key of the query that has a non-default value, which is supported with that action. The other keys and e
// itself are omitted from the reply when not supported. Matches ssr_reply_to_query()
func (self *Screen) ssr_reply_to_query(cmd *SmoothScrollCommand) {
	var b strings.Builder
	fmt.Fprintf(&b, "%d;a=q", smooth_scroll_code)
	switch action := cmd.Query_action; action {
	case 0:
		fmt.Fprintf(&b, ":n=%d", max_smooth_scroll_regions)
	case 'd', 's', 'r', 'q':
		fmt.Fprintf(&b, ":e=%c", action)
		// Keys with default values are not echoed, zero means the default for all keys
		echo := func(key byte, val, default_value uint32) {
			if val != 0 && val != default_value {
				fmt.Fprintf(&b, ":%c=%d", key, val)
			}
		}
		switch action {
		case 'd':
			echo('x', cmd.X, 1)
			echo('y', cmd.Y, 1)
			echo('w', cmd.Width, 0)
			echo('h', cmd.Height, 0)
			echo('k', cmd.Capacity, 1)
			if cmd.Orientation == 'h' {
				fmt.Fprintf(&b, ":o=%c", cmd.Orientation)
			}
			if cmd.Private_overflow == 1 {
				b.WriteString(":p=1")
			}
			if cmd.Position != SmoothScrollNoPosition && cmd.Position != 0 {
				fmt.Fprintf(&b, ":P=%d", cmd.Position)
			}
		case 's':
			if cmd.Delta != 0 {
				fmt.Fprintf(&b, ":d=%d", cmd.Delta)
			}
			// P has no default value when scrolling
			if cmd.Position != SmoothScrollNoPosition {
				fmt.Fprintf(&b, ":P=%d", cmd.Position)
			}
		}
	}
	self.write_osc(b.String())
}

// Only queries reply, invalid commands are ignored. Matches screen_handle_smooth_scroll_command()
func (self *Screen) HandleSmoothScrollCommand(cmd *SmoothScrollCommand) {
	switch cmd.Action {
	case 'd':
		if cmd.Id == 0 || cmd.Private_overflow > 1 {
			return
		}
		// Coordinates are one based, zero for the defaults
		var left, top uint64
		if cmd.X > 0 {
			left = uint64(cmd.X) - 1
		}
		if cmd.Y > 0 {
			top = uint64(cmd.Y) - 1
		}
		if left >= uint64(self.columns) || top >= uint64(self.lines) {
			return
		}
		right, bottom := uint64(self.columns), uint64(self.lines)
		if cmd.Width > 0 {
			right = left + uint64(cmd.Width)
		}
		if cmd.Height > 0 {
			bottom = top + uint64(cmd.Height)
		}
		if right > uint64(self.columns) || bottom > uint64(self.lines) {
			return
		}
		horizontal := cmd.Orientation == 'h'
		length := bottom - top
		if horizontal {
			length = right - left
		}
		capacity := max(1, min(uint64(cmd.Capacity), length))
		position := int64(0)
		if cmd.Position != SmoothScrollNoPosition {
			position = int64(cmd.Position)
		}
		self.SmoothScrollDefine(cmd.Id, uint(left), uint(top), uint(right), uint(bottom), uint(capacity), cmd.Private_overflow == 1, horizontal, position)
	case 's':
		if cmd.Id == 0 {
			return
		}
		// The absolute form, P, takes precedence over the relative one, d
		if cmd.Position != SmoothScrollNoPosition {
			self.SmoothScrollTo(cmd.Id, int64(cmd.Position))
		} else {
			self.SmoothScroll(cmd.Id, cmd.Delta)
		}
	case 'r':
		if cmd.Id != 0 {
			self.SmoothScrollRemove(cmd.Id)
		} else {
			self.SmoothScrollRemoveAll()
		}
	case 'q':
		if cmd.Id != 0 && cmd.Query_action == 0 {
			self.ssr_reply_to_region_query(cmd.Id)
		} else {
			self.ssr_reply_to_query(cmd)
		}
	}
}

// The images to draw for the screen as it is shown, with the smooth scroll regions as they are rendered: images
// moving with a region are drawn shifted by its offset, except when the screen is scrolled back, as the rectangles
// of the regions are in screen coordinates. Matches screen_update_graphics_layers() with the regions of
// ssr_live_render_regions(), without paused rendering and pixel scrolling
func (self *Screen) update_graphics_layers() []image_render_data {
	var buf [max_smooth_scroll_regions]image_layer_region
	regions := buf[:len(self.smooth_scroll.regions)]
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		regions[i] = image_layer_region{
			id: r.id, horizontal: r.horizontal, left: int32(r.left), top: int32(r.top), right: int32(r.right), bottom: int32(r.bottom),
		}
		if self.scrolled_by == 0 {
			regions[i].offset = float32(r.offset) / float32(self.ssr_cell_length(r.horizontal))
		}
	}
	return self.grman.update_layers(self.scrolled_by, 0, -1, -1, 2/float32(self.columns), 2/float32(self.lines), self.columns, self.lines, self.cell_pixel_size(), regions)
}
