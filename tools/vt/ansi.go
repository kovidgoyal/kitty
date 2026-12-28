// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strconv"
	"strings"
)

var _ = fmt.Print

// Writing lines as text with ANSI escape codes. This is a port of
// line_as_ansi() in kitty/line.c.

// The state of writing lines as ANSI, which is kept across lines so that
// formatting is only written when it changes
type ANSIState struct {
	Output []rune
	// If not nil, hyperlinks are written
	Hyperlinks          *HyperlinkPool
	active_hyperlink_id uint16
	prev_style          CellStyle
	// Whether the line before the one being written continues on it
	previous_line_continued bool
	// Whether the line being written continues the previous one, when it is written from its start
	continues_previous_line bool
	// Whether the prompt mark and image placements of the line being written
	// wait for its first text, see ExactCells
	exact_pending bool
	wrote_text    bool
	// Whether anything other than text was written for the line
	escape_code_written bool
	// Returns the cells of the row dy rows below, if dy is positive, or above the line being
	// written, nil if there is no such row. known is false if it is not known whether there is
	// such a row, in which case rows are assumed to continue multiline chars.
	NeighbourRow func(dy int) (cells []Cell, known bool)
	// The cell whose escape code for its size is currently open, if mc_open
	mc      Cell
	mc_open bool
	// The cells not written because they continue multiline chars written with the rows above
	skipped_start, skipped_limit                          uint
	skipped_before_line, skipped_to_end_of_continued_line bool
	// When set, the multicell chars, including wide chars, cut by the start
	// or end of the range of cells written by WriteLine() are written as the
	// parts of them in the range, rather than not at all or whole
	ClipMulticellChars bool
	// When set, the cells are written so that a new screen gets the same
	// cells: chars of natural width in a single cell that were drawn with the
	// text sizing protocol are written with it, so that their cells are
	// multicell, as a terminal does not make cells of plain chars of width
	// one multicell, tabs are written as spaces that are then marked as those
	// of a tab, see Screen.MarkTabCells(). The placements, whose cmd is placed at the cursor without moving
	// it, are written with the cursor moved to their column and back, at the
	// start of the line, or for a line that continues the previous one, once
	// its first text is written, as the cursor is on the previous line until
	// then, which is also when its prompt mark is written.
	ExactCells bool
	// For ExactCells, the number of cells of a tab written as spaces that are
	// yet to be marked, and the number of cells the tab covers plus one when
	// the first of them is the tab cell, see write_tab_mark()
	tab_mark_cells, tab_mark_tab uint
	// When set, tabs are written as spaces, for text that is not written at
	// the tab stops of the terminal, for example, when it is scrolled sideways
	ExpandTabs bool
	// If not nil, called with the column and the style of each cell that is
	// written, which it can change, for example, to highlight some cells
	Restyle func(x uint, style *CellStyle)
	// The range of cells being written by WriteLine()
	clip_start, clip_limit uint
	// The cell after the last one written by WriteLine(), the cells from it
	// to the end of the range are blank
	written_limit uint
	// The bidi record of the paragraph being written, whose controls are set
	// for its text, and those of its controls not written yet, which are
	// written before the next text, see bidi_row_start()
	bidi_open, bidi_prefix LineAttrs
	// The placements of images that start in the line being written, sorted
	// by column, for the scrollback pager, see graphics_manager.pager_placements(),
	// or for ExactCells
	placements []pager_placement
}

func (self *ANSIState) write(s string) {
	for _, ch := range s {
		self.Output = append(self.Output, ch)
	}
}

func (self *ANSIState) write_sgr(val string) {
	self.close_multicell()
	self.escape_code_written = true
	self.write("\x1b[" + val + "m")
}

func (self *ANSIState) write_hyperlink(hid uint16) {
	self.close_multicell()
	self.escape_code_written = true
	var key string
	if hid != 0 {
		key = self.Hyperlinks.Get(hid, false)
	}
	// keys are of the form id:url, are valid UTF-8 and id cannot contain a colon
	id, url, found := strings.Cut(key, ":")
	if !found {
		hid = 0
	}
	self.active_hyperlink_id = hid
	switch {
	case hid == 0:
		self.write("\x1b]8;;\x1b\\")
	case id != "":
		self.write("\x1b]8;id=" + id + ";" + url + "\x1b\\")
	default:
		self.write("\x1b]8;;" + url + "\x1b\\")
	}
}

