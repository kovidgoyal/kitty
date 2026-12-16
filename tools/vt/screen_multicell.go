// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The limits of the fields of a multicell char, from kitty/line.h
const (
	scale_bits    = 3
	width_bits    = 3
	subscale_bits = 4
	valign_bits   = 2
	halign_bits   = 2
)

func bits_max(bits uint) uint32 { return (1 << bits) - 1 }

func (c *Cell) clear_multicell() {
	c.W2.Set_is_multicell(0)
	c.W2.Set_x(0)
	c.W2.Set_y(0)
	c.W2.Set_width(0)
	c.W2.Set_natural_width(0)
	c.W1.Set_scale(0)
	c.W1.Set_subscale_n(0)
	c.W1.Set_subscale_d(0)
	c.W1.Set_valign(0)
	c.W1.Set_halign(0)
}

// Set the text of the cell to chars, which are stored in the text cache if there is more than one
func (self *Screen) set_cell_chars(c *Cell, chars []rune) {
	if len(chars) == 1 {
		c.SetChar(chars[0])
		return
	}
	c.Ch = 0
	c.Ch.Set_ch_or_idx(self.text_cache.GetOrInsertChars(chars))
	c.Ch.Set_is_idx(1)
}

func (self *Screen) mark_range_line_dirty(y int) {
	if y < 0 {
		self.historybuf.MarkLineDirty(uint(-y - 1))
	} else {
		self.linebuf.MarkLineDirty(uint(y))
	}
}

// The rows [start, limit) occupied by the multicell char that has a cell at
// (x, y), negative rows are in the history buffer. Multiline chars can be
// partial, with some of their rows scrolled off the screen or out of the
// history buffer, or torn, with some of their rows replaced by unrelated
// lines. So rather than trusting the y and scale of the cell, only the
// adjacent rows that actually continue the char are included.
func (self *Screen) multicell_char_rows(x, y uint) (start, limit int) {
	ref := self.linebuf.Line(y).Cells[x]
	start, limit = int(y), int(y)+1
	if ref.W2.Is_multicell() == 0 {
		return
	}
	min_y := 0
	if self.IsMainLineBuf() {
		min_y = -int(self.historybuf.Count())
	}
	for r, ry := int(y)-1, int(ref.W2.Y())-1; ry >= 0 && r >= min_y; r, ry = r-1, ry-1 {
		if !self.range_line(r).Cells[x].continues_multicell_char(&ref, uint8(ry)) {
			break
		}
		start = r
	}
	for r, ry := y+1, uint(ref.W2.Y())+1; ry < uint(ref.W1.Scale()) && r < self.lines; r, ry = r+1, ry+1 {
		if !self.linebuf.Line(r).Cells[x].continues_multicell_char(&ref, uint8(ry)) {
			break
		}
		limit = int(r) + 1
	}
	return
}

// Remove the multicell char that has a cell at x, y, replacing its cells with
// spaces if replace_with_spaces, otherwise with empty cells
func (self *Screen) nuke_multicell_char_at(x, y uint, replace_with_spaces bool) {
	rows_start, rows_limit := self.multicell_char_rows(x, y)
	start, limit := multicell_char_columns(self.linebuf.Line(y).Cells, x)
	ch := rune(0)
	if replace_with_spaces {
		ch = ' '
	}
	if len(self.smooth_scroll.regions) > 0 {
		self.ssr_nuke_overflow_parts(start, limit, rows_start, rows_limit, ch)
	}
	for r := rows_start; r < rows_limit; r++ {
		cells := self.range_line(r).Cells
		for i := start; i < limit; i++ {
			cells[i].SetChar(ch)
			cells[i].clear_multicell()
		}
		self.mark_range_line_dirty(r)
	}
	self.IsDirty = true
}

func (self *Screen) nuke_multiline_char_intersecting_with(x_start, x_limit, y_start, y_limit uint, replace_with_spaces bool) {
	for y := y_start; y < y_limit; y++ {
		cells := self.linebuf.Line(y).Cells
		for x := x_start; x < min(x_limit, uint(len(cells))); x++ {
			if cells[x].W2.Is_multicell() != 0 && cells[x].W1.Scale() > 1 {
				self.nuke_multicell_char_at(x, y, replace_with_spaces)
			}
		}
	}
}

func cells_have_multiline_chars(cells []Cell) bool {
	for i := range cells {
		if cells[i].W1.Scale() > 1 {
			return true
		}
	}
	return false
}

