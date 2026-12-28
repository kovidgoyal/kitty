// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The line after the range line y is no longer a continuation of it, as other lines were moved there or it was erased
func (self *Screen) end_line_continuation(y int) {
	if y >= 0 {
		if self.linebuf.LineEndsWithContinuation(uint(y)) {
			self.linebuf.SetLastCharAsContinuation(uint(y), false)
		}
	} else if self.IsMainLineBuf() && self.historybuf.Count() >= uint(-y) {
		self.historybuf.SetLastCharAsContinuation(uint(-y-1), false)
	}
}

// Scroll the lines in [top, bottom] up by one, adding the first line to the
// history when add_to_history
func (self *Screen) index_up(top, bottom uint, add_to_history bool) {
	if len(self.smooth_scroll.regions) > 0 {
		self.ssr_lines_moved(top, bottom, true, add_to_history)
	}
	self.nuke_multiline_chars_torn_by_scroll(top, bottom, true, add_to_history)
	if !add_to_history {
		self.end_line_continuation(int(top) - 1)
	}
	self.linebuf.Index(top, bottom)
	self.index_graphics(-1, add_to_history, top, bottom)
	if add_to_history {
		// the line that was at top is now at bottom
		lb := self.linebuf
		self.historybuf.push(Line{Attrs: lb.attrs[bottom], Cells: lb.cells_for_line_readonly(bottom), text_cache: lb.text_cache}, lb.used_cells(bottom))
		// Keep a scrolled back viewport anchored on the same content
		if self.scrolled_by > 0 && self.scrolled_by < self.historybuf.Count() {
			self.scrolled_by++
		}
	}
	self.last_visited_prompt_index(top, bottom, true, add_to_history)
	self.index_selection(true, top, bottom, add_to_history)
	self.linebuf.ClearLine(bottom, true)
	self.linebuf.MarkLineDirty(bottom)
	self.IsDirty = true
}

func (self *Screen) index_down(top, bottom uint, scroll_history bool) {
	if len(self.smooth_scroll.regions) > 0 {
		self.ssr_lines_moved(top, bottom, false, scroll_history)
	}
	if !scroll_history {
		self.end_line_continuation(int(top) - 1)
	}
	self.linebuf.ReverseIndex(top, bottom)
	self.end_line_continuation(int(bottom))
	self.index_graphics(1, scroll_history, top, bottom)
	self.last_visited_prompt_index(top, bottom, false, scroll_history)
	self.index_selection(false, top, bottom, scroll_history)
	self.linebuf.ClearLine(top, true)
	self.linebuf.MarkLineDirty(top)
	self.IsDirty = true
}

func (self *Screen) adds_to_history() bool {
	return self.IsMainLineBuf() && self.margin_top == 0
}

func (self *Screen) Index() {
	if self.Cursor.Y == self.margin_bottom {
		// the blank line that comes in at the bottom does not continue the line above it
		self.end_line_continuation(int(self.margin_bottom))
	}
	self.index()
}

func (self *Screen) index() {
	if self.Cursor.Y == self.margin_bottom {
		self.index_up(self.margin_top, self.margin_bottom, self.adds_to_history())
	} else {
		self.CursorDown(1)
	}
}

func (self *Screen) Scroll(count uint) {
	count = min(max(1, count), self.lines)
	add_to_history := self.adds_to_history()
	self.end_line_continuation(int(self.margin_bottom))
	for ; count > 0; count-- {
		self.index_up(self.margin_top, self.margin_bottom, add_to_history)
	}
}

func (self *Screen) ReverseIndex() {
	if self.Cursor.Y == self.margin_top {
		self.nuke_multiline_chars_torn_by_scroll(self.margin_top, self.margin_bottom, false, false)
		self.index_down(self.margin_top, self.margin_bottom, false)
	} else {
		self.CursorUp(1)
	}
}