func color_as_sgr(c CellColor, simple_code, aix_code, complex_code int) string {
	switch c.Kind() {
	case COLOR_INDEX:
		val := int(c.Value())
		if val < 16 && simple_code != 0 {
			if val < 8 {
				return strconv.Itoa(simple_code+val) + ";"
			}
			return strconv.Itoa(aix_code+val-8) + ";"
		}
		return fmt.Sprintf("%d:5:%d;", complex_code, val)
	case COLOR_RGB:
		r, g, b := c.RGB()
		return fmt.Sprintf("%d:2:%d:%d:%d;", complex_code, r, g, b)
	}
	return strconv.Itoa(complex_code+1) + ";" // reset
}

func decoration_as_sgr(decoration uint8) string {
	switch decoration {
	case 1:
		return "4;"
	case 2, 3, 4, 5:
		return fmt.Sprintf("4:%d;", decoration)
	}
	return "24;"
}

// The SGR parameters that change the style prev into the style cell
// SGR returns the escape code that changes the default style to this one,
// empty if this is the default style
func (self CellStyle) SGR() string {
	if s := style_as_sgr(&self, &CellStyle{}); s != "" {
		return "\x1b[" + s + "m"
	}
	return ""
}

func style_as_sgr(cell, prev *CellStyle) string {
	var sb strings.Builder
	ca, pa := cell.Attrs, prev.Attrs
	if ca.Bold() != pa.Bold() || ca.Dim() != pa.Dim() {
		if ca.Bold() != 0 && ca.Dim() != 0 {
			if pa.Bold() == 0 {
				sb.WriteString("1;")
			}
			if pa.Dim() == 0 {
				sb.WriteString("2;")
			}
		} else {
			sb.WriteString("22;")
			if ca.Bold() != 0 {
				sb.WriteString("1;")
			}
			if ca.Dim() != 0 {
				sb.WriteString("2;")
			}
		}
	}
	flag := func(on, was uint8, set, unset string) {
		if on != was {
			if on != 0 {
				sb.WriteString(set)
			} else {
				sb.WriteString(unset)
			}
		}
	}
	flag(ca.Italic(), pa.Italic(), "3;", "23;")
	flag(ca.Reverse(), pa.Reverse(), "7;", "27;")
	flag(ca.Strike(), pa.Strike(), "9;", "29;")
	flag(ca.Blink(), pa.Blink(), "5;", "25;")
	if cell.Fg != prev.Fg {
		sb.WriteString(color_as_sgr(cell.Fg, 30, 90, 38))
	}
	if cell.Bg != prev.Bg {
		sb.WriteString(color_as_sgr(cell.Bg, 40, 100, 48))
	}
	if cell.Decoration_fg != prev.Decoration_fg {
		sb.WriteString(color_as_sgr(cell.Decoration_fg, 0, 0, decoration_fg_code))
	}
	if ca.Decoration() != pa.Decoration() {
		sb.WriteString(decoration_as_sgr(ca.Decoration()))
	}
	return strings.TrimSuffix(sb.String(), ";")
}

// The number of cells up to and including the last one with text
func xlimit_for_line(cells []Cell) uint {
	xlimit := uint(len(cells))
	for xlimit > 0 && cells[xlimit-1].Ch == 0 {
		xlimit--
	}
	return xlimit
}

// The text size escape code that draws the part of a multicell char that is
// columns by rows cells, nil if the whole char is drawn
type multicell_ansi_part struct{ columns, rows uint }