// Remove the multiline chars that continue from the range line upper into the
// line below it, which is on the screen, as an operation is about to separate
// the two lines, tearing them. Must be called before the lines are moved. Only
// the chars actually continuing are removed, rather than trusting the y and
// scale of cells, as chars can be partial.
func (self *Screen) nuke_multiline_chars_crossing(upper int) {
	lower := upper + 1
	if !self.multiline_chars_used || lower < 0 || lower >= int(self.lines) {
		return
	}
	var above []Cell
	switch {
	case upper >= 0:
		above = self.linebuf.Line(uint(upper)).Cells
	case self.IsMainLineBuf() && -upper <= int(self.historybuf.Count()):
		above = self.historybuf.Line(uint(-(upper + 1))).Cells
	default:
		return
	}
	cp := self.linebuf.Line(uint(lower)).Cells
	if !cells_have_multiline_chars(cp) {
		return
	}
	for x := range cp[:self.columns] {
		if cp[x].W2.Is_multicell() != 0 && cp[x].W2.Y() != 0 && above[x].continues_multicell_char(&cp[x], cp[x].W2.Y()-1) {
			self.nuke_multicell_char_at(uint(x), uint(lower), false)
		}
	}
}

// Scrolling the region [top, bottom] moves its lines by one, removing the line
// at one edge and bringing a new line in at the other. Multiline chars that end
// up cut off at the edge of the screen (or of the history buffer) are left
// alone, they are partially scrolled off and are rendered as such, as are chars
// of which only some rows were present before. Chars that would be torn, with
// some of their rows removed or separated from the others, are removed.
// history_adjoins_top must be true when the line removed from (up) or brought
// into (down) the top of the region is moved into or out of the history buffer.
func (self *Screen) nuke_multiline_chars_torn_by_scroll(top, bottom uint, up, history_adjoins_top bool) {
	if !self.multiline_chars_used || top >= bottom || bottom >= self.lines {
		return
	}
	has_multiline := func(y uint) bool { return cells_have_multiline_chars(self.linebuf.Line(y).Cells) }
	if up {
		// The top line is removed. This cuts chars at the edge of the screen
		// only if there is nothing above it, i.e. on the alternate screen.
		// On the main screen, the line above the screen is the newest
		// history line.
		at_edge := top == 0 && (history_adjoins_top || !self.IsMainLineBuf())
		if !at_edge && has_multiline(top) {
			self.nuke_multiline_char_intersecting_with(0, self.columns, top, top+1, false)
		}
		// A new line comes in at the bottom, separating the chars crossing the bottom edge of the region
		self.nuke_multiline_chars_crossing(int(bottom))
	} else {
		// The bottom line is removed, cutting chars at the edge of the screen
		// if it is the last line of the screen
		if bottom+1 < self.lines && has_multiline(bottom) {
			self.nuke_multiline_char_intersecting_with(0, self.columns, bottom, bottom+1, false)
		}
		// A new line comes in at the top, separating the chars crossing the
		// top edge of the region, unless it is the history line above them
		if !(top == 0 && history_adjoins_top) {
			self.nuke_multiline_chars_crossing(int(top) - 1)
		}
	}
}

// Remove the multiline chars crossing the boundaries of an erase of lines [a, b)
func (self *Screen) nuke_multiline_chars_split_by_erase(how, a, b uint) {
	for _, top := range []bool{true, false} {
		if (top && how == 3) || (!top && how != 1) {
			continue
		}
		y := a
		if !top {
			y = b - 1
		}
		cp := self.linebuf.Line(y).Cells
		for x := uint(0); x < self.columns; x++ {
			c := &cp[x]
			if c.W2.Is_multicell() == 0 {
				continue
			}
			if (top && c.W2.Y() > 0) || (!top && uint(c.W2.Y())+1 < uint(c.W1.Scale())) {
				self.nuke_multicell_char_at(x, y, false)
			}
		}
	}
}

func has_multiline_cells_in_span(cells []Cell, start, count uint) bool {
	for x := start; x < start+count; x++ {
		if cells[x].W2.Is_multicell() != 0 && cells[x].W2.Y() != 0 {
			return true
		}
	}
	return false
}

// Remove all multicell chars intersecting the span of count cells at start in
// the cursor line, so that the span can be overwritten without tearing them
func (self *Screen) nuke_multicell_chars_in_span(start, count uint) {
	cp := self.linebuf.Line(self.Cursor.Y).Cells
	for x := start; x < start+count; x++ {
		if cp[x].W2.Is_multicell() != 0 {
			self.nuke_multicell_char_at(x, self.Cursor.Y, cp[x].W2.X() != 0)
		}
	}
}

