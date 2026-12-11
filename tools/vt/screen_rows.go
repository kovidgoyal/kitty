// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The number of lines in the scrollback, which are the rows above the screen
func (self *Screen) ScrollbackCount() uint { return self.historybuf.Count() }

// The rows min_y up to but not including y_limit as text with ANSI escape codes
// for their formatting and hyperlinks, to be written to a terminal, one string
// for each row. Rows are numbered as in the history buffer, negative for the
// scrollback, -1 being the row above the screen. Each is independent of the
// others, starting with no formatting and ending with it reset, except that
// multiline chars are written with the row they start in, so that the rows
// are written together, one below the other. The rows outside the range are
// not written, so the part of a multiline char in the range is written as
// such, in the first row of the range that it is in.
func (self *Screen) RowsAsANSI(min_y, y_limit int) []string {
	return self.rect_as_ansi(min_y, y_limit, 0, self.columns, false)
}

// The cells in the columns x_start up to but not including x_limit of the rows
// min_y up to but not including y_limit, as for RowsAsANSI(), for writing
// them anywhere on the screen of a terminal, for example, to show the rows
// scrolled sideways. As for rows, chars cut by the sides of the rectangle are
// written as the parts of them that are in it, and tabs are written as
// spaces, as the tab stops of the terminal are not those of the rows.
func (self *Screen) RectAsANSI(min_y, y_limit int, x_start, x_limit uint) []string {
	return self.rect_as_ansi(min_y, y_limit, x_start, x_limit, true)
}

func (self *Screen) rect_as_ansi(min_y, y_limit int, x_start, x_limit uint, expand_tabs bool) []string {
	min_y = max(min_y, -int(self.historybuf.Count()))
	y_limit = min(y_limit, int(self.lines))
	x_limit = min(x_limit, self.columns)
	if min_y >= y_limit {
		return nil
	}
	ans := make([]string, 0, y_limit-min_y)
	if x_start >= x_limit {
		for range y_limit - min_y {
			ans = append(ans, "")
		}
		return ans
	}
	var y int
	s := ANSIState{Hyperlinks: self.Hyperlinks, ClipMulticellChars: true, ExpandTabs: expand_tabs, NeighbourRow: func(dy int) ([]Cell, bool) {
		if other := y + dy; min_y <= other && other < y_limit {
			return self.scrollback_row_cells(other), true
		}
		return nil, true
	}}
	for y = min_y; y < y_limit; y++ {
		line := self.range_line(y)
		s.Output, s.prev_style, s.active_hyperlink_id, s.previous_line_continued = s.Output[:0], CellStyle{}, 0, false
		s.skipped_to_end_of_continued_line = false
		s.WriteLine(line, x_start, x_limit, 0, true)
		if s.active_hyperlink_id != 0 {
			s.write_hyperlink(0)
		}
		if s.prev_style != (CellStyle{}) {
			s.write_sgr("")
		}
		ans = append(ans, string(s.Output))
	}
	return ans
}
