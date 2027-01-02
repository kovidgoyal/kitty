// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// The numbers of the lines, as with less -N, are shown in a gutter at the
// left of the rows, which the view is not given, see app.gutter. Columns of
// the window are those of the view after the gutter.

// The number of columns of the numbers of lines, at least as many as less
// has, more for more lines, without the space after them
func line_number_width(num_lines int) int { return max(7, len(strconv.Itoa(num_lines))) }

// The number of columns of the window that the view shows
func (self *app) text_columns() uint { return uint(max(1, int(self.columns)-self.gutter)) }

// Show the numbers of lines, or not
func (self *app) set_line_numbers(show bool) error {
	if show == self.line_numbers {
		return nil
	}
	self.line_numbers = show
	return self.layout_gutter()
}

// The number of columns of the gutter for the numbers of the lines, 0 if
// they are not shown, as for a picture, which has no lines
func (self *app) gutter_needed() int {
	if !self.line_numbers || self.view.picture != nil {
		return 0
	}
	n := self.view.NumLines()
	if self.filter != nil {
		// the numbers are those of the lines of the text filtered
		_, _, n = self.filter.base.src.State()
	}
	return line_number_width(n) + 1
}

// Lay out the view at the width the gutter leaves, after it changed
func (self *app) layout_gutter() error {
	self.gutter = self.gutter_needed()
	if self.view.Wrap() && self.text_columns() != self.view.columns {
		// lines are wrapped at the new width
		self.rows_changed_selection()
	}
	self.hints = nil
	self.redraw_all()
	return self.view.SetSize(self.text_columns(), self.view.height)
}

// Render the view, with the numbers of the lines in the gutter at the left of
// its rows, if they are shown
func (self *app) render() (Frame, error) {
	frame, err := self.view.Render()
	if err != nil || self.gutter == 0 {
		return frame, err
	}
	blank := strings.Repeat(" ", self.gutter)
	for y := range frame.Rows {
		g := blank
		// only the first row of a line has its number, the rows of scaled
		// text below it have Row 0 too, when lines are not wrapped
		if y < len(frame.Info) {
			ri := frame.Info[y]
			if ri.Row == 0 && (y == 0 || frame.Info[y-1].Line != ri.Line) {
				g = fmt.Sprintf("%*d ", self.gutter-1, self.line_number(ri.Line))
			}
		}
		frame.Rows[y] = g + frame.Rows[y]
	}
	for i := range frame.Images {
		frame.Images[i].x += self.gutter
	}
	return frame, nil
}

// The mouse event with its cell in the columns of the view, in the first one
// if it is in the gutter
func (self *app) in_view(ev *loop.MouseEvent) *loop.MouseEvent {
	if self.gutter == 0 {
		return ev
	}
	ans := *ev
	ans.Cell.X = max(0, ans.Cell.X-self.gutter)
	ans.Pixel.X = max(0, ans.Pixel.X-self.gutter*max(1, self.cell_width))
	return &ans
}
