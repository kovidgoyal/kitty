// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The images of Unicode placeholders on the screen, see graphics_cells.go. Matches the code of screen.c that makes
// them when rendering, without pixel scrolling, which is not in the Go Screen.

// A cell image to make, matches PendingCellImage
type pending_cell_image struct {
	row                                                    int32
	col, image_id, placement_id, img_col, img_row, columns uint32
}

// The cell images of many rows, as removing the cell images of a row goes over all the refs, it is done for all
// the rows at once, by flush(), which then makes the new cell images. The cell images of smooth scroll regions are
// kept or not depending on their rows, so they are handled row by row. Matches cell_image_batch of Screen.
type cell_image_batch struct {
	active    bool
	first_row int32
	// the rows whose cell images are replaced, the rows first_row + i
	rows     []bool
	has_rows bool
	items    []pending_cell_image
}

// Matches begin_cell_image_batch()
func (self *Screen) begin_cell_image_batch(first_row int32, num_rows uint) {
	b := &self.cell_image_batch
	if b.active || len(self.smooth_scroll.regions) > 0 || num_rows == 0 || !self.grman.has_any_images() {
		return
	}
	if uint(cap(b.rows)) < num_rows {
		b.rows = make([]bool, num_rows)
	} else {
		b.rows = b.rows[:num_rows]
		clear(b.rows)
	}
	b.first_row, b.has_rows, b.items, b.active = first_row, false, b.items[:0], true
}

// Matches flush_cell_image_batch()
func (self *Screen) flush_cell_image_batch() {
	b := &self.cell_image_batch
	if !b.active {
		return
	}
	b.active = false
	if b.has_rows {
		self.grman.remove_cell_images_in_rows(b.first_row, b.rows)
	}
	cell := self.cell_pixel_size()
	for _, p := range b.items {
		self.grman.put_cell_image(p.row, p.col, p.image_id, p.placement_id, p.img_col, p.img_row, p.columns, 1, 0, cell)
	}
	b.items = b.items[:0]
}

// Whether the row is in the batch, its cell images are then replaced by flush_cell_image_batch(). Matches batch_cell_image_row()
func (self *Screen) batch_cell_image_row(row int32) bool {
	b := &self.cell_image_batch
	if !b.active || row < b.first_row || int64(row)-int64(b.first_row) >= int64(len(b.rows)) {
		return false
	}
	b.rows[row-b.first_row] = true
	b.has_rows = true
	return true
}

// Make the cell image, moving with the smooth scroll region, if not zero. Matches put_cell_image() of screen.c
func (self *Screen) put_cell_image(p pending_cell_image, region uint32) {
	if b := &self.cell_image_batch; b.active && region == 0 {
		b.items = append(b.items, p)
		return
	}
	self.grman.put_cell_image(p.row, p.col, p.image_id, p.placement_id, p.img_col, p.img_row, p.columns, 1, region, self.cell_pixel_size())
}

// Whether x is the left or right edge of the rectangle of a smooth scroll region intersecting the row, the cells on
// either side of which move independently. Matches ssr_is_column_edge()
func (self *Screen) ssr_is_column_edge(row int32, x uint) bool {
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if int32(r.top) <= row && row < int32(r.bottom) && (x == r.left || x == r.right) {
			return true
		}
	}
	return false
}

// The region whose overflow buffer above it is the scrollback, when row is the last line of the scrollback and it
// moved there from the region. Other lines of the scrollback, and their images, never move with it, see
// ssr_shift_by_one_row(). Matches ssr_history_region_for_row()
func (self *Screen) ssr_history_region_for_row(row int32) uint32 {
	if row != -1 || self.historybuf.Count() == 0 {
		return 0
	}
	for i := range self.smooth_scroll.regions {
		if r := &self.smooth_scroll.regions[i]; self.ssr_uses_history(r) {
			if r.pushed_to_history > 0 {
				return r.id
			}
			return 0
		}
	}
	return 0
}

// The rows of the vertically scrolling regions on linebuf, other than except. The cell images moving with them
// outside these rows are created from the cells in their overflow buffers, see ssr_render_edge_line_graphics().
// Matches ssr_cell_image_region_rows()
func (self *Screen) ssr_cell_image_region_rows(linebuf *LineBuf, except uint32) (ans []cell_image_region_rows) {
	if linebuf != self.smooth_scroll.linebuf {
		return nil
	}
	for i := range self.smooth_scroll.regions {
		if r := &self.smooth_scroll.regions[i]; !r.horizontal && r.id != except {
			ans = append(ans, cell_image_region_rows{id: r.id, top: int32(r.top), bottom: int32(r.bottom)})
		}
	}
	return
}