// A linefeed scrolls when the cursor is on the bottom margin and otherwise
// moves the cursor down, unless it is on the last line, below the bottom margin
func (self *Screen) linefeed_moves_to_new_line() bool {
	return self.Cursor.Y == self.margin_bottom || self.Cursor.Y+1 < self.lines
}

// Move the cursor to the first place at or after it where there are
// required_width cells free of the lower rows of multiline chars, removing any
// other multicell chars in those cells.
func (self *Screen) move_cursor_past_multicell(required_width uint) bool {
	if required_width > self.columns {
		return false
	}
	for {
		cp := self.linebuf.Line(self.Cursor.Y).Cells
		for self.Cursor.X+required_width <= self.columns {
			if !has_multiline_cells_in_span(cp, self.Cursor.X, required_width) {
				self.nuke_multicell_chars_in_span(self.Cursor.X, required_width)
				return true
			}
			self.Cursor.X++
		}
		if (self.Modes.DECAWM || has_multiline_cells_in_span(cp, self.columns-required_width, required_width)) && self.linefeed_moves_to_new_line() {
			self.continue_to_next_line()
		} else {
			// Either there is no auto wrap or there is no new line to move to,
			// as the cursor is on the last line below the bottom margin, so
			// make space at the end of the line
			self.Cursor.X = self.columns - required_width
			self.nuke_multicell_chars_in_span(self.Cursor.X, required_width)
			return true
		}
	}
}

// Move the cursor so that required_width cells fit in the line after it, to the
// next line or back, as for any char, but, unlike move_cursor_past_multicell(),
// never past the lower rows of multiline chars. Used for parts of chars, which
// are drawn exactly where requested, removing the chars in the way.
func (self *Screen) move_cursor_to_fit(required_width uint) {
	if self.Cursor.X+required_width <= self.columns {
		return
	}
	if self.Modes.DECAWM && self.linefeed_moves_to_new_line() {
		self.continue_to_next_line()
	} else if required_width > self.columns {
		self.Cursor.X = 0
	} else {
		self.Cursor.X = self.columns - required_width
	}
}

// The rectangle of the block of a multicell char that is drawn, see the
// "Drawing part of a character" section of docs/text-sizing-protocol.rst
type multicell_part struct{ x, y, columns, rows uint }

// Whether c is the cell of the char mcd at the position of mcd in its block
func is_same_cell_of_char(c, mcd *Cell) bool {
	return c.continues_multicell_char_horizontally(mcd, mcd.W2.X())
}

// Whether the cells at the cursor, where part of the char mcd is about to be
// drawn, already are those cells of the char
func (self *Screen) span_has_same_cells_of_char(mcd Cell, part *multicell_part) bool {
	if self.Cursor.X+part.columns > self.columns || self.Cursor.Y+part.rows > self.lines {
		return false
	}
	for r := uint(0); r < part.rows; r++ {
		cp := self.linebuf.Line(self.Cursor.Y + r).Cells
		mcd.W2.Set_y(uint8(part.y + r))
		mcd.W2.Set_x(uint8(part.x))
		for c := uint(0); c < part.columns; c++ {
			if !is_same_cell_of_char(&cp[self.Cursor.X+c], &mcd) {
				return false
			}
			mcd.W2.Set_x(mcd.W2.X() + 1)
		}
	}
	return true
}

