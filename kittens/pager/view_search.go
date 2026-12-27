// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strings"

	"github.com/kovidgoyal/kitty/tools/utils"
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

// Show the text that is selected, the columns start to end, inclusive, of
// the row of the line that bounds returns, given the last column of the row
// that has text, -1 for none, with the style of their cells changed by
// style. The columns and rows are those of RowInfo. nil for no selection.
func (self *View) SetSelection(bounds func(line, row, max_x int) (start, end int), style func(*vt.CellStyle)) {
	self.selection_bounds, self.selection_style = bounds, style
}

// Change the style of the cells of the hyperlink shown at the cell x, y, in
// the columns and rows of RowInfo, with style, along with those of the same
// hyperlink in the other rows shown. nil for no hyperlink to change.
func (self *View) SetHover(x, y int, style func(*vt.CellStyle)) {
	self.hover_x, self.hover_y, self.hover_style = x, y, style
}

// Change the style of all the cells of the text with style, nil for none,
// as for the colors of man pages, see pager_colors.man_text_style()
func (self *View) SetTextStyle(style func(*vt.CellStyle)) { self.text_style = style }

// The cells of the rows shown, by the row of the window, in its columns, of
// the hyperlink at the cell the mouse is over, see SetHover()
func (self *View) hover_marks(w *window, top int, info []RowInfo) (ans map[int][]row_link) {
	if self.hover_style == nil || self.hover_y < 0 || self.hover_y >= len(info) {
		return nil
	}
	var id uint16
	for _, l := range info[self.hover_y].links {
		if int(l.first) <= self.hover_x && self.hover_x <= int(l.last) {
			id = l.id
			break
		}
	}
	if id == 0 {
		return nil
	}
	// the columns of the links are those of the view
	x_shown := uint(0)
	if !self.wrap {
		x_shown = uint(self.x - w.layout.origin)
	}
	ans = map[int][]row_link{}
	for i, ri := range info {
		for _, l := range ri.links {
			if l.id == id {
				l.first, l.last = l.first+x_shown, l.last+x_shown
				ans[top+i] = append(ans[top+i], l)
			}
		}
	}
	return
}