// Replace the cell images of the line, which is at row of the screen, negative for the history, and starts at
// column x, by the images of its Unicode placeholders. When overflow_region is not zero, the line is in the overflow
// buffer of that region and the images are created moving with it. Returns whether the line has placeholders.
// Matches render_line_graphics()
func (self *Screen) render_line_graphics(line Line, row int32, x uint, overflow_region uint32) bool {
	if line.Attrs.Has_image_placeholders() == 0 {
		return false
	}
	region := overflow_region
	if overflow_region != 0 {
		self.grman.remove_region_cell_images(row, overflow_region)
	} else if !self.batch_cell_image_row(row) {
		// The images of the cells of the screen do not replace the images in the overflow buffers of regions at the
		// same row, except for the scrollback, which is the overflow buffer of the region using it
		var kept []cell_image_region_rows
		if len(self.smooth_scroll.regions) > 0 {
			region = self.ssr_history_region_for_row(row)
			kept = self.ssr_cell_image_region_rows(self.linebuf, region)
		}
		self.grman.remove_cell_images(row, row, kept)
	}
	has_placeholders := false
	// The values of the previous cell, the row, column and most significant byte of the image id start from one,
	// zero is unknown
	var run_length, prev_id_lower24, prev_placement, prev_id_higher8, prev_row, prev_col uint32
	emit := func(end uint32) {
		if run_length > 0 {
			self.put_cell_image(pending_cell_image{
				row: row, col: uint32(x) + end - run_length, image_id: prev_id_lower24 | (prev_id_higher8-1)<<24, placement_id: prev_placement,
				img_col: prev_col - run_length, img_row: prev_row - 1, columns: run_length,
			}, region)
		}
	}
	columns := uint32(min(uint(len(line.Cells)), self.columns))
	var i uint32
	for ; i < columns; i++ {
		var cur_id_lower24, cur_placement, cur_id_higher8, cur_row, cur_col uint32
		is_placeholder := line.CharAt(uint(i)) == image_placeholder_char
		if is_placeholder {
			has_placeholders = true
			// The lower 24 bits of the image id are in the foreground color, the placement id is (optionally) in the
			// underline color
			st := line.Style(uint(i))
			cur_id_lower24, cur_placement = color_to_id(st.Fg), color_to_id(st.Decoration_fg)
			// the diacritics are the row, column and the most significant byte of the image id
			text := line.TextAt(uint(i))
			if len(text) > 1 && text[1] != 0 {
				cur_row = diacritic_to_num(text[1])
			}
			if len(text) > 2 && text[2] != 0 {
				cur_col = diacritic_to_num(text[2])
			}
			if len(text) > 3 && text[3] != 0 {
				cur_id_higher8 = diacritic_to_num(text[3])
			}
		}
		// The run continues if the lower 24 bits of the image id and the placement id are those of the previous
		// cell, and the rest is unknown or follows from the previous cell
		continues := run_length > 0 && cur_id_lower24 == prev_id_lower24 && cur_placement == prev_placement &&
			(cur_row == 0 || cur_row == prev_row) && (cur_col == 0 || cur_col == prev_col+1) &&
			(cur_id_higher8 == 0 || cur_id_higher8 == prev_id_higher8)
		if continues {
			// the values not known are those of the previous cell
			cur_row, cur_col, cur_id_higher8 = max(prev_row, 1), prev_col+1, max(prev_id_higher8, 1)
		}
		// Runs are split at the edges of smooth scroll regions, so that the parts of the image on either side move
		// with their cells
		if continues && !(len(self.smooth_scroll.regions) > 0 && overflow_region == 0 && self.ssr_is_column_edge(row, uint(i))) {
			run_length++
		} else {
			emit(i)
			run_length = 0
			if is_placeholder {
				run_length = 1
				cur_col, cur_row, cur_id_higher8 = max(cur_col, 1), max(cur_row, 1), max(cur_id_higher8, 1)
			}
		}
		prev_id_lower24, prev_id_higher8, prev_placement, prev_row, prev_col = cur_id_lower24, cur_id_higher8, cur_placement, cur_row, cur_col
	}
	emit(i)
	return has_placeholders
}

