// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The images of Unicode placeholders on the screen, see graphics_cells.go. Matches the code of screen.c that makes
// them when rendering, without the smooth scroll regions and pixel scrolling, which are not in the Go Screen.

// A cell image to make, matches PendingCellImage
type pending_cell_image struct {
	row                                                    int32
	col, image_id, placement_id, img_col, img_row, columns uint32
}

// The cell images of many rows, as removing the cell images of a row goes over all the refs, it is done for all
// the rows at once, by flush(), which then makes the new cell images. Matches cell_image_batch of Screen.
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
	if b.active || num_rows == 0 || !self.grman.has_any_images() {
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
		self.grman.put_cell_image(p.row, p.col, p.image_id, p.placement_id, p.img_col, p.img_row, p.columns, 1, cell)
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

// Matches put_cell_image() of screen.c
func (self *Screen) put_cell_image(p pending_cell_image) {
	if b := &self.cell_image_batch; b.active {
		b.items = append(b.items, p)
		return
	}
	self.grman.put_cell_image(p.row, p.col, p.image_id, p.placement_id, p.img_col, p.img_row, p.columns, 1, self.cell_pixel_size())
}

// Replace the cell images of the line, which is at row of the screen, negative for the history, by the images of
// its Unicode placeholders. Matches render_line_graphics()
func (self *Screen) render_line_graphics(line Line, row int32) {
	if line.Attrs.Has_image_placeholders() == 0 {
		return
	}
	if !self.batch_cell_image_row(row) {
		self.grman.remove_cell_images(row, row)
	}
	// The values of the previous cell, the row, column and most significant byte of the image id start from one,
	// zero is unknown
	var run_length, prev_id_lower24, prev_placement, prev_id_higher8, prev_row, prev_col uint32
	emit := func(end uint32) {
		if run_length > 0 {
			self.put_cell_image(pending_cell_image{
				row: row, col: end - run_length, image_id: prev_id_lower24 | (prev_id_higher8-1)<<24, placement_id: prev_placement,
				img_col: prev_col - run_length, img_row: prev_row - 1, columns: run_length,
			})
		}
	}
	columns := uint32(min(uint(len(line.Cells)), self.columns))
	var i uint32
	for ; i < columns; i++ {
		var cur_id_lower24, cur_placement, cur_id_higher8, cur_row, cur_col uint32
		is_placeholder := line.CharAt(uint(i)) == image_placeholder_char
		if is_placeholder {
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
			self.render_line_graphics(line, row)
			if line.Attrs.Has_dirty_text() != 0 {
				self.historybuf.MarkLineClean(lnum)
			}
		} else {
			line := self.linebuf.Line(uint(row))
			self.render_line_graphics(line, row)
			if line.Attrs.Has_dirty_text() != 0 {
				self.linebuf.MarkLineClean(uint(row))
			}
		}
	}
	self.flush_cell_image_batch()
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
		grman.remove_cell_images(int32(top), int32(bottom))
	}
}