func (self *ANSIState) write_multicell_prefix(mcd *Cell, part *multicell_ansi_part) {
	// When part is not nil, the escape code draws the part of the char
	// that is part.columns by part.rows cells from the cell mcd
	self.mc, self.mc_open = *mcd, true
	self.escape_code_written = true
	self.write("\x1b]66;")
	var params []string
	add := func(name string, val uint) { params = append(params, name+"="+strconv.FormatUint(uint64(val), 10)) }
	if mcd.W2.Natural_width() == 0 || part != nil {
		add("w", uint(mcd.W2.Width()))
	}
	if mcd.W1.Scale() > 1 {
		add("s", uint(mcd.W1.Scale()))
	}
	if mcd.W1.Subscale_n() != 0 {
		add("n", uint(mcd.W1.Subscale_n()))
	}
	if mcd.W1.Subscale_d() != 0 {
		add("d", uint(mcd.W1.Subscale_d()))
	}
	if mcd.W1.Valign() != 0 {
		add("v", uint(mcd.W1.Valign()))
	}
	if mcd.W1.Halign() != 0 {
		add("h", uint(mcd.W1.Halign()))
	}
	if part != nil {
		if mcd.W2.X() != 0 {
			add("x", uint(mcd.W2.X()))
		}
		if mcd.W2.Y() != 0 {
			add("y", uint(mcd.W2.Y()))
		}
		if part.columns != mcd.multicell_x_limit()-uint(mcd.W2.X()) {
			add("c", part.columns)
		}
		if part.rows != uint(mcd.W1.Scale())-uint(mcd.W2.Y()) {
			add("r", part.rows)
		}
	}
	self.write(strings.Join(params, ":"))
	self.write(";")
}

func (self *ANSIState) close_multicell() {
	if self.mc_open {
		self.Output = append(self.Output, '\a')
		self.mc_open = false
	}
}

func (self *ANSIState) start_multicell_if_needed(c *Cell) {
	if c.W2.Natural_width() == 0 || (self.ExactCells && c.W2.Width() == 1) || c.W1.Scale() > 1 || c.W1.Subscale_n() != 0 || c.W1.Subscale_d() != 0 || c.W1.Valign() != 0 || c.W1.Halign() != 0 {
		self.write_multicell_prefix(c, nil)
	}
}

func multicell_is_continuation_of_previous(prev, curr *Cell) bool {
	if prev.W1.Scale() != curr.W1.Scale() || prev.W1.Subscale_n() != curr.W1.Subscale_n() || prev.W1.Subscale_d() != curr.W1.Subscale_d() ||
		prev.W1.Valign() != curr.W1.Valign() || prev.W1.Halign() != curr.W1.Halign() {
		return false
	}
	// All the text of an escape code with a non zero width is drawn in a single block, so only chars of natural width, whose
	// text is split into cells, can be written in the same escape code
	return prev.W2.Natural_width() != 0 && curr.W2.Natural_width() != 0
}

func (self *ANSIState) neighbour_row(dy int) (cells []Cell, known bool) {
	if self.NeighbourRow == nil {
		return nil, false
	}
	return self.NeighbourRow(dy)
}

// The number of rows, up to max, next to the line being written, below it
// when step is 1 and above it when step is -1, that continue the multicell
// char whose cells in the line are in the columns [start, limit). Rows that
// are not known are assumed to continue it.
func (self *ANSIState) rows_continuing_multicell_char(line Line, start, limit uint, step int, max uint) uint {
	ref := &line.Cells[start]
	for n := uint(0); n < max; n++ {
		dy := step * int(n+1)
		other, known := self.neighbour_row(dy)
		if !known {
			return max
		}
		y := int(ref.W2.Y()) + dy
		if other == nil || y < 0 || !other[start].continues_multicell_char(ref, uint8(y)) {
			return n
		}
		if ostart, olimit := multicell_char_columns(other, start); ostart != start || olimit != limit {
			return n
		}
	}
	return max
}

