// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var _ = fmt.Print

// A cell of the input as it is laid out, see RowInfo
type TextPos struct{ Line, Row, X int }

func (self TextPos) before(other TextPos) bool {
	return self.Line < other.Line || self.Line == other.Line && (self.Row < other.Row || self.Row == other.Row && self.X < other.X)
}

// The most rows that are copied at once
const max_selection_rows = 1 << 18

// What kind of text a char is, a run of chars of the same kind is a word
func char_class(text []byte) int {
	r, _ := utf8.DecodeRune(text)
	switch {
	case unicode.IsSpace(r):
		return 0
	case unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("@-./_~?&=%+#", r):
		return 1
	}
	return 2
}

// The text of the char i
func (self *line_text) char_text(i int) []byte {
	end := len(self.text)
	if i+1 < len(self.chars) {
		end = self.chars[i+1].offset
	}
	return self.text[self.chars[i].offset:end]
}

// The index of the char drawn in the cell, -1 if there is none
func (self *line_text) char_at(row int, x uint) int {
	i := sort.Search(len(self.chars), func(i int) bool {
		c := self.chars[i]
		return c.row > row || c.row == row && c.x+c.width > x
	})
	if i < len(self.chars) && self.chars[i].row == row && self.chars[i].x <= x {
		return i
	}
	return -1
}

// The text of the line of the row shown at y, as far as the window has it,
// the row of the window and the column of the window that x shown is
func (self *View) line_text_at(y, x int) (w *window, lt line_text, line, row int, wx uint, ok bool) {
	w, top, err := self.parse_shown()
	if err != nil || y < 0 || top+y >= w.num_rows() {
		return
	}
	row = top + y
	line, _ = w.line_of_row(row)
	w.line_text(line, &lt)
	wx = uint(max(0, x))
	if !self.wrap {
		wx += uint(self.x - w.layout.origin)
	}
	return w, lt, line, row, wx, true
}

// The position of the cell of the window, see TextPos
func (self *View) text_pos(w *window, line, row int, x uint) TextPos {
	if !self.wrap {
		return TextPos{line, 0, int(x) + w.layout.origin}
	}
	return TextPos{line, row - w.line_start(line), int(x)}
}

// The first and last cells of the word in the cell shown at x, y, which
// can be in different rows of its line, as far as they are shown, ok is
// false if no char is in the cell
func (self *View) WordAt(x, y int) (first, last TextPos, ok bool) {
	w, lt, line, row, wx, ok := self.line_text_at(y, x)
	if !ok {
		return
	}
	i := lt.char_at(row, wx)
	if i < 0 {
		return first, last, false
	}
	class := char_class(lt.char_text(i))
	a, b := i, i
	for a > 0 && char_class(lt.char_text(a-1)) == class {
		a--
	}
	for b+1 < len(lt.chars) && char_class(lt.char_text(b+1)) == class {
		b++
	}
	ca, cb := lt.chars[a], lt.chars[b]
	return self.text_pos(w, line, ca.row, ca.x), self.text_pos(w, line, cb.row, cb.x+cb.width-1), true
}

// The first and last cells of the line shown at y, ok is false if no line is shown there
func (self *View) LineAt(y int) (first, last TextPos, ok bool) {
	_, _, line, _, _, ok := self.line_text_at(y, 0)
	if !ok {
		return
	}
	first, last, err := self.LineBounds(line)
	return first, last, err == nil
}

// The first and last cells of the line
func (self *View) LineBounds(line int) (first, last TextPos, err error) {
	last_row := 0
	if self.wrap {
		n, _, err := self.rows_of_line(line)
		if err != nil {
			return first, last, err
		}
		last_row = max(0, n-1)
	}
	return TextPos{line, 0, 0}, TextPos{line, last_row, math.MaxInt32}, nil
}

// The text of the cells from the row of a to the row of b that are selected:
// those from start to end, inclusive, that bounds returns for each row,
// given the last column that has text, -1 if none. A char is selected if any
// of its cells are. Lines are separated by newlines. Empty if there are more
// rows than max_selection_rows.
func (self *View) SelectedText(a, b TextPos, bounds func(line, row, max_x int) (start, end int)) string {
	if b.before(a) {
		a, b = b, a
	}
	var sb strings.Builder
	var lt line_text
	num_rows, last_line := 0, -1
	self.walk_rows(a.Line, func(r *text_row) bool {
		if r.line > b.Line || r.line == b.Line && r.row > b.Row {
			return false
		}
		if r.line == a.Line && r.row < a.Row {
			return true
		}
		if num_rows++; num_rows > max_selection_rows {
			sb.Reset()
			return false
		}
		if last_line > -1 && r.line != last_line {
			sb.WriteByte('\n')
		}
		last_line = r.line
		r.text(&lt)
		max_x := -1
		if n := len(lt.chars); n > 0 {
			max_x = int(lt.chars[n-1].x + lt.chars[n-1].width - 1)
		}
		start, end := bounds(r.line, r.row, max_x)
		if start < 0 {
			return true
		}
		for i, c := range lt.chars {
			if int(c.x) <= end && int(c.x+c.width) > start {
				sb.Write(lt.char_text(i))
			}
		}
		return true
	})
	return sb.String()
}
