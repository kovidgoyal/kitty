// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The number of rows of the window that are not the text, the status line
const status_rows = 1

// The shortest time between two draws while the input is read, so that reading
// fast does not draw for every read
const min_draw_interval = time.Second / 60

// A request to lay out the rows of the store for a number of columns, keeping
// the row top of the layout in view
type resize_request struct {
	columns uint
	top     int
	layout  uint64
}

// The result of a resize_request: the row that is now top and the new layout
type resize_result struct {
	top    int
	layout uint64
	err    error
}

// Lay out the store for the columns of the requests, one after the other,
// calling done with each result. A request made before the result of the
// previous one was seen has a top of the old layout, the top of the previous
// result is used for it instead.
func run_resizes(store *Store, requests <-chan resize_request, done func(*resize_result)) {
	var last *resize_result
	for req := range requests {
		top := req.top
		if current := store.Layout(); req.layout != current && last != nil && last.layout == current {
			top = last.top
		}
		ans := &resize_result{}
		ans.top, ans.layout, ans.err = store.Resize(req.columns, top)
		last = ans
		done(ans)
	}
}

// The pager, it handles the events of the terminal
type app struct {
	lp       *loop.Loop
	conf     *Config
	view     *View
	store    *Store
	name     string
	shortcut config.ShortcutTracker
	// The width of the window, and the width the store was last asked to be laid out for
	columns, layout_columns uint
	input_done              atomic.Bool
	// The error reading the input, if there is one
	input_error atomic.Pointer[error]
	// Whether the view was at the end of the store when it was last drawn
	was_at_end bool
	// Requests to lay out the store for a new width, see run_resizes(), with room for one request
	resize_requests chan resize_request
	// The result of the last resize that was not yet applied to the view
	resized atomic.Pointer[resize_result]
	// When the last draw was, and whether a draw was put off until later
	last_draw          time.Time
	draw_later_pending bool
}

// A pager showing the store, which is filled by another goroutine
func new_app(lp *loop.Loop, conf *Config, store *Store, name string, follow bool) *app {
	ans := &app{lp: lp, conf: conf, store: store, view: NewView(store, follow), name: name, resize_requests: make(chan resize_request, 1)}
	ans.layout_columns = store.Columns()
	go run_resizes(store, ans.resize_requests, func(r *resize_result) {
		ans.resized.Store(r)
		lp.WakeupMainThread()
	})
	return ans
}

// Lay out the store, which must be empty, for the width of the window, and
// start reading the input into it, see read_input()
func (self *app) start_reading(f *os.File, follow bool) error {
	sz, err := self.lp.ScreenSize()
	if err != nil {
		return err
	}
	top, layout, err := self.store.Resize(sz.WidthCells, 0)
	if err != nil {
		return err
	}
	self.layout_columns = max(1, sz.WidthCells)
	self.view.Relayout(top, layout)
	go func() { self.input_finished(read_input(f, self.store, follow, self.input_changed)) }()
	return nil
}

// Called by the goroutine reading the input when the store changed
func (self *app) input_changed() { self.lp.WakeupMainThread() }

// Called by the goroutine reading the input when it is done, err is the error that stopped it, if any
func (self *app) input_finished(err error) {
	if err != nil {
		self.input_error.Store(&err)
	}
	self.input_done.Store(true)
	self.lp.WakeupMainThread()
}

// Ask for the store to be laid out for the width of the window, replacing a request that is not yet handled
func (self *app) request_resize() {
	select {
	case <-self.resize_requests:
	default:
	}
	self.resize_requests <- resize_request{columns: self.columns, top: self.view.top, layout: self.view.layout}
}

// Lay the store out for the new size of the window and draw it
func (self *app) on_resize(_, _ loop.ScreenSize) error {
	sz, err := self.lp.ScreenSize()
	if err != nil {
		return err
	}
	self.columns = max(1, sz.WidthCells)
	self.view.SetHeight(sz.HeightCells - min(sz.HeightCells, status_rows))
	if self.columns != self.layout_columns {
		self.layout_columns = self.columns
		self.request_resize()
	}
	return self.draw()
}

// Called when the input has grown or ended, or failed, or the store was laid out again
func (self *app) on_wakeup() error {
	if r := self.resized.Swap(nil); r != nil {
		if r.err != nil {
			return r.err
		}
		self.view.Relayout(r.top, r.layout)
	}
	self.view.StoreChanged(self.was_at_end)
	if !self.input_done.Load() {
		if wait := min_draw_interval - time.Since(self.last_draw); wait > 0 {
			return self.draw_later(wait)
		}
	}
	return self.draw()
}

