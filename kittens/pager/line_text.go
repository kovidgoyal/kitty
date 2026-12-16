// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// A char of the text of a line, and the cells it is drawn in
type text_char struct {
	// The offset of the first byte of the char in the text
	offset int
	// The row of the window the char is in
	row int
	// The first column of the char and the number of columns and rows it takes up
	x, width uint
	height   int
}

// The text of a line, or of some of its rows, joined, with where each char
// is drawn, so that what is found in the text can be shown in the cells.
// Blank cells between chars are spaces, the blank cells at the end of a row
// are not in the text, so that the text does not depend on the number of
// columns lines are wrapped at.
//
// The one exception is text that moves the cursor sideways, by escape codes
// such as CUF or by tabs, past the end of a row, as the cursor stops at the
// last column, which depends on the number of columns. Then the number of
// blank cells, and so of spaces, differs, and the offsets of the matches a
// search finds, laid out at search_columns, are a little off in the view,
// which is laid out at its width. Such text is rare, and only where the
// matches are highlighted is off, so it is not worth laying out the lines
// at the width of the view to search them, which would mean searching again
// each time it changes.
type line_text struct {
	text  []byte
	chars []text_char
	// Whether only the text is kept, without where its chars are drawn,
	// for long lines, which can have millions of chars
	text_only bool
	// The text of the cell being added, see append_row()
	cell []rune
}

func (self *line_text) reset() { self.text, self.chars = self.text[:0], self.chars[:0] }

// Add the text of the row of the window, whose cells are in l
func (self *line_text) append_row(l vt.Line, row int) {
	limit := l.Length()
	for x := uint(0); x < limit; x++ {
		c := &l.Cells[x]
		if c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0) {
			// the other cells of a multicell char, and its rows below the
			// first, have no text of their own
			continue
		}
		self.cell = l.AppendTextAt(self.cell[:0], x)
		chars := self.cell
		ch := text_char{offset: len(self.text), row: row, x: x, width: max(1, l.Width(x)), height: 1}
		if c.W2.Is_multicell() != 0 {
			// scaled text takes up the rows below too
			ch.height = max(1, int(c.W1.Scale()))
		}
		switch {
		case len(chars) == 0 || chars[0] == 0:
			self.text = append(self.text, ' ')
		case chars[0] == '\t':
			// the cells after a tab that are spaces are part of it, its
			// second codepoint is their number
			self.text = append(self.text, '\t')
			if len(chars) > 1 {
				for skip := uint(chars[1]); skip > 0 && x+1 < limit && l.Cells[x+1].IsChar(' '); skip-- {
					x++
					ch.width++
				}
			}
		default:
			for _, r := range chars {
				self.text = utf8.AppendRune(self.text, r)
			}
		}
		if !self.text_only {
			self.chars = append(self.chars, ch)
		}
	}
}

// The cells of a range of the text in a row, columns first to last inclusive
type cell_span struct {
	row         int
	first, last uint
}

// The cells the bytes of the text from start up to but not including end
// are drawn in, a span for each run of cells in a row
func (self *line_text) spans(start, end int) (ans []cell_span) {
	// the first char that ends after start
	i := sort.Search(len(self.chars), func(i int) bool {
		next := len(self.text)
		if i+1 < len(self.chars) {
			next = self.chars[i+1].offset
		}
		return next > start
	})
	for ; i < len(self.chars) && self.chars[i].offset < end; i++ {
		c := self.chars[i]
		last := c.x + c.width - 1
		for row := c.row; row < c.row+c.height; row++ {
			// the span this char continues, if any, in the last few
			// spans, as chars that are taller than a row add spans for
			// each of their rows
			j := len(ans) - 1
			for ; j >= max(0, len(ans)-8); j-- {
				if ans[j].row == row && ans[j].last+1 >= c.x && c.x >= ans[j].first {
					break
				}
			}
			if j >= max(0, len(ans)-8) {
				ans[j].last = max(ans[j].last, last)
			} else {
				ans = append(ans, cell_span{row, c.x, last})
			}
		}
	}
	return
}

// The row and column of the char at the offset of the text, or of the last
// char before it, ok is false if there is none
func (self *line_text) position_of(offset int) (row int, x uint, ok bool) {
	i := sort.Search(len(self.chars), func(i int) bool { return self.chars[i].offset > offset }) - 1
	if i < 0 {
		return 0, 0, false
	}
	return self.chars[i].row, self.chars[i].x, true
}

// The cells of the row of the window, which must be one it has, see first_row()
func (self *window) row_line(row int) vt.Line {
	s := self.h.screen
	y := row - int(s.HistoryBuf().NumPushed()) - self.h.row_offset
	if y < 0 {
		return s.HistoryBuf().Line(uint(-(y + 1)))
	}
	return s.Line(uint(y))
}

// The rows of the line that the window has, first up to but not including
// limit, and whether the first is the first row of the line, so that the
// text of the rows is that of the line from its start
func (self *window) rows_of(line int) (first, limit int, from_start bool) {
	if line < self.start.line || line > self.last_line() {
		return 0, 0, false
	}
	first = self.line_start(line)
	if line < self.last_line() {
		limit = self.line_start(line + 1)
	} else {
		limit = self.num_rows()
	}
	// multiline chars outside of the band can take up rows below the screen, which it does not have
	s := self.h.screen
	limit = min(limit, int(s.HistoryBuf().NumPushed())+self.h.row_offset+int(s.Lines()))
	from_start = first >= self.first_row() && (line > self.start.line || self.start.is_line_start())
	first = max(first, self.first_row())
	if self.h.band != nil && self.layout.origin > 0 {
		// the columns before the band are not laid out
		from_start = false
	}
	return first, max(first, limit), from_start
}

// The text of the rows of the line the window has, see rows_of(), added to ans
func (self *window) line_text(line int, ans *line_text) (from_start bool) {
	first, limit, from_start := self.rows_of(line)
	for row := first; row < limit; row++ {
		ans.append_row(self.row_line(row), row)
	}
	return from_start
}