// Make the images of the Unicode placeholders of the rows shown, which are the lines of the history the screen is
// scrolled back by, then those of the screen, and mark the rows clean. Matches
// screen_update_only_line_graphics_data(), which does this part of rendering the screen.
func (self *Screen) UpdateLineGraphics() {
	self.IsDirty = false
	self.begin_cell_image_batch(-int32(self.scrolled_by), self.lines)
	for y := range self.lines {
		row := int32(y) - int32(self.scrolled_by)
		if y < self.scrolled_by {
			lnum := self.scrolled_by - 1 - y
			if lnum >= self.historybuf.Count() {
				continue
			}
			line := self.historybuf.Line(lnum)
			self.render_line_graphics(line, row, 0, 0)
			if line.Attrs.Has_dirty_text() != 0 {
				self.historybuf.MarkLineClean(lnum)
			}
		} else {
			line := self.linebuf.Line(uint(row))
			self.render_line_graphics(line, row, 0, 0)
			if line.Attrs.Has_dirty_text() != 0 {
				self.linebuf.MarkLineClean(uint(row))
			}
		}
	}
	self.flush_cell_image_batch()
	if len(self.smooth_scroll.regions) > 0 {
		self.ssr_render_edge_line_graphics()
	}
}

// The images of the Unicode placeholders in the partially visible rows at the edges of the shifted vertically
// scrolling regions are created from the cells of those rows, in their overflow buffers. The images moving with the
// region are only replaced when the rows change, as they might have been changed while in the rectangle without
// being rendered, for example, when redrawn inside a synchronized update. The rows are marked clean. Matches
// ssr_render_edge_line_graphics() with mark_clean, as called by screen_update_only_line_graphics_data()
func (self *Screen) ssr_render_edge_line_graphics() {
	if self.scrolled_by > 0 || !self.grman.has_any_images() {
		return
	}
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if r.horizontal || r.offset == 0 {
			continue
		}
		for _, before := range []bool{true, false} {
			if before && self.ssr_uses_history(r) {
				// The last line of the scrollback, without pixel scrolling, which renders it with the screen
				if self.historybuf.Count() > 0 {
					if line := self.historybuf.Line(0); line.Attrs.Has_dirty_text() != 0 {
						self.render_line_graphics(line, -1, 0, 0)
						self.historybuf.MarkLineClean(0)
					}
				}
				continue
			}
			n := r.num_after
			if before {
				n = r.num_before
			}
			if n == 0 {
				continue
			}
			slot := r.slot(before, 0)
			line := r.overflow.Line(slot)
			if line.Attrs.Has_dirty_text() == 0 {
				continue
			}
			row := int32(r.bottom)
			if before {
				row = int32(r.top) - 1
			}
			has_placeholders := self.render_line_graphics(line, row, r.left, r.id)
			r.overflow.attrs[slot].Set_has_image_placeholders(b2u8(has_placeholders))
			r.overflow.MarkLineClean(slot)
		}
	}
}

// Render the placeholders in the overflow buffers of the vertically scrolling regions again, see
// ssr_render_edge_line_graphics(). Matches ssr_dirty_overflow_line_graphics()
func (self *Screen) ssr_dirty_overflow_line_graphics() {
	for i := range self.smooth_scroll.regions {
		r := &self.smooth_scroll.regions[i]
		if self.ssr_uses_history(r) && self.historybuf.Count() > 0 {
			self.historybuf.MarkLineDirty(0)
			self.IsDirty = true
		}
		if r.horizontal {
			continue
		}
		for y := range r.overflow.ynum {
			if a := &r.overflow.attrs[y]; a.Has_image_placeholders() != 0 {
				a.Set_has_dirty_text(1)
				self.IsDirty = true
			}
		}
	}
}

// Remove the cell images of the lines from top to bottom, inclusive, and mark the lines that have placeholders
// dirty, so that their images are made again. For changes that move lines without marking them dirty and do not
// move the placements, as scrolling does. Matches screen_dirty_line_graphics()
func (self *Screen) dirty_line_graphics(top, bottom uint, main_buf bool) {
	linebuf, grman := self.main_linebuf, self.main_grman
	if !main_buf {
		linebuf, grman = self.alt_linebuf, self.alt_grman
	}
	need_to_remove := false
	for y := top; y < min(bottom+1, self.lines); y++ {
		if linebuf.attrs[y].Has_image_placeholders() != 0 {
			need_to_remove = true
			linebuf.MarkLineDirty(y)
			self.IsDirty = true
		}
	}
	if need_to_remove {
		grman.remove_cell_images(int32(top), int32(bottom), self.ssr_cell_image_region_rows(linebuf, 0))
	}
}
