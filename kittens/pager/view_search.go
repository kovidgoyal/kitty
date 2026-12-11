// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// Highlight the matches of the search, nil for none, with the style of the
// cells changed by match_style, and the match gone to by current_style
func (self *View) SetSearch(s *Search, match_style, current_style func(*vt.CellStyle)) {
	self.search, self.has_current = s, false
	self.match_style, self.current_style = match_style, current_style
}

// Where the first char of a match is shown, so that it can be found in the
// rows of a window that does not have its line from its start, see restyle()
type match_position struct {
	// The layout it was found for, the number of columns lines are wrapped at, if they are
	wrap    bool
	columns uint
	// The row of the line the char is in and its column when lines are
	// wrapped, otherwise its column counting from the start of the line
	row    int
	column int
}

// The cells of a match in a row of the window, see restyle()
type match_mark struct {
	first, last uint
	current     bool
}

// The function changing the style of the cells of the matches of the search
// in the rows top up to but not including bottom of the window, nil if
// there are none. The matches found by the search are offsets in the text of
// a line, see line_text, so they are used for the lines the window has from
// their start. For the other lines, the long lines that start above the
// rows the window has, or that start before its band, only some of the text
// is known, so the matches are found again in that text, and none is the
// current one.
func (self *View) restyle(w *window, top, bottom int) func(row int, x uint, style *vt.CellStyle) {
	s := self.search
	if s == nil || bottom <= top {
		return nil
	}
	marks := map[int][]match_mark{}
	first_line, _ := w.line_of_row(top)
	last_line, _ := w.line_of_row(bottom - 1)
	var lt line_text
	var found []Match
	for line := first_line; line <= min(last_line, w.last_line()); line++ {
		lt.reset()
		first, limit, from_start := w.rows_of(line)
		if !from_start {
			first = max(first, top)
		}
		for row := first; row < min(limit, bottom); row++ {
			lt.append_row(w.row_line(row), row)
		}
		var matches []Match
		known := false
		if from_start {
			matches, known = s.in_line(line)
		}
		if !known {
			// a line the search has not got to yet, or of which only some text is known
			found = find_in_line(s.re, line, lt.text, found[:0])
			matches = found
		}
		for _, m := range matches {
			current := self.has_current && (known && self.current == m || !known && self.is_current_at(w, line, &lt, m))
			for _, sp := range lt.spans(m.Start, m.End) {
				if top <= sp.row && sp.row < bottom {
					marks[sp.row] = append(marks[sp.row], match_mark{sp.first, sp.last, current})
				}
			}
		}
	}
	if len(marks) == 0 {
		return nil
	}
	return func(row int, x uint, style *vt.CellStyle) {
		for _, m := range marks[row] {
			if m.first <= x && x <= m.last {
				if m.current {
					self.current_style(style)
				} else {
					self.match_style(style)
				}
				return
			}
		}
	}
}

// Whether the match found in the text of some rows of the line of the window
// is the current match, as it is where the current match was shown, see
// ShowMatch()
func (self *View) is_current_at(w *window, line int, lt *line_text, m Match) bool {
	p := self.current_at
	if m.Line != self.current.Line || m.End-m.Start != self.current.End-self.current.Start || p.wrap != self.wrap ||
		self.wrap && p.columns != self.columns {
		return false
	}
	row, x, ok := lt.position_of(m.Start)
	if !ok {
		return false
	}
	if self.wrap {
		return row-w.line_start(line) == p.row && int(x) == p.column
	}
	return int(x)+w.layout.origin == p.column
}

// Where the char at the offset of the text of the line is shown: the row of
// the line it is in and its column, when lines are wrapped, and its column
// counting from the start of the line, as if it were not wrapped. ok is false
// if the line is not in the input, or has less text.
func (self *View) position_in_line(line, offset int) (row, x, column int, ok bool) {
	l := layout{wrap: true, columns: self.columns}
	var cache *layout_cache
	if self.wrap {
		// so that the checkpoints in the long line are recorded for the view
		cache = self.cache()
	}
	w, err := new_window(self.src, self.generation, self.checkpoint_for(line, 0), l, self.history_rows(), cache)
	if err != nil || !w.parse_to_line(line) {
		return 0, 0, 0, false
	}
	// the rows of the line are added to its text as they are laid out, as
	// a long line can have more rows than the history of the window, which
	// are added once the cursor is below them, as the row of the cursor can
	// still change
	var lt line_text
	start := w.line_start(line)
	// the number of columns the rows of the line before each row take up
	columns_before := []int{0}
	next_row := start
	for {
		more := w.parse_more()
		limit := w.num_rows()
		if line < w.last_line() {
			limit = w.line_start(line + 1)
		}
		if more {
			limit = min(limit, w.h.cursor_row())
		}
		for next_row = max(next_row, w.first_row()); next_row < limit; next_row++ {
			l := w.row_line(next_row)
			lt.append_row(l, next_row)
			for len(columns_before) <= next_row-start+1 {
				columns_before = append(columns_before, columns_before[len(columns_before)-1])
			}
			columns_before[next_row-start+1] = columns_before[next_row-start] + int(l.Length())
		}
		if len(lt.text) > offset {
			r, x, _ := lt.position_of(offset)
			return r - start, int(x), columns_before[r-start] + int(x), true
		}
		if !more || line < w.last_line() && next_row >= w.line_start(line+1) {
			return 0, 0, 0, false
		}
	}
}

// Make the match the current one, highlighted differently from the others,
// and scroll to show it, its row at the top, if it is still in the input,
// and, when lines are not wrapped, sideways to show its start, if needed
func (self *View) ShowMatch(m Match) error {
	self.current, self.has_current = m, true
	row, x, column, ok := self.position_in_line(m.Line, m.Start)
	if !ok {
		self.current_at = match_position{}
		return nil
	}
	self.line = m.Line
	if self.wrap {
		self.set_skip(row)
		self.current_at = match_position{wrap: true, columns: self.columns, row: row, column: x}
	} else {
		self.col = 0
		if column < self.x || column >= self.x+int(self.columns) {
			self.x = max(0, column-int(self.columns)/4)
		}
		self.current_at = match_position{column: column}
	}
	return self.clamp()
}

// Scroll to show the line, counting from 0, at the top, or the last line if
// there are fewer
func (self *View) ScrollToLine(line int) error {
	_, _, num_lines := self.src.State()
	self.line, self.col = max(0, min(line, num_lines-1)), 0
	return self.clamp()
}

// The number of lines of the input so far
func (self *View) NumLines() int {
	_, _, num_lines := self.src.State()
	return num_lines
}
