// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// A cursor that was waiting to wrap and is still just past the end of a full
// row must stay there, so that the next char does not overwrite the last cell
// of the row
func keep_pending_wrap(c *Cursor, t *tracked_cursor, after_y uint, lb *LineBuf) {
	if !t.pending_wrap || after_y >= lb.ynum || c.Y >= lb.ynum {
		return
	}
	if last := &lb.cells_for_line(c.Y)[lb.xnum-1]; last.HasText() || last.W2.Is_multicell() != 0 {
		c.X = lb.xnum
	}
}

// The state of a cursor followed through a resize
type cursor_track struct {
	tracked_cursor
	before_x, before_y, after_x, after_y uint
	is_beyond_content                    bool
	num_content_lines                    uint
}

// Returns a function that returns whether num_rows rows of the main screen,
// starting at first_row, which is negative for the history, have no text. The
// screen must not change between calls to it. Matches main_rows_are_blank()
func (self *Screen) main_rows_are_blank() func(first_row int32, num_rows uint32) bool {
	num_history := int64(self.historybuf.Count())
	// For every row, from the oldest one of the history, how many rows
	// starting with it are known to be blank, so that rows covered by many
	// images are not checked again for each of them
	var num_blank []uint32
	return func(first_row int32, num_rows uint32) bool {
		start := max(0, int64(first_row)+num_history)
		limit := min(int64(first_row)+num_history+int64(num_rows), num_history+int64(self.lines))
		if start >= limit {
			return true
		}
		if num_blank == nil {
			num_blank = make([]uint32, num_history+int64(self.lines))
		}
		y := start
		for y < limit {
			if n := num_blank[y]; n != 0 {
				y += int64(n)
				continue
			}
			var cells []Cell
			if y < num_history {
				cells = self.historybuf.row_cells(uint(num_history - y - 1))
			} else {
				cells = self.main_linebuf.cells_for_line_readonly(uint(y - num_history))
			}
			for i := range cells {
				if c := &cells[i]; (c.Ch != 0 && !c.IsChar(' ')) || c.W2.Is_multicell() != 0 {
					num_blank[start] = uint32(y - start)
					return false
				}
			}
			num_blank[y] = 1
			y++
		}
		// later checks that reach any of these rows skip to the end of them
		for i := start; i < y; {
			n := num_blank[i]
			num_blank[i] = uint32(y - i)
			i += int64(n)
		}
		return true
	}
}