// A multicell char is written at its first cell. When
// skip_multiline_non_zero_lines is true, chars continuing from the row
// above are not written, as they are written with it. A complete char,
// whose top row is the line, is written as such, with its rows below the
// line, as a terminal skips the cells of the rows after the first of a
// multiline char when writing the lines below. Otherwise the part of the
// char present, from the line down, is written, see the "Drawing part of
// a character" section of docs/text-sizing-protocol.rst.
// Returns the number of cells after it that are covered by it, which is non zero for tabs.
func (self *ANSIState) text_in_cell(line Line, x uint, skip_multiline_non_zero_lines bool) (num_cells_to_skip_for_tab uint) {
	c := &line.Cells[x]
	is_part := false
	if c.W2.Is_multicell() != 0 {
		start, limit := multicell_char_columns(line.Cells, x)
		// The columns of the char that are written, when it is cut by the range of cells written
		part_start, part_limit := start, limit
		if self.ClipMulticellChars {
			if start < self.clip_start && x == self.clip_start {
				part_start = x
			}
			part_limit = min(limit, self.clip_limit)
		}
		if x != part_start {
			return 0
		}
		clipped := part_start != start || part_limit != limit
		if skip_multiline_non_zero_lines && c.W2.Y() != 0 && self.rows_continuing_multicell_char(line, start, limit, -1, 1) != 0 {
			if self.skipped_limit == 0 || self.skipped_limit != start {
				self.skipped_start = start
			}
			self.skipped_limit = limit
			return 0
		}
		var below uint
		if scale, y := uint(c.W1.Scale()), uint(c.W2.Y()); scale > y+1 {
			below = scale - y - 1
		}
		var down uint
		if below != 0 {
			down = self.rows_continuing_multicell_char(line, start, limit, 1, below)
		}
		if !clipped && c.W2.Y() == 0 && down == below && multicell_char_columns_are_complete(line.Cells, start, limit) {
			if self.mc_open {
				if !multicell_is_continuation_of_previous(&self.mc, c) {
					self.close_multicell()
					self.start_multicell_if_needed(c)
				}
			} else {
				self.start_multicell_if_needed(c)
			}
		} else {
			self.close_multicell()
			var skipped bool
			if self.skipped_limit != 0 {
				skipped = self.skipped_limit == x
			} else {
				skipped = self.skipped_before_line && x == 0
			}
			if skipped {
				// A terminal moves the cursor past the cells not written when
				// writing text over them, but parts are drawn exactly at the
				// cursor. So write a space, which is moved past them, and move
				// back over it, rather than moving the cursor forward, which
				// would not wrap when the cells are at the start of a line
				// that continues the line above.
				self.write(" \x1b[D")
				self.escape_code_written = true
			}
			self.write_multicell_prefix(c, &multicell_ansi_part{part_limit - part_start, down + 1})
			is_part = true
		}
	} else {
		self.close_multicell()
	}
	self.skipped_limit = 0
	self.skipped_before_line = false

	self.wrote_text = true
	pos := len(self.Output)
	self.Output = line.append_cell_text(self.Output, c)
	if len(self.Output) > pos {
		switch self.Output[pos] {
		case 0:
			self.Output[pos] = ' '
		case '\t':
			if self.ExpandTabs {
				// the cells the tab covers have spaces and are written as such
				self.Output[pos] = ' '
				self.Output = self.Output[:pos+1]
			} else if n := len(self.Output) - pos; n > 1 {
				num_cells_to_skip_for_tab = uint(self.Output[pos+1])
				self.Output = self.Output[:pos+1]
				if self.ExactCells {
					// the cells the tab covers are written as they are, a tab moving the cursor cannot
					// recreate them, for example, when a resize split it between two lines
					self.Output[pos] = ' '
					self.tab_mark_cells, self.tab_mark_tab = 1, num_cells_to_skip_for_tab+1
					num_cells_to_skip_for_tab = 0
				} else if len(self.placements) > 0 && uint(self.placements[0].column) <= x+num_cells_to_skip_for_tab {
					// An image starts in the cells the tab moves the cursor over, so they are written as spaces, as
					// images are placed at the cursor, see write_placements_before()
					self.Output[pos] = ' '
					num_cells_to_skip_for_tab = 0
				}
			}
		}
	}
	// A part is never continued by the next char, as it is drawn in a block of cells of its own
	if is_part {
		self.close_multicell()
	}
	return num_cells_to_skip_for_tab
}