func (self *Screen) reverse_scroll(count uint, fill_from_scrollback bool) {
	top, bottom := self.margin_top, self.margin_bottom
	fill_from_scrollback = fill_from_scrollback && self.IsMainLineBuf() && top == 0
	if fill_from_scrollback {
		count = min(max(self.lines, self.historybuf.Count()), count)
	} else {
		count = min(self.lines, count)
	}
	for ; count > 0; count-- {
		var popped Line
		copied := false
		// must be done before popping the history line as removing chars
		// can modify the parts of them that are in the history buffer
		self.nuke_multiline_chars_torn_by_scroll(top, bottom, false, fill_from_scrollback && self.historybuf.Count() > 0)
		if fill_from_scrollback {
			popped, copied = self.historybuf.Pop()
			// Keep a scrolled back viewport anchored on the same content
			if copied && self.scrolled_by > 0 {
				self.scrolled_by--
			}
		}
		self.index_down(top, bottom, copied)
		if copied {
			self.main_linebuf.set_line(0, popped)
		}
	}
}

func (self *Screen) ReverseScroll(n uint)                      { self.reverse_scroll(max(1, n), false) }
func (self *Screen) ReverseScrollAndFillFromScrollback(n uint) { self.reverse_scroll(n, true) }

func (self *Screen) NextLine() {
	self.Linefeed()
	self.CarriageReturn()
}

func (self *Screen) Linefeed() {
	in_margins := self.cursor_within_margins()
	self.Index()
	if self.Modes.LNM {
		self.CarriageReturn()
	}
	self.ensure_bounds(false, in_margins)
}

func (self *Screen) continue_to_next_line() {
	in_margins := self.cursor_within_margins()
	self.linebuf.SetLastCharAsContinuation(self.Cursor.Y, true)
	self.Cursor.X = 0
	self.index()
	self.ensure_bounds(false, in_margins)
}

func (self *Screen) nuke_multicell_char_in(lb *LineBuf, x, y uint, replace_with_spaces bool) {
	cells := lb.Line(y).Cells
	start, limit := multicell_char_columns(cells, x)
	ch := rune(0)
	if replace_with_spaces {
		ch = ' '
	}
	for i := start; i < limit; i++ {
		c := &cells[i]
		c.SetChar(ch)
		c.W2.Set_is_multicell(0)
		c.W2.Set_x(0)
		c.W2.Set_y(0)
		c.W2.Set_width(0)
		c.W2.Set_natural_width(0)
		c.W1.Set_scale(0)
	}
	lb.MarkLineDirty(y)
	self.IsDirty = true
}

// Remove the multicell chars that intersect the columns [x_start, x_limit) of the line y
func (self *Screen) nuke_multicell_chars_intersecting_with(x_start, x_limit, y uint, replace_with_spaces bool) {
	// nuke_multicell_char_at() changes the cells through the buffer, so they are only read here
	cells := self.linebuf.cells_for_line_readonly(y)
	// the cells after the used ones are blank
	x_limit = min(x_limit, self.linebuf.used_cells(y))
	for x := x_start; x < x_limit; x++ {
		if cells[x].W2.Is_multicell() != 0 {
			self.nuke_multicell_char_at(x, y, replace_with_spaces)
		}
	}
}

func (self *Screen) EraseInLine(how uint, private bool) {
	var s, n uint
	switch how {
	case 0:
		s, n = self.Cursor.X, self.columns-self.Cursor.X
	case 1:
		n = self.Cursor.X + 1
	case 2:
		n = self.columns
	}
	if n > 0 {
		self.nuke_multicell_chars_intersecting_with(s, s+n, self.Cursor.Y, false)
		self.dirty_line_graphics(self.Cursor.Y, self.Cursor.Y, self.IsMainLineBuf())
		if private {
			self.linebuf.Line(self.Cursor.Y).ClearText(s, n, 0)
		} else {
			self.linebuf.clear_cells(&self.Cursor, self.Cursor.Y, s, n)
		}
		self.IsDirty = true
		self.clear_intersecting_selections(self.Cursor.Y)
		self.linebuf.MarkLineDirty(self.Cursor.Y)
	}
}