// Draw the cells of the multicell char mcd in part of its block, or all of
// them when part is nil
func (self *Screen) handle_fixed_width_multicell_command(mcd Cell, chars []rune, part *multicell_part) {
	whole := multicell_part{columns: uint(mcd.W2.Width()) * uint(mcd.W1.Scale()), rows: uint(mcd.W1.Scale())}
	// Parts are drawn exactly where requested, unlike complete chars, which
	// are moved past the lower rows of multiline chars in their way
	is_part := part != nil
	if part == nil {
		part = &whole
	}
	width, height := part.columns, part.rows
	max_height := self.margin_bottom - self.margin_top + 1
	if width > self.columns || height > max_height {
		return
	}
	chars = chars[:min(len(chars), max_num_codepoints_per_cell)]
	var s draw_state
	self.prepare_for_draw_text(&s)
	mcd.W1.Set_hyperlink_id(s.template.W1.Hyperlink_id())
	mcd.W2.Set_style_idx(s.template.W2.Style_idx())
	self.set_cell_chars(&mcd, chars)
	if len(chars) > 0 && is_glyph_block_codepoint(chars[0]) {
		self.bind_registered_glyph(&mcd, chars[0])
	}
	// The rows the char is written to are checked before the multicell chars
	// in its way are removed: a row whose text the char replaces keeps its record
	first_row := self.Cursor.Y
	if self.bidi_records {
		for y := first_row; y < min(first_row+height, self.lines); y++ {
			self.bidi_line_gets_text(y)
		}
	}
	// Cells drawn over the same cells of the same char replace them in place,
	// they are neither skipped, as lower rows of a multiline char, nor removed
	if is_part {
		self.move_cursor_to_fit(width)
	} else if !self.span_has_same_cells_of_char(mcd, part) {
		self.move_cursor_past_multicell(width)
	}
	moved_to_other_rows := self.Cursor.Y != first_row
	if height > 1 {
		if self.Cursor.Y <= self.margin_bottom {
			if available_height := self.margin_bottom - self.Cursor.Y + 1; height > available_height {
				extra_lines := height - available_height
				self.Scroll(extra_lines)
				self.Cursor.Y -= extra_lines
			}
		} else if available_height := self.lines - self.Cursor.Y; height > available_height {
			// Cursor is below the scroll region, which cannot be scrolled, so
			// move the cursor up until the cell fits on screen. height <=
			// max_height <= lines so this cannot underflow.
			self.Cursor.Y -= height - available_height
		}
	}
	if self.Modes.IRM {
		for y := self.Cursor.Y; y < self.Cursor.Y+height; y++ {
			self.insert_characters_at(self.Cursor.X, width, y, true)
		}
	}
	// Only a record written in bidi mode sets the flag, so with the mode off it cannot change in the loop
	records_rows := self.bidi_records_writes()
	for y := self.Cursor.Y; y < self.Cursor.Y+height; y++ {
		self.clear_intersecting_selections(y)
		cp := self.linebuf.Line(y).Cells
		self.linebuf.MarkLineDirty(y)
		if records_rows {
			if moved_to_other_rows {
				self.bidi_line_gets_text(y)
			}
			self.record_written_line(y, self.current_bidi_record())
		}
		mcd.W2.Set_x(uint8(part.x))
		mcd.W2.Set_y(uint8(part.y + (y - self.Cursor.Y)))
		for x := self.Cursor.X; x < self.Cursor.X+width; x++ {
			// Drawing the cells of a char over the same cells of the same char
			// replaces them without removing its other cells, so that programs
			// can draw the rows of a char, or parts of it, again individually
			if cp[x].W2.Is_multicell() != 0 && !is_same_cell_of_char(&cp[x], &mcd) {
				self.nuke_multicell_char_at(x, y, uint(cp[x].W2.X())+uint(cp[x].W2.Y()) > 0)
			}
			cp[x] = mcd
			mcd.W2.Set_x(mcd.W2.X() + 1)
		}
	}
	self.Cursor.X += width
	self.IsDirty = true
}

func (self *Screen) handle_variable_width_multicell_command(mcd Cell, chars []rune) {
	width := wcswidth.Stringwidth(string(chars))
	if width <= 0 {
		return
	}
	mcd.W2.Set_width(uint8(min(width, int(bits_max(width_bits)))))
	self.handle_fixed_width_multicell_command(mcd, chars, nil)
}

// Decode UTF-8, ignoring invalid bytes and C0 and C1 control characters
func decode_utf8_safe(payload []byte) []rune {
	ans := make([]rune, 0, len(payload))
	for len(payload) > 0 {
		r, sz := utf8.DecodeRune(payload)
		payload = payload[sz:]
		if r == utf8.RuneError && sz <= 1 {
			continue
		}
		if r >= ' ' && !(0x7f <= r && r <= 159) {
			ans = append(ans, r)
		}
	}
	return ans
}

