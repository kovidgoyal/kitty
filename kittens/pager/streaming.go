// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
)

var _ = fmt.Print

// While the input of the document shown is still read, a spinner is shown
// next to its name in the status line, animated by a timer, so that it is
// seen that more can come, even when nothing comes for a while.

// Whether more of the input of the document shown can still come
func (self *app) streaming() bool {
	return !self.input_done.Load() && self.input_error.Load() == nil
}

// Draw the spinner again after its interval, if the input is still read
// then, unless a timer for it is already waiting
func (self *app) animate_spinner() error {
	if self.spinner_pending || !self.streaming() {
		return nil
	}
	if _, err := self.timers.AddTimer(self.spinner.Interval(), false, self.spinner_tick); err != nil {
		return err
	}
	self.spinner_pending = true
	return nil
}

// Draw the next frame of the spinner, only the status line is drawn, as the
// rows are drawn when the input changes. When the status line does not
// show it, the timer stops, it is started again by the next draw.
func (self *app) spinner_tick(loop.IdType) error {
	self.spinner_pending = false
	if self.help != nil || self.prompt != nil || self.key_reader != nil || !self.streaming() || self.painted == nil {
		return nil
	}
	self.term.start_update()
	defer self.term.end_update()
	self.term.draw(0, len(self.painted), self.status_line(self.frame.Status))
	if self.cursor_shown && self.visual != nil {
		// drawing moved the cursor of cursor mode
		self.term.show_cursor(self.gutter+self.visual.x, self.visual.y)
	}
	return self.animate_spinner()
}