func (self *Screen) EraseInDisplay(how uint, private bool) {
	var a, b uint
	switch how {
	case 0:
		a, b = self.Cursor.Y+1, self.lines
	case 1:
		a, b = 0, self.Cursor.Y
	case 22:
		self.move_into_scrollback()
		how = 2
		fallthrough
	case 2, 3:
		self.ssr_screen_erased()
		self.clear_extra_cursors()
		self.grman.clear(how == 3)
		a, b = 0, self.lines
	default:
		return
	}
	// erasing from the home position erases the whole screen, as how == 2 does
	if how == 0 && self.Cursor.X == 0 && self.Cursor.Y == 0 {
		self.end_line_continuation(-1)
	}
	if b > a {
		// Multicell chars in smooth scroll regions can have parts in the overflow buffers of the regions, which must
		// be removed with them, rather than being left to come back into the region later, no longer continuing a
		// char. Erasing the complete display discards the overflow buffers above.
		if how < 2 && len(self.smooth_scroll.regions) > 0 {
			for y := a; y < b; y++ {
				self.nuke_multicell_chars_intersecting_with(0, self.columns, y, false)
			}
		}
		if how < 3 {
			self.nuke_multiline_chars_split_by_erase(how, a, b)
		}
		if how != 3 {
			self.dirty_line_graphics(a, b, self.IsMainLineBuf())
		}
		if a == 0 {
			self.end_line_continuation(-1)
		}
		if private {
			for i := a; i < b; i++ {
				self.linebuf.Line(i).ClearText(0, self.columns, 0)
				self.linebuf.SetLastCharAsContinuation(i, false)
				self.linebuf.clear_attrs_and_dirty(i)
			}
		} else {
			self.linebuf.ClearLines(&self.Cursor, a, b)
		}
		self.IsDirty = true
		if self.selections.intersects_screen_lines(int(a), int(b)) {
			self.selections.clear()
		}
		if self.url_ranges.intersects_screen_lines(int(a), int(b)) {
			self.url_ranges.clear()
		}
	}
	if how < 2 {
		self.EraseInLine(how, private)
		if how == 1 {
			// the record outlives the clear of the other attrs while the row holds text
			record := self.linebuf.attrs[self.Cursor.Y]
			self.linebuf.clear_attrs_and_dirty(self.Cursor.Y)
			line_attrs_set_bidi(&self.linebuf.attrs[self.Cursor.Y], record)
		}
	}
	if how == 3 && self.IsMainLineBuf() {
		self.ClearScrollback()
	}
	if how == 3 {
		self.reset_style_table_if_unused()
	}
}

func (self *Screen) InsertLines(count uint) {
	top, bottom := self.margin_top, self.margin_bottom
	if count == 0 {
		count = 1
	}
	if top <= self.Cursor.Y && self.Cursor.Y <= bottom {
		// remove multiline chars split at the cursor line
		self.nuke_multiline_chars_crossing(int(self.Cursor.Y) - 1)
		// and at the bottom of the region, chars crossing the bottom margin,
		// and chars whose lower rows are pushed out of the region, except at
		// the bottom of the screen, where they are partially scrolled off, as
		// when scrolling down
		self.nuke_multiline_chars_crossing(int(bottom))
		if bottom+1 < self.lines && int64(bottom) >= int64(self.Cursor.Y)+int64(count) {
			self.nuke_multiline_chars_crossing(int(bottom - count))
		}
		if len(self.smooth_scroll.regions) > 0 {
			self.ssr_lines_moved(self.Cursor.Y, bottom, false, false)
		}
		self.dirty_line_graphics(top, bottom, self.IsMainLineBuf())
		self.end_line_continuation(int(self.Cursor.Y) - 1)
		self.linebuf.InsertLines(count, self.Cursor.Y, bottom)
		self.end_line_continuation(int(bottom))
		self.last_visited_prompt_insert_or_delete_lines(self.Cursor.Y, bottom, count, true)
		self.IsDirty = true
		self.clear_all_selections()
		self.CarriageReturn()
	}
}

