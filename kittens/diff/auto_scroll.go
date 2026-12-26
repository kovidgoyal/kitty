// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package diff

import (
	"fmt"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/scrolling"
)

var _ = fmt.Print

// Continuous scrolling of the diff, for reading it without pressing keys

func (self *Handler) init_auto_scroll() {
	self.auto_scroller = scrolling.NewAutoScroller(
		self.lp, conf.Auto_scroll_speed, func() int { return self.screen_size.cell_height }, self.auto_scroll_tick)
	self.auto_scroller.Held = func() bool {
		return self.inputting_command || self.mouse_selection.IsActive() || self.diff_map == nil || self.logical_lines == nil
	}
}

// The argument of the auto_scroll action is: down|up
func (self *Handler) start_auto_scroll(direction string) (err error) {
	if self.logical_lines == nil {
		self.lp.Beep()
		return
	}
	switch direction {
	case "down":
		err = self.auto_scroller.Press(1)
	case "up":
		err = self.auto_scroller.Press(-1)
	default:
		return fmt.Errorf("Unknown direction to auto_scroll in: %#v", direction)
	}
	self.draw_status_line()
	return
}

func (self *Handler) stop_auto_scroll() {
	if self.auto_scroller.Active() {
		self.auto_scroller.Stop()
		self.draw_status_line()
	}
}

// Handle the keys that only have a meaning while scrolling continuously
func (self *Handler) on_auto_scroll_key(ev *loop.KeyEvent) bool {
	if !self.auto_scroller.Active() {
		return false
	}
	switch {
	case ev.MatchesPressOrRepeat("esc"):
		self.stop_auto_scroll()
	case ev.MatchesPressOrRepeat("space"):
		if ev.Type == loop.PRESS {
			if err := self.auto_scroller.TogglePause(); err != nil {
				self.statusline_message = err.Error()
			}
			self.draw_status_line()
		}
	default:
		return false
	}
	ev.Handled = true
	return true
}

func (self *Handler) auto_scroll_tick(pixels int) error {
	self.lp.StartAtomicUpdate()
	defer self.lp.EndAtomicUpdate()
	first_line := self.scroller.FirstLine()
	scrolled := self.scroller.ScrollPixels(self.lp, pixels)
	end := 0
	if pixels > 0 {
		end = self.scroller.MaxPosition()
	}
	if !scrolled || self.scroller.Position() == end {
		self.auto_scroller.Stop()
	} else if self.scroller.FirstLine() == first_line {
		// the sticky header and the status line are unchanged
		return nil
	}
	self.draw_sticky_header()
	self.draw_status_line()
	return nil
}
