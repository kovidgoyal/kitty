// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"time"

	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/scrolling"
)

var _ = fmt.Print

// Continuous scrolling of the text, for reading it without pressing keys

// The timers of the app, which can be replaced after it is created
type app_timers struct{ a *app }

func (self app_timers) AddTimer(interval time.Duration, repeats bool, callback loop.TimerCallback) (loop.IdType, error) {
	return self.a.timers.AddTimer(interval, repeats, callback)
}

func (self app_timers) RemoveTimer(id loop.IdType) bool { return self.a.timers.RemoveTimer(id) }

func (self *app) init_auto_scroll() {
	self.auto_scroller = scrolling.NewAutoScroller(
		app_timers{self}, self.conf.Auto_scroll_speed, func() int { return self.cell_height }, self.auto_scroll_tick)
	self.auto_scroller.Held = func() bool {
		// while something else is shown or typed, or the mouse is selecting or dragging
		return self.help != nil || self.prompt != nil || self.hints != nil || self.key_reader != nil ||
			self.selection.IsActive() || self.scrollbar.dragging || self.start_line > -1 || self.rows_held()
	}
}

// The argument of the auto_scroll action is: down|up
func (self *app) start_auto_scroll(direction string) (err error) {
	var d int
	switch direction {
	case "down":
		d = 1
	case "up":
		d = -1
	default:
		return fmt.Errorf("Unknown direction to auto_scroll in: %#v", direction)
	}
	if self.visual != nil {
		self.message = "Continuous scrolling is not available in cursor mode"
	} else if err = self.auto_scroller.Press(d); err != nil {
		return err
	}
	return self.draw()
}

// Moving in the text, and typing something or reading the help, during which
// scrolling waits, do not stop continuous scrolling, other actions do
func (self *app) stop_auto_scroll_for(action string) {
	switch action {
	case "auto_scroll", "scroll_by", "scroll_to", "scroll_sideways",
		"start_search", "command_mode", "filter", "shell_command", "pipe", "save", "help":
	default:
		self.auto_scroller.Stop()
	}
}

// Handle the keys that only have a meaning while scrolling continuously
func (self *app) on_auto_scroll_key(ev *loop.KeyEvent) (handled bool, err error) {
	if !self.auto_scroller.Active() {
		return
	}
	switch {
	case ev.MatchesPressOrRepeat("esc"):
		self.auto_scroller.Stop()
	case ev.MatchesPressOrRepeat("space"):
		if ev.Type == loop.PRESS {
			err = self.auto_scroller.TogglePause()
		}
	default:
		return
	}
	ev.Handled = true
	if err == nil {
		err = self.draw()
	}
	return true, err
}

// Whether there is nothing more to scroll to in the direction
func (self *app) at_scroll_limit(direction int) bool {
	sm := &self.smooth
	if sm.defined && !sm.horizontal && sm.offset != 0 {
		return false
	}
	if direction > 0 {
		return self.frame.AtEnd
	}
	return self.view.line == 0 && self.view.col == 0
}

func (self *app) auto_scroll_tick(pixels int) error {
	direction := self.auto_scroller.Direction()
	if self.at_scroll_limit(direction) {
		// at the end of input that is still read, wait for more of it, and
		// if it changed, for it to be drawn, which tells where the end is
		if direction < 0 || self.input_done.Load() && !self.input_changed.Load() {
			self.auto_scroller.Stop()
			return self.draw()
		}
		return nil
	}
	if err := self.apply_input_changes(); err != nil {
		return err
	}
	if self.smooth.supported {
		return self.scroll_smoothly(false, float64(pixels))
	}
	h := float64(max(1, self.cell_height))
	self.auto_pending += float64(pixels) / h
	rows := math.Trunc(self.auto_pending)
	if rows == 0 {
		return nil
	}
	self.auto_pending -= rows
	if err := self.view.ScrollBy(int(rows)); err != nil {
		return err
	}
	return self.draw()
}