func (self *Screen) DeleteLines(count uint) {
	top, bottom := self.margin_top, self.margin_bottom
	if count == 0 {
		count = 1
	}
	if top <= self.Cursor.Y && self.Cursor.Y <= bottom {
		self.delete_lines_impl(self.Cursor.Y, count, top, bottom)
		self.last_visited_prompt_insert_or_delete_lines(self.Cursor.Y, bottom, count, false)
		self.CarriageReturn()
	}
}

func (self *Screen) insert_characters_at(at, num, y uint, replace_with_spaces bool) {
	self.ssr_row_cells_moved(at, y)
	// multiline chars at x >= at are deleted
	self.nuke_multiline_char_intersecting_with(at, self.columns, y, y+1, replace_with_spaces)
	self.nuke_split_multicell_char_at_left_boundary(at, y, replace_with_spaces)
	cells := self.linebuf.Line(y).Cells
	for i := self.columns - 1; i >= at+num; i-- {
		cells[i] = cells[i-num]
	}
	self.linebuf.MarkLineDirty(y)
	self.nuke_incomplete_single_line_multicell_chars_in_range(at, at+num, y, replace_with_spaces)
	self.nuke_split_multicell_char_at_right_boundary(self.columns-1, y, replace_with_spaces)
}

// Remove the multicell char that has a cell at x if x is not its first column
func (self *Screen) nuke_split_multicell_char_at_left_boundary(x, y uint, replace_with_spaces bool) {
	if x >= self.columns {
		return
	}
	if c := &self.linebuf.Line(y).Cells[x]; c.W2.Is_multicell() != 0 && c.W2.X() != 0 {
		self.nuke_multicell_char_at(x, y, replace_with_spaces)
	}
}

// Remove the multicell char that has a cell at x if x is not its last column
func (self *Screen) nuke_split_multicell_char_at_right_boundary(x, y uint, replace_with_spaces bool) {
	if c := &self.linebuf.Line(y).Cells[x]; c.W2.Is_multicell() != 0 && uint(c.W2.X()) < c.multicell_x_limit()-1 {
		self.nuke_multicell_char_at(x, y, replace_with_spaces)
	}
}

// Remove the multicell chars in [start, limit) of the line y that are not entirely in it
func (self *Screen) nuke_incomplete_single_line_multicell_chars_in_range(start, limit, y uint, replace_with_spaces bool) {
	cells := self.linebuf.Line(y).Cells
	ch := rune(0)
	if replace_with_spaces {
		ch = ' '
	}
	for x := start; x < limit; x++ {
		c := &cells[x]
		if c.W2.Is_multicell() == 0 {
			continue
		}
		// The end of the char, at least x + 1, so that the loop always makes
		// progress, even for fragments of chars whose first cell is missing
		w := c.multicell_x_limit()
		char_limit := x + 1
		if w > uint(c.W2.X()) {
			char_limit = x + w - uint(c.W2.X())
		}
		if c.W2.X() != 0 || char_limit > limit {
			for i := x; i < min(char_limit, limit); i++ {
				nuke_cell(&cells[i], ch)
			}
			self.linebuf.MarkLineDirty(y)
		}
		x = char_limit - 1
	}
}

func (self *Screen) InsertCharacters(count uint) {
	if count == 0 {
		count = 1
	}
	x := self.Cursor.X
	num := min(self.columns-x, count)
	if num == 0 {
		return
	}
	self.insert_characters_at(x, num, self.Cursor.Y, false)
	self.linebuf.Line(self.Cursor.Y).apply_cursor(&self.Cursor, x, num, true)
	self.linebuf.MarkLineDirty(self.Cursor.Y)
	self.clear_intersecting_selections(self.Cursor.Y)
	self.IsDirty = true
}

func (self *Screen) DeleteCharacters(count uint) {
	if count == 0 {
		count = 1
	}
	x := self.Cursor.X
	num := min(self.columns-x, count)
	if num == 0 {
		return
	}
	y := self.Cursor.Y
	self.ssr_row_cells_moved(x, y)
	// multiline chars at x >= at are deleted
	self.nuke_multiline_char_intersecting_with(x, self.columns, y, y+1, false)
	self.nuke_split_multicell_char_at_left_boundary(x, y, false)
	cells := self.linebuf.Line(y).Cells
	for i := x; i < self.columns-num; i++ {
		cells[i] = cells[i+num]
		cells[i].W1.Set_next_char_was_wrapped(0)
	}
	self.nuke_incomplete_single_line_multicell_chars_in_range(x, self.columns, y, false)
	self.linebuf.Line(y).apply_cursor(&self.Cursor, self.columns-num, num, true)
	self.linebuf.MarkLineDirty(y)
	self.clear_intersecting_selections(self.Cursor.Y)
	self.IsDirty = true
}

