// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/vt"
)

var _ = fmt.Print

// A hyperlink in a row shown, in the columns first to last, inclusive, of the window of the terminal
type row_link struct {
	first, last uint
	url         string
	// The text of the link in the row, as shown
	text string
	// The id of the hyperlink in the screen of the window, the cells of the
	// same hyperlink, as kitty identifies them, by its id and URL, have it
	id uint16
}

// What is in a row shown, see Frame
type RowInfo struct {
	// The line the row is in and the row of the line, which is 0 when lines
	// are not wrapped, as the rows of scaled text below the first row of a
	// line have no text of their own
	Line, Row int
	// The column of the line the first column shown is, when lines are not wrapped
	X int
	// The last column of the row that has text, -1 if none, a column of the
	// line when lines are not wrapped
	MaxX int
	// The hyperlinks in the row
	links []row_link
}

// The rows shown, from top up to but not including bottom, of the window
func (self *View) row_info(w *window, top, bottom int) (ans []RowInfo) {
	bottom = min(bottom, w.num_rows())
	s := w.h.screen
	screen_rows := int(s.HistoryBuf().NumPushed()) + w.h.row_offset + int(s.Lines())
	x_shown := uint(0)
	if !self.wrap {
		x_shown = uint(self.x - w.layout.origin)
	}
	for row := top; row < bottom; row++ {
		line, skip := w.line_of_row(row)
		info := RowInfo{Line: line, Row: skip, MaxX: -1}
		if !self.wrap {
			info.Row, info.X = 0, self.x
		}
		if row >= w.first_row() && row < screen_rows {
			l := w.row_line(row)
			if n := l.Length(); n > 0 {
				info.MaxX = int(n) - 1
				if !self.wrap {
					info.MaxX += w.layout.origin
				}
			}
			var link *row_link
			var text []rune
			// add the text of a cell, the other cells of a multicell char have none
			append_cell_text := func(x uint) {
				if c := &l.Cells[x]; c.W2.Is_multicell() != 0 && (c.W2.X() != 0 || c.W2.Y() != 0) {
					return
				}
				start := len(text)
				if text = l.AppendTextAt(text, x); len(text) == start || text[start] == 0 || text[start] == '\t' {
					text = append(text[:start], ' ')
				}
			}
			end_link := func() {
				if link != nil {
					link.text = string(text)
				}
				link, text = nil, text[:0]
			}
			for x := x_shown; x < min(uint(len(l.Cells)), x_shown+self.columns); x++ {
				id := l.Cells[x].W1.Hyperlink_id()
				if id == 0 {
					end_link()
					continue
				}
				if link != nil && link.id == id {
					link.last = x - x_shown
					append_cell_text(x)
					continue
				}
				end_link()
				info.links = append(info.links, row_link{first: x - x_shown, last: x - x_shown, url: s.Hyperlinks.Get(id, true), id: id})
				link = &info.links[len(info.links)-1]
				append_cell_text(x)
			}
			end_link()
		}
		ans = append(ans, info)
	}
	return
}

// A row of the input as laid out by walk_rows()
type text_row struct {
	// The line, and the row of it, see RowInfo
	line, row int
	// The column of the line the first cell of the row is, when lines are not wrapped
	base  int
	cells vt.Line
}

// The text of the row, with the columns of its chars counted from the start
// of the line when lines are not wrapped
func (self *text_row) text(ans *line_text) {
	ans.reset()
	ans.append_row(self.cells, self.row)
	for i := range ans.chars {
		ans.chars[i].x += uint(self.base)
	}
}

// Call fn with the rows of the lines from first_line on, as they are laid
// out for the view, until it returns false or the input ends. A line can
// have more rows than a window keeps, so they are got as they are laid out,
// once the cursor is below them. When lines are not wrapped, they are laid
// out wrapped at a width that is a multiple of the width of tabs, so that the
// columns of their chars are those of the rows wrapped before them, see
// text_row.base.
func (self *View) walk_rows(first_line int, fn func(r *text_row) bool) {
	l, cache := layout{wrap: true, columns: self.columns}, self.cache()
	if !self.wrap {
		l.columns, cache = search_columns, nil
	}
	w, err := new_window(self.src, self.generation, self.checkpoint_for(first_line, 0), l, self.history_rows(), cache)
	if err != nil || !w.parse_to_line(first_line) {
		return
	}
	line, next_row := first_line, 0
	r := text_row{line: line}
	for {
		more := w.parse_more()
		complete := w.num_rows()
		if more {
			// the row of the cursor can still change
			complete = w.h.cursor_row()
		}
		for line <= w.last_line() {
			start := w.line_start(line)
			limit, ended := complete, !more
			if line < w.last_line() {
				limit = min(limit, w.line_start(line+1))
				ended = limit == w.line_start(line+1)
			}
			for next_row = max(next_row, start, w.first_row()); next_row < limit; next_row++ {
				r.line, r.cells, r.row = line, w.row_line(next_row), next_row-start
				if !self.wrap {
					r.row = 0
				}
				if !fn(&r) {
					return
				}
				if !self.wrap && r.cells.LastCharHasWrappedFlag() {
					r.base += int(r.cells.Length())
				}
			}
			if !ended {
				break
			}
			line++
			r.base = 0
		}
		if !more {
			return
		}
	}
}
