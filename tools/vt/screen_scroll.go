// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package vt

import (
	"fmt"
)

var _ = fmt.Print

// The amounts for HistoryScroll(), other values are a number of lines
const (
	SCROLL_LINE = -1 - iota
	SCROLL_PAGE
	SCROLL_FULL
)

// The number of lines the viewport is scrolled back into the history
func (self *Screen) ScrolledBy() uint { return self.scrolled_by }

// Scroll the viewport into the history, or back towards the screen. Returns
// true if the viewport moved.
func (self *Screen) HistoryScroll(amt int, upwards bool) bool {
	var n uint
	switch amt {
	case SCROLL_LINE:
		n = 1
	case SCROLL_PAGE:
		n = self.lines - 1
	case SCROLL_FULL:
		n = self.historybuf.Count()
	default:
		n = uint(max(0, amt))
	}
	var new_scroll uint
	if upwards {
		new_scroll = min(self.scrolled_by+n, self.historybuf.Count())
	} else {
		new_scroll = self.scrolled_by - min(n, self.scrolled_by)
	}
	if new_scroll == self.scrolled_by {
		return false
	}
	self.scrolled_by = new_scroll
	return true
}

// Scroll the viewport to be scrolled_by lines into the history, clamped to the history
func (self *Screen) ScrollToAbsolute(scrolled_by uint) {
	if !self.IsMainLineBuf() {
		return
	}
	self.scrolled_by = min(scrolled_by, self.historybuf.Count())
}

// The line shown at row y of the viewport, which differs from the line y of
// the screen when the viewport is scrolled into the history
func (self *Screen) VisualLine(y uint) Line {
	if self.scrolled_by > 0 {
		if y < self.scrolled_by {
			return self.historybuf.Line(self.scrolled_by - 1 - y)
		}
		y -= self.scrolled_by
	}
	return self.linebuf.Line(y)
}

func (self *Screen) visual_line_is_continued(y uint) bool {
	if self.scrolled_by > 0 {
		if y < self.scrolled_by {
			return self.historybuf.IsLineContinued(self.scrolled_by - 1 - y)
		}
		y -= self.scrolled_by
	}
	return self.linebuf.IsContinued(y)
}