func (self *Screen) EraseCharacters(count uint) {
	if count == 0 {
		count = 1
	}
	x := self.Cursor.X
	num := min(self.columns-x, count)
	self.nuke_multicell_chars_intersecting_with(x, x+num, self.Cursor.Y, false)
	self.linebuf.clear_cells(&self.Cursor, self.Cursor.Y, x, num)
	self.linebuf.MarkLineDirty(self.Cursor.Y)
	self.clear_intersecting_selections(self.Cursor.Y)
	self.IsDirty = true
}

func (self *Screen) RepeatCharacter(count uint) {
	if self.last_graphic_char == 0 {
		return
	}
	if count == 0 {
		count = 1
	}
	// matches CSI_REP_MAX_REPETITIONS in kitty/screen.h
	count = min(count, 65535)
	if self.repeat_buf == nil {
		self.repeat_buf = new([64]rune)
	}
	if self.repeat_buf[0] != self.last_graphic_char {
		// all of it always has the same char
		for i := range self.repeat_buf {
			self.repeat_buf[i] = self.last_graphic_char
		}
	}
	buf := self.repeat_buf[:min(count, uint(len(self.repeat_buf)))]
	for i := uint(0); i < count; i += uint(len(buf)) {
		self.Draw(buf[:min(count-i, uint(len(buf)))])
	}
}

// Remove all the lines in the history
func (self *Screen) ClearScrollback() {
	self.historybuf.Clear()
	self.scrolled_by = 0
	for i := range self.smooth_scroll.regions {
		self.smooth_scroll.regions[i].pushed_to_history = 0
	}
	// a multiline char that extended into the history is cut off
	cells := self.main_linebuf.Line(0).Cells
	for x := range cells {
		if cells[x].W2.Is_multicell() != 0 && cells[x].W2.Y() > 0 {
			self.nuke_multicell_char_in(self.main_linebuf, uint(x), 0, false)
		}
	}
	self.reset_style_table_if_unused()
}

// When the scrollback is empty and no cell has a style, empty the style table,
// which frees the memory used by styles from, for example, a burst of output
// with many colors. Done only on hard resets and clearing of the scrollback,
// not on erasing the screen, as full screen programs erase the screen on every
// redraw, and resetting would then force all their styles to be interned again.
// Small tables are not worth emptying for the same reason.
func (self *Screen) reset_style_table_if_unused() {
	t := self.text_cache.Styles
	if self.historybuf.Count() > 0 || !t.IsWorthResetting() {
		return
	}
	bufs := []*LineBuf{self.main_linebuf, self.alt_linebuf}
	for i := range self.smooth_scroll.regions {
		bufs = append(bufs, self.smooth_scroll.regions[i].overflow)
	}
	for _, lb := range bufs {
		for i := range lb.cells {
			if lb.cells[i].W2.Style_idx() != 0 {
				return
			}
		}
	}
	t.Reset()
}

// Move the content of the screen into the scrollback
func (self *Screen) move_into_scrollback() {
	if !self.IsMainLineBuf() || self.margin_top != 0 || self.margin_bottom != self.lines-1 {
		return
	}
	num_of_lines_to_move := self.lines
	for num_of_lines_to_move > 0 {
		// the lines of the screen, not the visual lines, which are lines from
		// the scrollback when it is scrolled
		if !line_is_empty(self.linebuf.Line(num_of_lines_to_move - 1)) {
			break
		}
		num_of_lines_to_move--
	}
	for ; num_of_lines_to_move > 0; num_of_lines_to_move-- {
		self.index_up(0, num_of_lines_to_move-1, true)
	}
}