// OSC 66, drawing text with an explicit size, see docs/text-sizing-protocol.rst
func (self *Screen) HandleMultiCellCommand(cmd *MultiCellCommand, payload []byte) {
	chars := decode_utf8_safe(payload)
	if len(chars) == 0 {
		return
	}
	var mcd Cell
	mcd.W2.Set_width(uint8(min(cmd.Width, bits_max(width_bits))))
	mcd.W1.Set_scale(uint8(max(1, min(cmd.Scale, bits_max(scale_bits)))))
	mcd.W1.Set_subscale_n(uint8(min(cmd.Subscale_n, bits_max(subscale_bits))))
	mcd.W1.Set_subscale_d(uint8(min(cmd.Subscale_d, bits_max(subscale_bits))))
	mcd.W1.Set_valign(uint8(min(cmd.Vertical_align, bits_max(valign_bits))))
	mcd.W1.Set_halign(uint8(min(cmd.Horizontal_align, bits_max(halign_bits))))
	mcd.W2.Set_is_multicell(1)
	if cmd.Part_x != 0 || cmd.Part_y != 0 || cmd.Part_columns != 0 || cmd.Part_rows != 0 {
		// Drawing part of the block of the char, which must be inside it
		if mcd.W2.Width() == 0 || cmd.Width != uint32(mcd.W2.Width()) || cmd.Scale > uint32(mcd.W1.Scale()) {
			return
		}
		block_width, block_height := uint(mcd.W2.Width())*uint(mcd.W1.Scale()), uint(mcd.W1.Scale())
		if uint(cmd.Part_x) >= block_width || uint(cmd.Part_y) >= block_height {
			return
		}
		part := multicell_part{x: uint(cmd.Part_x), y: uint(cmd.Part_y), columns: uint(cmd.Part_columns), rows: uint(cmd.Part_rows)}
		if part.columns == 0 {
			part.columns = block_width - part.x
		}
		if part.rows == 0 {
			part.rows = block_height - part.y
		}
		if uint(cmd.Part_columns) > block_width-part.x || uint(cmd.Part_rows) > block_height-part.y {
			return
		}
		if mcd.W1.Scale() > 1 {
			self.multiline_chars_used = true
		}
		self.handle_fixed_width_multicell_command(mcd, chars, &part)
		return
	}
	if mcd.W1.Scale() > 1 {
		self.multiline_chars_used = true
	}
	if mcd.W2.Width() != 0 {
		self.handle_fixed_width_multicell_command(mcd, chars, nil)
		return
	}
	var lc []rune
	var seg wcswidth.GraphemeSegmentationResult
	seg.Reset()
	mcd.W2.Set_natural_width(1)
	for _, ch := range chars {
		cp := wcswidth.CharPropsFor(ch)
		if cp.Is_invalid() != 0 {
			continue
		}
		seg = seg.Step(cp)
		if seg.Add_to_current_cell() != 0 || (cp.Width() == 0 && len(lc) > 0) {
			lc = append(lc, ch)
			continue
		}
		if len(lc) > 0 {
			self.handle_variable_width_multicell_command(mcd, lc)
		}
		switch w := cp.Width(); {
		case w == 0:
			// a spacing mark with no previous char is in a cell of its own
			if cp.Spacing_width() != 0 {
				lc = append(lc[:0], ch)
			} else {
				lc = lc[:0]
			}
		case w == -1:
			lc = lc[:0]
		default:
			lc = append(lc[:0], ch)
		}
	}
	if len(lc) > 0 {
		self.handle_variable_width_multicell_command(mcd, lc)
	}
}

// Whether a cursor at (x, y) in the screen is large, covering rows by columns
// cells of a multicell char. It is large in the top left cell of the part of
// the char present, which covers only the cells present, as a char can be cut
// off at the edges of the screen or drawn partially.
func (self *Screen) LargeCursorExtent(x, y uint) (rows, columns uint, ok bool) {
	if x >= self.columns || y >= self.lines {
		return 0, 0, false
	}
	cells := self.linebuf.Line(y).Cells
	c := &cells[x]
	if c.W2.Is_multicell() == 0 {
		return 0, 0, false
	}
	start, limit := multicell_char_columns(cells, x)
	if start != x {
		return 0, 0, false
	}
	if c.W2.Y() != 0 {
		// whether the char continues from the row above, rather than that row being the top row of the part of it present
		if above := self.scrollback_row_cells(int(y) - 1); above != nil && above[x].continues_multicell_char(c, c.W2.Y()-1) {
			return 0, 0, false
		}
	}
	// Only the rows that actually continue the char are counted, as the char can be cut off at the bottom of the screen
	rows = 1
	for ; uint(c.W2.Y())+rows < uint(c.W1.Scale()); rows++ {
		if y+rows >= self.lines || !self.linebuf.Line(y + rows).Cells[x].continues_multicell_char(c, uint8(uint(c.W2.Y())+rows)) {
			break
		}
	}
	return rows, limit - x, true
}
