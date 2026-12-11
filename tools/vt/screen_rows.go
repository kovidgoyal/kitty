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
	min_y = max(min_y, -int(self.historybuf.Count()))
	y_limit = min(y_limit, int(self.lines))
	if min_y >= y_limit {
		return nil
	}
	ans := make([]string, 0, y_limit-min_y)
	var y int
	s := ANSIState{Hyperlinks: self.Hyperlinks, NeighbourRow: func(dy int) ([]Cell, bool) {
		if other := y + dy; min_y <= other && other < y_limit {
			return self.scrollback_row_cells(other), true
		}
		return nil, true
	}}
	for y = min_y; y < y_limit; y++ {
		line := self.range_line(y)
		s.Output, s.prev_style, s.active_hyperlink_id, s.previous_line_continued = s.Output[:0], CellStyle{}, 0, false
		s.skipped_to_end_of_continued_line = false
		s.WriteLine(line, 0, uint(len(line.Cells)), 0, true)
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