// Once the last of the cells of a tab in this line is written, at pos, mark
// them, as they were written as spaces, see ExactCells
func (self *ANSIState) write_tab_mark(cells []Cell, pos, limit uint) {
	if cells[pos].is_tab_filler() {
		self.tab_mark_cells++
	}
	if self.tab_mark_cells == 0 || (pos+1 < limit && cells[pos+1].is_tab_filler()) {
		return
	}
	self.close_multicell()
	self.escape_code_written = true
	self.write("\x1b[=" + strconv.FormatUint(uint64(self.tab_mark_cells), 10))
	if self.tab_mark_tab > 0 {
		self.write(";" + strconv.FormatUint(uint64(self.tab_mark_tab), 10))
	}
	self.write("w")
	self.tab_mark_cells, self.tab_mark_tab = 0, 0
}

// Whether ExactCells reproduces the empty cell at x by erasing it. Erasing
// removes the hyperlink, so one with a hyperlink is written as a space, except
// after the text of the line, at text_limit, where a space would change the text.
func is_erased_exactly(cells []Cell, x, text_limit uint) bool {
	c := &cells[x]
	return c.is_blank() && (x >= text_limit || c.W1.Hyperlink_id() == 0)
}

// Write the blank cells from x, that have the same style, without drawing in
// them, returning the column after them. The current style must be theirs, see
// ExactCells
func (self *ANSIState) write_exact_blanks(line Line, x, limit, text_limit uint) uint {
	cells := line.Cells
	end := x + 1
	// The run ends before the next image placement, so that the ones up to it
	// are written by write_exact_pending(), which drops those at the end of the line
	for end < limit && is_erased_exactly(cells, end, text_limit) && cells[end].W2.Style_idx() == cells[x].W2.Style_idx() &&
		(len(self.placements) == 0 || end < uint(self.placements[0].column)) {
		end++
	}
	self.close_multicell()
	self.skipped_limit, self.skipped_before_line = 0, false
	if self.continues_previous_line && !self.wrote_text {
		// The cursor can still be waiting to wrap in the line above, which only
		// drawing does. The space is erased along with the other blank cells.
		self.write(" ")
	}
	self.write(fmt.Sprintf("\x1b[%dG\x1b[%dX\x1b[%dG", x+1, end-x, end+1))
	self.wrote_text, self.escape_code_written = true, true
	if self.exact_pending {
		self.write_exact_pending(line, end)
	}
	return end
}

// Write the placements of images that start in the cells before column x. The pager places an image at the cursor, so
// one that starts in a cell after the first of a char that takes up more than one is placed after the char. One at the
// start of a row that continues the row above is written where the cursor waits to wrap, which the pager places at the
// start of the text after it.
func (self *ANSIState) write_placements_before(x uint) {
	if self.ExactCells {
		return
	}
	for len(self.placements) > 0 && uint(self.placements[0].column) < x {
		self.close_multicell()
		self.escape_code_written = true
		self.write(self.placements[0].cmd)
		self.placements = self.placements[1:]
	}
}

// Write the placements of images that start in the cells after the text of the line, at column x, with the default
// style and no hyperlink, moving the cursor to them with spaces, as the scrollback pager places images at the cursor
func (self *ANSIState) write_placements_after_text(x uint) {
	if len(self.placements) == 0 || self.ExactCells {
		return
	}
	if self.active_hyperlink_id != 0 {
		self.write_hyperlink(0)
	}
	if self.prev_style != (CellStyle{}) {
		self.write_sgr("")
		self.prev_style = CellStyle{}
	}
	for len(self.placements) > 0 {
		for ; x < uint(self.placements[0].column); x++ {
			self.close_multicell()
			self.Output = append(self.Output, ' ')
		}
		self.wrote_text = true
		self.write_placements_before(x + 1)
	}
}

// Whether all the columns of the multicell char are present
func multicell_char_columns_are_complete(cells []Cell, start, limit uint) bool {
	return cells[start].W2.X() == 0 && limit-start == cells[start].multicell_x_limit()
}