// Resize the screen, rewrapping the lines of the main screen and its history.
// A size of zero is treated as one. Returns an error if the new buffers cannot
// be allocated, the screen then keeps its old buffers.
func (self *Screen) Resize(lines, columns uint) error {
	lines, columns = max(1, lines), max(1, columns)
	self.pause_rendering(false)
	self.SmoothScrollRemoveAll()
	is_main := self.IsMainLineBuf()
	var main_has_blank_line, alt_has_blank_line bool
	if is_main {
		main_has_blank_line = self.preserve_blank_output_start_line(&self.Cursor, self.linebuf)
		if self.alt_savepoint.valid {
			alt_has_blank_line = self.preserve_blank_output_start_line(&self.alt_savepoint.cursor, self.alt_linebuf)
		}
	} else {
		if self.main_savepoint.valid {
			main_has_blank_line = self.preserve_blank_output_start_line(&self.main_savepoint.cursor, self.main_linebuf)
		}
		alt_has_blank_line = self.preserve_blank_output_start_line(&self.Cursor, self.linebuf)
	}
	lines_after_cursor_before_resize := self.lines - self.Cursor.Y
	cursor := &cursor_track{tracked_cursor: tracked_cursor{x: self.Cursor.X, y: self.Cursor.Y}}
	main_saved := &cursor_track{tracked_cursor: tracked_cursor{x: self.main_savepoint.cursor.X, y: self.main_savepoint.cursor.Y}}
	alt_saved := &cursor_track{tracked_cursor: tracked_cursor{x: self.alt_savepoint.cursor.X, y: self.alt_savepoint.cursor.Y}}

	var prompt_copy *LineBuf
	var num_of_prompt_lines, num_of_prompt_lines_above_cursor uint
	if is_main {
		prompt_copy = NewLineBuf(self.columns, self.lines, self.text_cache)
		num_of_prompt_lines, num_of_prompt_lines_above_cursor = self.prevent_current_prompt_from_rewrapping(prompt_copy)
		if num_of_prompt_lines > 0 && main_has_blank_line {
			// the marker is on the first of the lines of the prompt that are not above the cursor
			prompt_copy.cells_for_line(num_of_prompt_lines_above_cursor)[0].SetChar(0)
		}
	}
	// alt first as resizing main consumes the history buffer, so it must be
	// the last step that can fail
	alt_cursors := []*tracked_cursor{&alt_saved.tracked_cursor}
	if !is_main {
		alt_cursors = append(alt_cursors, &cursor.tracked_cursor)
	}
	ar := resize_screen_buffer_without_rewrap(self.alt_linebuf, lines, columns, alt_cursors)
	main_cursors := []*tracked_cursor{&main_saved.tracked_cursor}
	if is_main {
		main_cursors = append(main_cursors, &cursor.tracked_cursor)
	}
	main_images := self.main_grman.positions_for_resize()
	mr, err := resize_screen_buffers(self.main_linebuf, self.historybuf, lines, columns, main_cursors, main_images)
	if err != nil {
		return err
	}
	self.main_linebuf, self.historybuf, self.alt_linebuf = mr.lb, mr.hb, ar.lb
	if is_main {
		self.linebuf = self.main_linebuf
	} else {
		self.linebuf = self.alt_linebuf
	}
	num_content_lines_before, num_content_lines_after := ar.num_content_lines_before, ar.num_content_lines_after
	if is_main {
		num_content_lines_before, num_content_lines_after = mr.num_content_lines_before, mr.num_content_lines_after
	}
	self.main_grman.remove_all_cell_images()
	self.main_grman.resize(main_images, self.columns, self.historybuf.Count())
	self.alt_grman.remove_all_cell_images()
	// the lines of the alternate screen are cut off at the bottom, they do not move, nor do its images
	for _, c := range []*cursor_track{cursor, main_saved, alt_saved} {
		c.after_x, c.after_y = c.dest_x, c.dest_y
		c.is_beyond_content = num_content_lines_before > 0 && self.Cursor.Y >= num_content_lines_before
		c.num_content_lines = num_content_lines_after
	}

	old_columns := self.columns
	self.lines, self.columns = lines, columns
	self.margin_top, self.margin_bottom = 0, lines-1
	new_main, new_alt := make([]bool, columns), make([]bool, columns)
	init_tabstops(new_main)
	init_tabstops(new_alt)
	to_copy := min(old_columns, columns)
	copy(new_main, self.main_tabstops[:to_copy])
	copy(new_alt, self.alt_tabstops[:to_copy])
	self.main_tabstops, self.alt_tabstops = new_main, new_alt
	if is_main {
		self.tabstops = self.main_tabstops
	} else {
		self.tabstops = self.alt_tabstops
	}
	self.IsDirty = true
	self.last_visited_prompt.is_set = false
	self.clear_all_selections()
	self.Cursor.X, self.Cursor.Y = min(cursor.after_x, columns-1), min(cursor.after_y, lines-1)
	self.main_savepoint.cursor.X, self.main_savepoint.cursor.Y = min(main_saved.after_x, columns-1), min(main_saved.after_y, lines-1)
	self.alt_savepoint.cursor.X, self.alt_savepoint.cursor.Y = min(alt_saved.after_x, columns-1), min(alt_saved.after_y, lines-1)
	keep_pending_wrap(&self.main_savepoint.cursor, &main_saved.tracked_cursor, main_saved.after_y, self.main_linebuf)
	keep_pending_wrap(&self.alt_savepoint.cursor, &alt_saved.tracked_cursor, alt_saved.after_y, self.alt_linebuf)
	if cursor.is_beyond_content {
		self.Cursor.Y = cursor.num_content_lines
		if self.Cursor.Y >= self.lines {
			self.Cursor.Y = self.lines - 1
			self.Index()
		}
	}
	if is_main && self.ScrollbackFillEnlargedWindow {
		// Rewrap can move the cursor up while leaving content below it.
		occupied_lines := max(num_content_lines_after, self.Cursor.Y+1)
		sp := self.savepoint()
		for occupied_lines < self.lines && self.lines-self.Cursor.Y > lines_after_cursor_before_resize {
			if self.historybuf.Count() == 0 {
				break
			}
			// must be done before popping the history line
			self.nuke_multiline_chars_torn_by_scroll(0, self.lines-1, false, true)
			popped, ok := self.historybuf.Pop()
			if !ok {
				break
			}
			self.index_down(0, self.lines-1, true)
			self.main_linebuf.set_line(0, popped)
			occupied_lines++
			self.Cursor.Y++
			sp.cursor.Y = min(sp.cursor.Y+1, self.lines-1)
		}
	}
	self.scrolled_by = min(self.scrolled_by, self.historybuf.Count())
	if main_has_blank_line {
		cursor := &self.main_savepoint.cursor
		if is_main {
			cursor = &self.Cursor
		}
		remove_blank_output_line_reservation_marker(cursor, self.main_linebuf)
	}
	if alt_has_blank_line {
		cursor := &self.Cursor
		if is_main {
			cursor = &self.alt_savepoint.cursor
		}
		remove_blank_output_line_reservation_marker(cursor, self.alt_linebuf)
	}
	if num_of_prompt_lines > 0 {
		// Copy the old prompt lines without any reflow this prevents
		// flickering of prompt during resize. The flicker is caused by the
		// prompt being first cleared by us then sometime later redrawn by the shell.
		y := uint(0)
		if num_of_prompt_lines_above_cursor <= self.Cursor.Y {
			y = self.Cursor.Y - num_of_prompt_lines_above_cursor
		}
		for src_line := uint(0); src_line < num_of_prompt_lines && y < self.lines; src_line, y = src_line+1, y+1 {
			self.main_linebuf.set_line(y, prompt_copy.Line(src_line))
		}
	}
	if len(main_images) > 0 {
		self.main_grman.keep_images_in_view(self.columns, self.main_rows_are_blank())
	}
	// done last, as the prompt lines above can replace the row the cursor is on
	if !cursor.is_beyond_content {
		keep_pending_wrap(&self.Cursor, &cursor.tracked_cursor, cursor.after_y, self.linebuf)
	}
	return nil
}