// The function changing the style of the cells of the text, see
// SetTextStyle(), of the selection, of the hyperlink the mouse is over and of
// the matches of the search in the rows top up to but not including bottom of
// the window, whose info is that, nil if there are none. The matches found
// by the search are offsets in the text of a line, see line_text, so they are
// used for the lines the window has from their start. For the other lines,
// the long lines that start above the rows the window has, or that start
// before its band, only some of the text is known, so the matches are found
// again in that text, see is_current_at(). Blank lines have no cells for the
// function to change, so the rows of those that match are returned, see
// mark_blank_rows().
func (self *View) restyle(w *window, top, bottom int, info []RowInfo) (func(row int, x uint, style *vt.CellStyle), map[int]bool) {
	marks, blank := self.match_marks(w, top, bottom)
	// the columns of the window selected in each row
	type bounds struct{ start, end int }
	var selected map[int]bounds
	if self.selection_bounds != nil {
		origin := 0
		if !self.wrap {
			origin = w.layout.origin
		}
		for i, ri := range info {
			if start, end := self.selection_bounds(ri.Line, ri.Row, ri.MaxX); start > -1 && end >= start {
				if selected == nil {
					selected = map[int]bounds{}
				}
				selected[top+i] = bounds{start - origin, end - origin}
			}
		}
	}
	hovered := self.hover_marks(w, top, info)
	text_style := self.text_style
	if len(marks) == 0 && len(selected) == 0 && len(hovered) == 0 {
		if text_style == nil {
			return nil, blank
		}
		return func(_ int, _ uint, style *vt.CellStyle) { text_style(style) }, blank
	}
	colorize := func(row int, x uint, style *vt.CellStyle) {
		if text_style != nil {
			text_style(style)
		}
		if b, ok := selected[row]; ok && b.start <= int(x) && int(x) <= b.end {
			self.selection_style(style)
			return
		}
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
	return func(row int, x uint, style *vt.CellStyle) {
		colorize(row, x, style)
		// the underline of a hyperlink is shown with the colors of the
		// selection and of the matches, which it does not change
		for _, l := range hovered[row] {
			if l.first <= x && x <= l.last {
				self.hover_style(style)
				return
			}
		}
	}, blank
}

// Highlight the first cell of the rows of blank lines that match, which are
// those in blank, true for the current match, of the rows of the window from
// top, as they are written from the column x_start up to x_limit
func (self *View) mark_blank_rows(rows []string, blank map[int]bool, top int, x_start, x_limit uint) {
	if x_start > 0 || x_limit == 0 {
		return
	}
	for row, current := range blank {
		i := row - top
		if i < 0 || i >= len(rows) {
			continue
		}
		// a blank row is only padding, after any escape codes of its line
		before, found := strings.CutSuffix(rows[i], strings.Repeat(" ", int(x_limit)))
		if !found {
			continue
		}
		var st vt.CellStyle
		if self.text_style != nil {
			self.text_style(&st)
		}
		if current {
			self.current_style(&st)
		} else {
			self.match_style(&st)
		}
		rows[i] = before + st.SGR() + " \x1b[m" + strings.Repeat(" ", int(x_limit)-1)
	}
}

// The rows of the window from top up to but not including bottom, the columns
// x_start up to x_limit, styled as restyle() says
func (self *View) styled_rows(w *window, top, bottom int, info []RowInfo, x_start, x_limit uint) []string {
	x_limit = min(x_limit, w.layout.columns)
	restyle, blank := self.restyle(w, top, bottom, info)
	rows := w.rect_restyled(top, bottom, x_start, x_limit, restyle)
	self.mark_blank_rows(rows, blank, max(0, top), x_start, x_limit)
	return rows
}

// The cells of the matches of the search in the rows of the window, and the
// rows of the blank lines that match, true for the current match, see restyle()
func (self *View) match_marks(w *window, top, bottom int) (map[int][]match_mark, map[int]bool) {
	s := self.search
	if s == nil || bottom <= top {
		return nil, nil
	}
	marks, blank := map[int][]match_mark{}, map[int]bool{}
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
			found = find_in_line(s.re, line, lt.text, found[:0], -1)
			matches = found
		}
		for _, m := range matches {
			current := self.has_current && (known && self.current == m || !known && self.is_current_at(w, line, &lt, m))
			// an empty match that is not of an inverted search is of a
			// blank line, if all of its text is known
			if !s.Invert && m.End == 0 && from_start && (known || limit <= bottom) && top <= first && first < min(limit, bottom) {
				blank[first] = current
			}
			for _, sp := range lt.spans(m.Start, m.End) {
				if top <= sp.row && sp.row < bottom {
					marks[sp.row] = append(marks[sp.row], match_mark{sp.first, sp.last, current})
				}
			}
		}
	}
	return marks, blank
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
	if m.End == 0 {
		// a blank line, whose only match it is
		return true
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
// the line it is in and its column, see text_row. ok is false if the line is
// not in the input, or has less text.
func (self *View) position_in_line(line, offset int) (row, column int, ok bool) {
	var lt line_text
	before, first_row := 0, -1
	self.walk_rows(line, func(r *text_row) bool {
		if r.line != line {
			return false
		}
		r.text(&lt)
		if first_row < 0 {
			first_row = r.row
		}
		if before+len(lt.text) > offset {
			var x uint
			row, x, ok = lt.position_of(offset - before)
			column = int(x)
			return false
		}
		before += len(lt.text)
		return true
	})
	if !ok && offset == 0 && before == 0 && first_row > -1 {
		// a blank line, which has no chars, is shown at its start
		row, column, ok = first_row, 0, true
	}
	return
}

// Make the match the current one, highlighted differently from the others,
// and scroll to show it, its row at the jump target, see jump_target, if it
// is still in the input, and, when lines are not wrapped, sideways to show
// its start, if needed
func (self *View) ShowMatch(m Match) error {
	self.current, self.has_current = m, true
	row, column, ok := self.position_in_line(m.Line, m.Start)
	if !ok {
		self.current_at = match_position{}
		return nil
	}
	self.line = m.Line
	if self.wrap {
		self.set_skip(row)
		self.current_at = match_position{wrap: true, columns: self.columns, row: row, column: column}
	} else {
		self.col = 0
		if column < self.x || column >= self.x+int(self.columns) {
			self.x = max(0, column-int(self.columns)/4)
		}
		self.current_at = match_position{column: column}
	}
	return self.show_at_target()
}

// The first cell of the match that was gone to, see ShowMatch(), ok is false
// if there is none, or its cell is not known in the layout of the view
func (self *View) CurrentMatchStart() (pos TextPos, ok bool) {
	ca := self.current_at
	switch {
	case !self.has_current || ca.wrap != self.wrap || ca.wrap && ca.columns != self.columns:
		return pos, false
	case ca.wrap:
		return TextPos{self.current.Line, ca.row, ca.column}, true
	}
	return TextPos{self.current.Line, 0, ca.column}, true
}

// Whether the match that was gone to is still shown, in the rows top up to
// but not including bottom of the window, see ShowMatch()
func (self *View) current_shown(w *window, top, bottom int) bool {
	first_line, _ := w.line_of_row(top)
	last_line, _ := w.line_of_row(bottom - 1)
	line := self.current.Line
	if !self.has_current || line < first_line || line > last_line {
		return false
	}
	p := self.current_at
	switch {
	case p.wrap != self.wrap || self.wrap && p.columns != self.columns:
		// where it was shown is not known in this layout, so the line being shown will do
		return true
	case self.wrap:
		row := w.line_start(line) + p.row
		return top <= row && row < bottom
	default:
		return self.x <= p.column && p.column < self.x+int(self.columns)
	}
}

// Where to look for the next match from, as less and vim do: the match that
// was gone to, if it is still shown, otherwise the top of the rows shown,
// going forward, or their bottom, going backward, so that what is found
// after scrolling is near what is shown. A search that is repeated, with a
// jump target below the top row, see jump_target, looks after the line at the
// target, going forward, or before it, going backward, as in less. A match
// with Start -1 is before the matches in its line, see Search.next().
func (self *View) SearchFrom(forward, repeated bool) (Match, error) {
	w, top, err := self.parse_shown()
	if err != nil {
		return Match{}, err
	}
	bottom := min(top+int(self.height), w.num_rows())
	if bottom <= top {
		return Match{Line: self.line, Start: -1}, nil
	}
	if self.current_shown(w, top, bottom) {
		return self.current, nil
	}
	if target := self.jump_target.row(int(self.height)); repeated && target > 0 {
		line, _ := w.line_of_row(min(top+target, bottom-1))
		return Match{Line: line + utils.IfElse(forward, 1, 0), Start: -1}, nil
	}
	if forward {
		line, _ := w.line_of_row(top)
		return Match{Line: line, Start: -1}, nil
	}
	line, _ := w.line_of_row(bottom - 1)
	return Match{Line: line + 1, Start: -1}, nil
}

// Scroll to show the line, counting from 0, at the top, or the last line if
// there are fewer
func (self *View) ScrollToLine(line int) error { return self.ScrollToRow(line, 0) }

// Show the row of the line first, both counting from zero, when lines are wrapped
func (self *View) ScrollToRow(line, row int) error {
	if err := self.move_to_row(line, row); err != nil {
		return err
	}
	return self.clamp()
}

// As ScrollToRow(), without keeping the last page full, see clamp()
func (self *View) move_to_row(line, row int) error {
	_, _, num_lines := self.src.State()
	self.line, self.col = max(0, min(line, num_lines-1)), 0
	if self.wrap && row > 0 {
		self.set_skip(row)
		if err := self.relayout(); err != nil {
			return err
		}
	}
	return nil
}

// The number of lines of the input so far
func (self *View) NumLines() int {
	_, _, num_lines := self.src.State()
	return num_lines
}