// The blank cells at the end of a line that continues on the next line are
// written as well, so that a terminal writing the text wraps it at the same
// place, rather than continuing the next line after the last non-blank cell.
// Except when they are fewer than the cells of the char at the start of the
// next line, which was wrapped as it did not fit in them, as a terminal
// writing the text wraps it as well. They are also not written when the next
// line is not known.
func (self *ANSIState) continued_line_limit(line Line, skip_multiline_non_zero_lines bool) uint {
	xnum := uint(len(line.Cells))
	xlimit := xlimit_for_line(line.Cells)
	if xlimit == xnum {
		return xlimit
	}
	// When the cells before them are not written, as they continue a
	// multiline char written with the rows above, a terminal writing the text
	// is before those cells, so the blank cells are written to move past them
	if xlimit > 0 && skip_multiline_non_zero_lines {
		if last := &line.Cells[xlimit-1]; last.W2.Is_multicell() != 0 && last.W2.Y() != 0 {
			start, limit := multicell_char_columns(line.Cells, xlimit-1)
			if self.rows_continuing_multicell_char(line, start, limit, -1, 1) != 0 {
				return xnum
			}
		}
	}
	below, known := self.neighbour_row(1)
	if !known || below == nil {
		return xlimit
	}
	// The cells at the start of the next line continuing a multiline char
	// from this line are not written in it, so they are not a char that was wrapped
	if b := &below[0]; b.W2.Is_multicell() != 0 && b.W2.Y() != 0 && line.Cells[0].continues_multicell_char(b, b.W2.Y()-1) {
		return xnum
	}
	width := uint(1)
	if below[0].W2.Is_multicell() != 0 {
		_, width = multicell_char_columns(below, 0)
	}
	if xnum-xlimit < width {
		return xlimit
	}
	return xnum
}

func (self *ANSIState) finish_line(line Line, continues_previous_line, continued bool) {
	if continues_previous_line && !self.wrote_text {
		// A terminal writing the text is at the end of the line above, which
		// continues on this line, until text is written for this line, so
		// that the line break after this line would be written in this line.
		// So write a space in its first blank cell, the cells before it are
		// not written, as they continue multiline chars written with the rows
		// above, and a terminal moves text written over them past them.
		for i, c := range line.Cells {
			if c.Ch == 0 && c.W2.Is_multicell() == 0 {
				self.close_multicell()
				if self.ExactCells {
					// The current style can be that of the cells not written,
					// while erasing leaves the cell with its own
					if cs := *line.Style(uint(i)); cs != self.prev_style {
						self.write_sgr(style_as_sgr(&cs, &self.prev_style))
						self.prev_style = cs
					}
				}
				self.Output = append(self.Output, ' ')
				if self.ExactCells {
					// the cell is blank, so erase the space
					self.write("\x1b[D\x1b[X")
				}
				if self.exact_pending {
					self.write_exact_pending(line, uint(i)+1)
				}
				break
			}
		}
	}
	if self.exact_pending {
		// no text was written, so the cursor is not on the line
		self.exact_pending = false
		self.placements = nil
	}
	self.previous_line_continued = continued
}

// The prompt mark of the line, if any
func prompt_mark(line Line) string {
	switch PromptKind(line.Attrs.Prompt_kind()) {
	case PROMPT_START:
		return "\x1b]133;A\x1b\\"
	case SECONDARY_PROMPT:
		return "\x1b]133;A;k=s\x1b\\"
	case OUTPUT_START:
		return "\x1b]133;C\x1b\\"
	}
	return ""
}

// The column the cursor is in before the char in cell x is written, with the
// chars before it written, see ExactCells
func exact_cursor_before(cells []Cell, x uint) uint {
	if x >= uint(len(cells)) {
		return uint(len(cells))
	}
	if c := &cells[x]; c.W2.Is_multicell() != 0 && c.W2.X() != 0 && c.W2.Y() == 0 {
		// in the char, which was written
		return x - uint(c.W2.X()) + cells[x-uint(c.W2.X())].multicell_x_limit()
	}
	return x
}