// Draw after wait, unless a draw is already waiting
func (self *app) draw_later(wait time.Duration) error {
	if self.draw_later_pending {
		return nil
	}
	_, err := self.lp.AddTimer(wait, false, func(loop.IdType) error {
		self.draw_later_pending = false
		return self.draw()
	})
	self.draw_later_pending = err == nil
	return err
}

// Do the action of a shortcut
func (self *app) dispatch_action(name, args string) error {
	v := self.view
	switch name {
	case "quit":
		self.lp.Quit(0)
		return nil
	case "scroll_by":
		n, err := strconv.Atoi(strings.TrimSpace(args))
		if err != nil {
			return fmt.Errorf("The number of lines to scroll_by is not a number: %#v", args)
		}
		v.ScrollBy(n)
	case "scroll_to":
		switch strings.TrimSpace(args) {
		case "start":
			v.ScrollToStart()
		case "end":
			v.ScrollToEnd()
		case "next-page":
			v.ScrollPages(1)
		case "prev-page":
			v.ScrollPages(-1)
		case "next-half-page":
			v.ScrollHalfPages(1)
		case "prev-half-page":
			v.ScrollHalfPages(-1)
		default:
			return fmt.Errorf("Unknown place to scroll_to: %#v", args)
		}
	default:
		return fmt.Errorf("Unknown action: %#v", name)
	}
	return self.draw()
}

// Do the action of the shortcut the key is part of, if any
func (self *app) on_key_event(ev *loop.KeyEvent) error {
	if ac := self.shortcut.Match(ev, self.conf.KeyboardShortcuts); ac != nil {
		ev.Handled = true
		return self.dispatch_action(ac.Name, ac.Args)
	}
	return nil
}

// The number of rows to scroll for a wheel event, negative for up
func (self *app) wheel_rows(ev *loop.MouseEvent) int {
	switch ev.Wheel.Unit {
	case loop.WHEEL_UNIT_PIXELS:
		sz, err := self.lp.ScreenSize()
		if err != nil || sz.CellHeight == 0 {
			return 0
		}
		return ev.Wheel.DY / int(sz.CellHeight)
	}
	lines := float64(ev.Wheel.DY)
	if ev.Wheel.Unit == loop.WHEEL_UNIT_V120 {
		lines /= 120
	}
	ans := int(math.Round(lines * self.conf.Wheel_scroll_multiplier))
	if ans == 0 && self.conf.Wheel_scroll_multiplier > 0 {
		// part of a click still scrolls
		ans = min(1, max(-1, ev.Wheel.DY))
	}
	return ans
}

// Scroll with the wheel
func (self *app) on_mouse_event(ev *loop.MouseEvent) error {
	if ev.Event_type != loop.MOUSE_WHEEL {
		return nil
	}
	if rows := self.wheel_rows(ev); rows != 0 {
		self.view.ScrollBy(rows)
		return self.draw()
	}
	return nil
}

// The text of the status line, padded to the width of the window
func (self *app) status_line() string {
	status := self.name + "  " + self.view.Status()
	if e := self.input_error.Load(); e != nil {
		status += "  " + (*e).Error()
	} else if !self.input_done.Load() {
		status += "  (loading)"
	}
	if w := uint(wcswidth.Stringwidth(status)); w < self.columns {
		status += strings.Repeat(" ", int(self.columns-w))
	}
	return status
}

// Draw the rows of the view, and the status line below them. Does nothing if
// the rows cannot be got without waiting, the goroutine that is using the store
// wakes up the main thread when it is done, which draws then.
func (self *app) draw() error {
	v, lp := self.view, self.lp
	rows, ok := v.Rows()
	if !ok {
		return nil
	}
	self.last_draw = time.Now()
	self.was_at_end = v.at_end()
	lp.StartAtomicUpdate()
	defer lp.EndAtomicUpdate()
	const reset = "\x1b[m\x1b]8;;\x1b\\"
	for y := range v.height {
		lp.MoveCursorTo(1, int(y)+1)
		if int(y) < len(rows) {
			lp.QueueWriteString(rows[y] + reset)
		}
		lp.QueueWriteString("\x1b[K")
	}
	lp.MoveCursorTo(1, int(v.height)+1)
	lp.QueueWriteString("\x1b[7m" + self.status_line() + reset)
	return nil
}
