// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
	"strings"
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
	return self.rect_as_ansi(min_y, y_limit, 0, self.columns, false, false, nil)
}

// The cells in the columns x_start up to but not including x_limit of the rows
// min_y up to but not including y_limit, as for RowsAsANSI(), for writing
// them anywhere on the screen of a terminal, for example, to show the rows
// scrolled sideways. As for rows, chars cut by the sides of the rectangle are
// written as the parts of them that are in it, and tabs are written as
// spaces, as the tab stops of the terminal are not those of the rows.
func (self *Screen) RectAsANSI(min_y, y_limit int, x_start, x_limit uint) []string {
	return self.rect_as_ansi(min_y, y_limit, x_start, x_limit, true, false, nil)
}

// The cells in the columns of the rows, as for RectAsANSI(), except that each
// row is written as if it were the only one in the range, so that the parts
// of the multiline chars in it are written with it, and the rows can be
// written in any order, or only some of them. The blank cells after the last
// char of a row are written as spaces with no formatting, so that writing it
// replaces all of the cells in the columns, without erasing them first, which
// erases all of the multiline chars in them, including their parts in the
// rows above and below. Rows outside of the screen and its scrollback are all
// spaces.
func (self *Screen) PaddedRowsAsANSI(min_y, y_limit int, x_start, x_limit uint) []string {
	return self.PaddedRowsAsANSIRestyled(min_y, y_limit, x_start, x_limit, nil)
}

// As PaddedRowsAsANSI(), with the style of the cells written changed by
// restyle, if not nil, which is called with the row and column of each cell
// and its style, for example, to highlight some of them
func (self *Screen) PaddedRowsAsANSIRestyled(min_y, y_limit int, x_start, x_limit uint, restyle func(y int, x uint, style *CellStyle)) []string {
	x_limit = min(x_limit, self.columns)
	if min_y >= y_limit {
		return nil
	}
	ans := make([]string, 0, y_limit-min_y)
	blank := strings.Repeat(" ", int(x_limit-min(x_start, x_limit)))
	for y := min_y; y < min(y_limit, -int(self.historybuf.Count())); y++ {
		ans = append(ans, blank)
	}
	ans = append(ans, self.rect_as_ansi(min_y, y_limit, x_start, x_limit, true, true, restyle)...)
	for len(ans) < cap(ans) {
		ans = append(ans, blank)
	}
	return ans
}

func (self *Screen) rect_as_ansi(min_y, y_limit int, x_start, x_limit uint, expand_tabs, pad bool, restyle func(y int, x uint, style *CellStyle)) []string {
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
		// padded rows are written as if each were the only one in the range
		if other := y + dy; min_y <= other && other < y_limit && !pad {
			return self.scrollback_row_cells(other), true
		}
		return nil, true
	}}
	if restyle != nil {
		s.Restyle = func(x uint, style *CellStyle) { restyle(y, x, style) }
	}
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
		if pad {
			for range x_limit - s.written_limit {
				s.Output = append(s.Output, ' ')
			}
		}
		ans = append(ans, string(s.Output))
	}
	return ans
}