// Write the placements with the cursor moved to their column, then back to
// column x, see ExactCells
func (self *ANSIState) write_exact_placements(x uint) {
	if len(self.placements) == 0 {
		return
	}
	self.close_multicell()
	self.escape_code_written = true
	for _, p := range self.placements {
		self.write(fmt.Sprintf("\x1b[%dG", p.column+1))
		self.write(p.cmd)
	}
	self.write(fmt.Sprintf("\x1b[%dG", x+1))
	self.placements = nil
}

// The first text of a line that continues the previous one is written, which
// put the cursor in column x of the line, see ExactCells
func (self *ANSIState) write_exact_pending(line Line, x uint) {
	self.exact_pending = false
	if mark := prompt_mark(line); mark != "" {
		self.close_multicell()
		self.escape_code_written = true
		self.write(mark)
	}
	if x < uint(len(line.Cells)) {
		self.write_exact_placements(x)
	} else {
		// The text fills the line, so the cursor waits to wrap, which moving it would end
		self.placements = nil
	}
}

// Write the line to the output of s, from start_at to stop_before, preceded by
// prefix_char if non zero. See text_in_cell() for skip_multiline_non_zero_lines.
// Returns whether any escape codes were written.
func (self *ANSIState) WriteLine(line Line, start_at, stop_before uint, prefix_char rune, skip_multiline_non_zero_lines bool) bool {
	cells := line.Cells
	xnum := uint(len(cells))
	continued := cells[xnum-1].W1.Next_char_was_wrapped() != 0
	limit := xlimit_for_line(cells)
	if continued {
		limit = self.continued_line_limit(line, skip_multiline_non_zero_lines)
	}
	limit = min(stop_before, limit)
	// cells from this one on are empty
	text_limit := min(limit, xlimit_for_line(cells))
	if self.ExactCells {
		// blank cells with a style are written too
		for x := xnum; x > limit; x-- {
			if cells[x-1].is_blank() && *line.Style(x - 1) != (CellStyle{}) {
				limit = x
				break
			}
		}
	}
	self.clip_start, self.clip_limit = start_at, stop_before
	self.written_limit = max(start_at, limit)
	continues_previous_line := self.previous_line_continued && start_at == 0
	self.continues_previous_line = continues_previous_line
	self.previous_line_continued = false
	self.wrote_text = false
	self.mc_open = false
	self.skipped_limit = 0
	self.skipped_before_line = self.skipped_to_end_of_continued_line && start_at == 0
	self.skipped_to_end_of_continued_line = false
	self.escape_code_written = false
	if prefix_char != 0 {
		self.close_multicell()
		self.Output = append(self.Output, prefix_char)
	}
	if self.ExactCells && start_at == 0 {
		if self.exact_pending = continues_previous_line; !continues_previous_line {
			// the cursor is at the start of the line
			self.write_exact_placements(0)
		}
	}
	if start_at == 0 && !self.exact_pending {
		if mark := prompt_mark(line); mark != "" {
			self.close_multicell()
			self.escape_code_written = true
			self.write(mark)
		}
	}
	// after the mark, so that output cut at the mark keeps it
	if self.bidi_prefix != 0 {
		self.bidi_write_prefix()
	}
	if limit <= start_at {
		if self.Hyperlinks != nil && self.active_hyperlink_id != 0 && start_at == 0 && cells[0].W1.Hyperlink_id() == 0 {
			self.write_hyperlink(0)
		}
		self.write_placements_after_text(start_at)
		self.finish_line(line, continues_previous_line, continued && stop_before >= xnum)
		return self.escape_code_written
	}
	prev_style_idx := ^uint32(0)
	for pos := start_at; pos < limit; pos++ {
		if len(self.placements) > 0 {
			self.write_placements_before(pos + 1)
		}
		if self.Hyperlinks != nil {
			if hid := cells[pos].W1.Hyperlink_id(); hid != self.active_hyperlink_id {
				self.write_hyperlink(hid)
			}
		}
		if style_idx := cells[pos].W2.Style_idx(); style_idx != prev_style_idx || self.Restyle != nil {
			// consecutive cells usually have the same style
			prev_style_idx = style_idx
			cs := line.text_cache.Styles.Get(style_idx)
			if self.Restyle != nil {
				st := *cs
				self.Restyle(pos, &st)
				cs = &st
			}
			if *cs != self.prev_style {
				if sgr := style_as_sgr(cs, &self.prev_style); sgr != "" {
					self.write_sgr(sgr)
				}
				self.prev_style = *cs
			}
		}
		if self.ExactCells && is_erased_exactly(cells, pos, text_limit) {
			pos = self.write_exact_blanks(line, pos, limit, text_limit) - 1
			continue
		}
		for n := self.text_in_cell(line, pos, skip_multiline_non_zero_lines); n > 0 && pos+1 < limit && cells[pos+1].is_tab_filler(); n-- {
			pos++
		}
		if self.exact_pending && self.wrote_text {
			self.write_exact_pending(line, exact_cursor_before(cells, pos+1))
		}
		// after the cursor is moved to this line, when it continues the previous one
		if self.ExactCells && (self.tab_mark_cells > 0 || cells[pos].is_tab_filler()) {
			self.write_tab_mark(cells, pos, limit)
		}
	}
	self.write_placements_after_text(limit)
	self.finish_line(line, continues_previous_line, continued && stop_before >= xnum)
	self.close_multicell()
	// A terminal writing the text of the next line moves the cursor past the cells not written at the end of this line
	self.skipped_to_end_of_continued_line = self.skipped_limit == xnum && continued
	if self.Hyperlinks != nil && self.active_hyperlink_id != 0 && limit < xnum && cells[limit].W1.Hyperlink_id() == 0 {
		self.write_hyperlink(0)
	}
	return self.escape_code_written
}

