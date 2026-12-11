// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"slices"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// The number of lines of the screen the input is laid out on. The rows that
// scroll off its top are kept in its history, which grows without limit, so the
// history and the screen together hold all the rows of the window, which is
// kept small by laying it out again from a later checkpoint, see View. It has
// to be taller than the tallest multiline char.
const screen_lines = 16

// How much of the input to parse at a time when laying out more of it, at
// most parse_step bytes and parse_step_lines newlines, so that parsing does
// not add many more rows than are needed
const parse_step = 16 * 1024
const parse_step_lines = 256

// The pager only needs the text, including scaled text, formatting and
// hyperlinks of its input, so all other escape codes are ignored. As the ones
// that move the cursor are ignored, the cursor is always at the end of the
// text. Records the row each line starts in.
type window_handler struct {
	vt.NoopHandler
	screen *vt.Screen
	parser *vt.Parser
	// The row each line starts in, the first line is that of the checkpoint
	line_starts []int
}

// Draw the text on the screen, noting the rows the lines after its hard line breaks start in
func (h *window_handler) Draw(text []rune) {
	if !is_hard_line_break(h.parser) {
		h.screen.Draw(text)
		return
	}
	for len(text) > 0 {
		idx := slices.Index(text, '\n')
		if idx < 0 {
			h.screen.Draw(text)
			return
		}
		h.screen.Draw(text[:idx+1])
		text = text[idx+1:]
		h.line_starts = append(h.line_starts, int(h.screen.ScrollbackCount())+int(h.screen.Cursor.Y))
	}
}

// Change the formatting of the text drawn after
func (h *window_handler) SelectGraphicRendition(params []int32, is_group bool) {
	h.screen.SelectGraphicRendition(params, is_group)
}

// Draw text in multiple cells, as text that is scaled, which takes up the rows below too
func (h *window_handler) HandleMultiCellCommand(cmd *vt.MultiCellCommand, payload []byte) {
	h.screen.HandleMultiCellCommand(cmd, payload)
}

// Make the text drawn after a hyperlink
func (h *window_handler) SetActiveHyperlink(id []byte, url []byte) {
	h.screen.SetActiveHyperlink(id, url)
}

// The input laid out in rows for a number of columns, from a checkpoint up to
// as far as it was needed. Rows are numbered from 0, the first row of the line
// of the checkpoint. Scaled text in the lines above the checkpoint, which can
// take up rows below it, is not drawn, so the rows of the first unsafe_lines
// lines can be missing some of it.
type window struct {
	src        *Source
	generation uint64
	columns    uint
	// The index of the checkpoint the window starts at and the number of its line
	checkpoint, first_line int
	h                      *window_handler
	// The offset of the input up to which it was parsed
	offset int64
}

// The number of lines after the first one of a window whose rows can be
// missing parts of scaled text drawn above the window. Scaled text takes up
// at most seven rows, so that it can reach at most the six rows below the one
// it is drawn in, and every line takes up a row.
const unsafe_lines = 7

// Lay out the input from the checkpoint, which is the one with the index, for the columns
func new_window(src *Source, generation uint64, idx int, cp checkpoint, columns uint) (*window, error) {
	s, err := vt.NewScreen(max(1, columns), screen_lines, vt.UnlimitedScrollback)
	if err != nil {
		return nil, err
	}
	// with the private flag false, LNM, so that a newline also returns to the
	// start of the line, as in the output of programs to a terminal
	s.SetMode(vt.LNM, false)
	s.Cursor.Style = cp.style
	if cp.hyperlink_url != "" {
		s.SetActiveHyperlink([]byte(cp.hyperlink_id), []byte(cp.hyperlink_url))
	}
	h := &window_handler{screen: s, line_starts: []int{0}}
	h.parser = vt.NewParser(h)
	return &window{src: src, generation: generation, columns: max(1, columns), checkpoint: idx, first_line: cp.line, h: h, offset: cp.offset}, nil
}

// Parse more of the input, returns false if there is no more of it
func (self *window) parse_more() bool {
	data := self.src.DataAt(self.generation, self.offset, parse_step)
	if len(data) == 0 {
		return false
	}
	if idx := index_of_nth_newline(data, parse_step_lines); idx > -1 {
		data = data[:idx+1]
	}
	self.h.parser.Parse(data)
	self.offset += int64(len(data))
	return true
}

// Parse the input until the line starts or the input ends. Returns false if the line did not start.
func (self *window) parse_to_line(line int) bool {
	for line-self.first_line >= len(self.h.line_starts) {
		if !self.parse_more() {
			return false
		}
	}
	return true
}

// Parse the input until the row and the one after it are complete, or the
// input ends. A row is complete once the cursor is far enough below it that
// drawing text cannot change it, which it can do by drawing over a part of a
// multiline char that is in the row.
func (self *window) parse_to_row(row int) {
	for self.cursor_row() <= row+unsafe_lines && self.parse_more() {
	}
}

// Parse all of the input
func (self *window) parse_to_end() {
	for self.parse_more() {
	}
}

// The row the cursor is in
func (self *window) cursor_row() int {
	return int(self.h.screen.ScrollbackCount()) + int(self.h.screen.Cursor.Y)
}

// The number of the last line that started, which can have no rows yet
func (self *window) last_line() int { return self.first_line + len(self.h.line_starts) - 1 }

// The number of rows parsed so far
func (self *window) num_rows() int {
	s := self.h.screen
	// the row the cursor is on has text if the cursor is not at its start, or
	// it was moved back to its start, by a carriage return, for example
	y := s.Cursor.Y
	if s.Cursor.X > 0 || has_text(s.Line(y).Cells) {
		y++
	}
	// multiline chars take up the rows below the row they are drawn on, which the cursor stays on
	for ; y < s.Lines(); y++ {
		if !has_multicell_cells(s.Line(y).Cells) {
			break
		}
	}
	return int(s.ScrollbackCount()) + int(y)
}

// Whether any of the cells have text
func has_text(cells []vt.Cell) bool {
	for i := range cells {
		if cells[i].HasText() || cells[i].W2.Is_multicell() != 0 {
			return true
		}
	}
	return false
}

// Whether any of the cells are part of a multicell char
func has_multicell_cells(cells []vt.Cell) bool {
	for i := range cells {
		if cells[i].W2.Is_multicell() != 0 {
			return true
		}
	}
	return false
}

// The row the line starts in, which must have started
func (self *window) line_start(line int) int { return self.h.line_starts[line-self.first_line] }

// The number of rows of the line, which must have started. Parses the input
// up to the start of the next line, the rows of the last line are those parsed
// so far.
func (self *window) rows_of_line(line int) int {
	if self.parse_to_line(line + 1) {
		return self.line_start(line+1) - self.line_start(line)
	}
	return max(0, self.num_rows()-self.line_start(line))
}

// The line the row is in, and the number of rows of the line above it. Rows
// past the start of the last line are in it.
func (self *window) line_of_row(row int) (line, skip int) {
	idx, found := slices.BinarySearch(self.h.line_starts, row)
	if !found {
		idx--
	}
	idx = max(0, idx)
	return self.first_line + idx, row - self.h.line_starts[idx]
}

// The rows first up to but not including limit, as text with the escape codes
// for their formatting and hyperlinks, ready to be written to a terminal at the
// start of a row. Fewer rows are returned if they were not parsed.
func (self *window) rows(first, limit int) []string {
	first, limit = max(0, first), min(limit, self.num_rows())
	if first >= limit {
		return nil
	}
	offset := int(self.h.screen.ScrollbackCount())
	return self.h.screen.RowsAsANSI(first-offset, limit-offset)
}