// The line with ANSI escape codes for its formatting, but not hyperlinks
func (self Line) AsANSI() string {
	var s ANSIState
	s.bidi_row_start(self)
	s.WriteLine(self, 0, uint(len(self.Cells)), 0, true)
	if s.bidi_open != 0 {
		s.bidi_close()
	}
	return string(s.Output)
}

// Serializing bidi text as ANSI: the controls a paragraph was written under
// are set where the text of its first line holding a record starts and reset
// to their defaults where the paragraph ends, so that the state is the default
// at every hard line break and a paragraph written back is laid out as it was.
// Call bidi_row_start() before WriteLine() writes a line, which writes the
// controls opened, and bidi_row_end() after it.

// ansi_bidi_row_start() in kitty/lineops.h
func (self *ANSIState) bidi_row_start(line Line) {
	if self.bidi_open == 0 && line.Attrs.Bidi_stamp() != 0 {
		self.bidi_open = line_bidi_record(line)
		self.bidi_prefix = self.bidi_open
	}
}

// After a line was written, continued when the next line continues its paragraph
func (self *ANSIState) bidi_row_end(continued bool) {
	if self.bidi_open != 0 && !continued {
		self.bidi_close()
	}
}

// Starts writing lines whose paragraph holds the record above in the lines
// before them, see Screen.bidi_record_above(). Unless written is set, the
// output before them did not open it, so its controls are written before the
// first line.
func (self *ANSIState) bidi_continue(above LineAttrs, written bool) {
	self.bidi_open, self.bidi_prefix = above, above
	if written {
		self.bidi_prefix = 0
	}
}

// The controls that differ from their defaults: BDSM, CSI ? 2501 and SCP
func (self *ANSIState) bidi_write_prefix() {
	a := self.bidi_prefix
	self.bidi_prefix = 0
	self.escape_code_written = true
	self.write("\x1b[8h")
	if a.Bidi_auto() != 0 {
		self.write("\x1b[?2501h")
	}
	if a.Bidi_rtl() != 0 {
		self.write("\x1b[2 k")
	}
}

// Resets the controls of the open paragraph to their defaults
func (self *ANSIState) bidi_close() {
	a := self.bidi_open
	self.bidi_open, self.bidi_prefix = 0, 0
	self.escape_code_written = true
	self.write("\x1b[8l")
	if a.Bidi_auto() != 0 {
		self.write("\x1b[?2501l")
	}
	if a.Bidi_rtl() != 0 {
		self.write("\x1b[0 k")
	}
}
