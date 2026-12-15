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
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/wcswidth"
)

var _ = fmt.Print

// The number of rows of the window that are not the text, the status line
const status_rows = 1

// The shortest time between two draws while the input is read, so that reading
// fast does not draw for every read
const min_draw_interval = time.Second / 60

// The pager, it handles the events of the terminal
type app struct {
	lp       *loop.Loop
	conf     *Config
	view     *View
	src      *Source
	name     string
	shortcut config.ShortcutTracker
	// The width of the window
	columns    uint
	input_done atomic.Bool
	// The error reading the input, if there is one
	input_error atomic.Pointer[error]
	// Whether the input changed since it was last drawn
	input_changed atomic.Bool
	// Whether the view was at the end of the input when it was last drawn
	was_at_end bool
	// When the last draw was, and whether a draw was put off until later
	last_draw          time.Time
	draw_later_pending bool
	// The parts of a row and a column the wheel scrolled by, that are not
	// scrolled yet, when the terminal does not support smooth scrolling
	wheel_pending, wheel_pending_x float64
	// What the rows are drawn on
	term terminal
	// The size of a cell in pixels
	cell_width, cell_height int
	// The rows on the screen, as drawn, empty if not known, and a blank row
	painted   []string
	blank_row string
	// Whether the screen is to be cleared before it is drawn
	clear_pending bool
	smooth        smooth_scroll
	// The images placed in the terminal, and the number of virtual placements sent, see images.go
	images       images_state
	virtual_sent int
	// The token to read the data of the images the terminal has with, if
	// it gave one, and the save that waits for it, if any, see save.go
	image_read_token []byte
	saving           *pending_save
	// The timers of a save, the loop, except in tests
	timers config.Timers
	// What is being typed in the status line, if anything, and whether a
	// search is for a regular expression
	prompt *prompt
	regex  bool
	// A message for the status line, until the next key is pressed
	message string
	// The current search, if any, which the goroutine reading the input tells of changes
	search         atomic.Pointer[Search]
	search_forward bool
	// A jump to a match that waits for the search to find it, if any
	jump *pending_jump
	// The last frame drawn
	frame Frame
	// The text selected
	selection tui.MouseSelection
	mouse     config.MouseShortcutTracker
	// The command to open hyperlinks with, empty to ask the terminal to open them
	open_link_with string
	// Whether the terminal can open hyperlinks, the identifier of the query
	// for it, and the hyperlinks it was asked to open and did not reply about
	// yet, by the identifiers of the requests
	open_url_support  open_url_support
	open_url_query_id string
	pending_urls      map[string]string
	num_url_requests  int
	// The hyperlinks the mouse was released over, for the clicks that are
	// dispatched later, see clicked_link()
	released_links []released_link
	// The labels of the hyperlinks shown, while choosing one to open, if any
	hints *hint_state
	// Selecting with the keyboard, if it is being done
	visual *visual_state
	// The line to show first, counting from zero, until it is shown, -1 for none
	start_line int
	// The cell of the cursor of the screen the input came from, where
	// selecting with the keyboard starts, the line counting from zero, -1 for none
	cursor_line, cursor_column int
}

// A pager showing the input, which is read by another goroutine
func new_app(lp *loop.Loop, conf *Config, src *Source, name string, follow bool) *app {
	ans := &app{lp: lp, conf: conf, src: src, view: NewView(src, follow), name: name, was_at_end: true, term: loop_terminal{lp}, timers: lp, start_line: -1, cursor_line: -1}
	ans.mouse = config.MouseShortcutTracker{Actions: conf.MouseShortcuts, Dispatch: ans.dispatch_mouse_action, Timers: lp}
	ans.view.SetSelection(ans.selection_bounds, colors_style(conf.Select_fg, conf.Select_bg))
	return ans
}

// Start reading the input, see read_input()
func (self *app) start_reading(f *os.File, opts input_options) {
	go func() { self.input_finished(read_input(f, self.src, opts, self.on_input_changed)) }()
}

// Show the line, counting from one, first, as soon as the input has the
// lines to fill the window from it, and start selecting with the keyboard at
// the cell, the line counting from the line shown first, if any
func (self *app) set_start(line, cursor_line, cursor_column int) {
	if line < 1 {
		return
	}
	self.start_line, self.was_at_end = line-1, false
	if cursor_line > 0 {
		self.cursor_line, self.cursor_column = line-1+cursor_line-1, max(0, cursor_column-1)
	}
}

// Go to the line to show first, if the input has it, see set_start()
func (self *app) apply_start_line() error {
	if self.start_line < 0 {
		return nil
	}
	_, _, num_lines := self.src.State()
	if num_lines <= self.start_line+int(self.view.height) && !self.input_done.Load() {
		return nil
	}
	line := self.start_line
	self.start_line = -1
	return self.view.ScrollToLine(line)
}

// Called by the goroutine reading the input when the input changed
func (self *app) on_input_changed() {
	self.input_changed.Store(true)
	if s := self.search.Load(); s != nil {
		s.InputChanged()
	}
	self.lp.WakeupMainThread()
}

// Called by the goroutine reading the input when it is done, err is the error that stopped it, if any
func (self *app) input_finished(err error) {
	if err != nil {
		self.input_error.Store(&err)
	}
	self.input_done.Store(true)
	if s := self.search.Load(); s != nil {
		s.InputChanged()
	}
	self.lp.WakeupMainThread()
}

// Show the input for the new size of the window
func (self *app) on_resize(_, _ loop.ScreenSize) error {
	sz, err := self.lp.ScreenSize()
	if err != nil {
		return err
	}
	return self.resize(sz)
}

// Show the view in the window of the terminal of the size
func (self *app) resize(sz loop.ScreenSize) error {
	if self.view.Wrap() && max(1, sz.WidthCells) != self.view.columns {
		// lines are wrapped at the new width, unlike when they are not wrapped
		self.rows_changed_selection()
	}
	self.set_size(sz)
	if err := self.view.SetSize(self.columns, sz.HeightCells-min(sz.HeightCells, status_rows)); err != nil {
		return err
	}
	return self.draw()
}

// Remove the selection, and stop selecting with the keyboard, as the rows of
// the lines are not the same any more, which the selection is in, see
// TextPos.
func (self *app) rows_changed_selection() {
	self.clear_selection()
	self.visual = nil
}

// Set the size of the window of the terminal, after which all of it is drawn
func (self *app) set_size(sz loop.ScreenSize) {
	self.columns = max(1, sz.WidthCells)
	self.cell_width, self.cell_height = int(sz.CellWidth), int(sz.CellHeight)
	self.view.SetCellSize(self.cell_width, self.cell_height)
	self.painted = make([]string, sz.HeightCells-min(sz.HeightCells, status_rows))
	self.blank_row = strings.Repeat(" ", int(self.columns))
	// the terminal removes smooth scroll regions when it is resized
	self.smooth.defined = false
	self.clear_pending = true
}

// Called when the terminal replies to a query
func (self *app) on_escape_code(etype loop.EscapeCodeType, payload []byte) error {
	if etype == loop.APC {
		if gc := graphics.GraphicsCommandFromAPC(payload); gc != nil {
			return self.on_graphics_reply(gc)
		}
	}
	if etype != loop.OSC {
		return nil
	}
	if r, ok := loop.ParseOpenURLResponse(payload); ok {
		return self.on_open_url_response(r)
	}
	switch {
	case loop.IsSmoothScrollQueryResponse(payload) && !self.smooth.supported:
		self.smooth.supported = true
		return self.draw()
	case loop.IsHorizontalSmoothScrollQueryResponse(payload):
		self.smooth.horizontal_supported = true
	}
	return nil
}

// Called when the input has grown or ended, or failed, or the search found more
func (self *app) on_wakeup() error {
	if self.jump != nil {
		if err := self.apply_input_changes(); err != nil {
			return err
		}
		if err := self.do_jump(); err != nil {
			return err
		}
		if self.jump == nil {
			return self.draw()
		}
	}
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

// Update the view for changes to the input since it was drawn. Must be done
// before the view is changed by the user, as when the view follows the input,
// changes to it scroll the view to the end, if it was there when drawn.
func (self *app) apply_input_changes() error {
	if self.input_changed.Swap(false) {
		if generation, _, _ := self.src.State(); generation != self.view.generation {
			// the images of the input replaced, see images.go
			self.images.reset(self.term)
			self.virtual_sent = 0
		}
		if self.start_line > -1 {
			if err := self.view.SourceChanged(false); err != nil {
				return err
			}
			return self.apply_start_line()
		}
		if generation, _, _ := self.src.State(); generation != self.view.generation {
			// the lines of the selection and labels are of the input replaced
			self.clear_selection()
			self.visual, self.hints = nil, nil
		}
		return self.view.SourceChanged(self.was_at_end)
	}
	return nil
}

// Do the action of a shortcut
func (self *app) dispatch_action(name, args string) (err error) {
	v := self.view
	if err = self.apply_input_changes(); err != nil {
		return err
	}
	switch name {
	case "quit":
		self.lp.Quit(0)
		return nil
	case "scroll_by":
		n, cerr := strconv.Atoi(strings.TrimSpace(args))
		if cerr != nil {
			return fmt.Errorf("The number of lines to scroll_by is not a number: %#v", args)
		}
		err = v.ScrollBy(n)
	case "scroll_to":
		switch strings.TrimSpace(args) {
		case "start":
			err = v.ScrollToStart()
		case "end":
			err = v.ScrollToEnd()
		case "next-page":
			err = v.ScrollPages(1)
		case "prev-page":
			err = v.ScrollPages(-1)
		case "next-half-page":
			err = v.ScrollHalfPages(1)
		case "prev-half-page":
			err = v.ScrollHalfPages(-1)
		case "line-start":
			err = v.ScrollToLineStart()
		case "line-end":
			err = v.ScrollToLineEnd()
		default:
			return fmt.Errorf("Unknown place to scroll_to: %#v", args)
		}
	case "scroll_sideways":
		switch args = strings.TrimSpace(args); args {
		case "half-page-right":
			err = v.ScrollSideways(max(1, int(self.columns)/2))
		case "half-page-left":
			err = v.ScrollSideways(-max(1, int(self.columns)/2))
		default:
			n, cerr := strconv.Atoi(args)
			if cerr != nil {
				return fmt.Errorf("The number of columns to scroll_sideways is not a number: %#v", args)
			}
			err = v.ScrollSideways(n)
		}
	case "toggle_wrap":
		self.rows_changed_selection()
		err = v.SetWrap(!v.Wrap())
	case "copy_to_clipboard":
		return self.copy_selection()
	case "start_visual_selection":
		return self.start_visual()
	case "hyperlink_hints":
		return self.start_hints()
	case "clear_selection_or_quit":
		// the selection, else the matches of the search, else quit
		switch {
		case !self.selection.IsEmpty():
			self.clear_selection()
		case self.search.Load() != nil:
			self.clear_search()
		default:
			self.lp.Quit(0)
		}
	case "start_search":
		switch strings.TrimSpace(args) {
		case "forward":
			return self.start_prompt('/')
		case "backward":
			return self.start_prompt('?')
		default:
			return fmt.Errorf("Unknown direction to start_search in: %#v", args)
		}
	case "next_match":
		switch strings.TrimSpace(args) {
		case "next":
			err = self.next_match(false)
		case "previous":
			err = self.next_match(true)
		default:
			return fmt.Errorf("Unknown match for next_match: %#v", args)
		}
	case "goto_line":
		return self.start_prompt(':')
	case "save":
		return self.start_prompt('s')
	default:
		return fmt.Errorf("Unknown action: %#v", name)
	}
	if err != nil {
		return err
	}
	return self.draw()
}

// Do the action of the shortcut the key is part of, if any
func (self *app) on_key_event(ev *loop.KeyEvent) error {
	if self.prompt != nil {
		return self.on_prompt_key_event(ev)
	}
	if self.hints != nil {
		return self.on_hints_key_event(ev)
	}
	if self.visual != nil {
		if err := self.on_visual_key_event(ev); err != nil || ev.Handled {
			return err
		}
	}
	// a message is shown until the next key is pressed
	had_message := self.message != "" && ev.Type != loop.RELEASE
	if had_message {
		self.message = ""
	}
	if ac := self.shortcut.Match(ev, self.conf.KeyboardShortcuts); ac != nil {
		ev.Handled = true
		return self.dispatch_action(ac.Name, ac.Args)
	}
	if had_message {
		return self.draw()
	}
	return nil
}

// The number of columns and rows to scroll for a wheel event, negative for
// left and up, 0 if it is not a wheel event. Parts of a row or column, from
// touchpads and high resolution wheels, add up over events.
func (self *app) wheel_scroll(ev *loop.MouseEvent, cell_width, cell_height int) (columns, rows int) {
	per_click := self.conf.Wheel_scroll_multiplier
	var dx, dy float64
	switch ev.Event_type {
	case loop.MOUSE_WHEEL:
		if px, py, ok := ev.Wheel.PixelDeltas(); ok {
			if cell_width > 0 && cell_height > 0 {
				dx, dy = px/float64(cell_width), py/float64(cell_height)
			}
		} else {
			dx, dy = ev.Wheel.Lines(cell_height, per_click)
		}
	case loop.MOUSE_PRESS:
		switch {
		case ev.Buttons&loop.MOUSE_WHEEL_UP != 0:
			dy = -per_click
		case ev.Buttons&loop.MOUSE_WHEEL_DOWN != 0:
			dy = per_click
		case ev.Buttons&loop.MOUSE_WHEEL_LEFT != 0:
			dx = -per_click
		case ev.Buttons&loop.MOUSE_WHEEL_RIGHT != 0:
			dx = per_click
		}
	}
	return add_wheel_delta(&self.wheel_pending_x, dx), add_wheel_delta(&self.wheel_pending, dy)
}

// Add delta to the part of a row or column pending, returning the whole rows
// or columns to scroll by
func add_wheel_delta(pending *float64, delta float64) int {
	if delta == 0 {
		return 0
	}
	if (delta < 0) != (*pending < 0) {
		// a change of direction starts again
		*pending = 0
	}
	*pending += delta
	ans := math.Trunc(*pending)
	*pending -= ans
	return int(ans)
}

// The pixels to scroll by for a wheel event, horizontally and vertically,
// negative for left and up, 0 if it is not a wheel event
func (self *app) wheel_pixels(ev *loop.MouseEvent) (dx, dy float64) {
	per_click := self.conf.Wheel_scroll_multiplier
	cw, ch := float64(self.cell_width), float64(self.cell_height)
	switch ev.Event_type {
	case loop.MOUSE_WHEEL:
		if px, py, ok := ev.Wheel.PixelDeltas(); ok {
			return px, py
		}
		dx, dy = ev.Wheel.Lines(self.cell_height, per_click)
		return dx * cw, dy * ch
	case loop.MOUSE_PRESS:
		switch {
		case ev.Buttons&loop.MOUSE_WHEEL_UP != 0:
			return 0, -per_click * ch
		case ev.Buttons&loop.MOUSE_WHEEL_DOWN != 0:
			return 0, per_click * ch
		case ev.Buttons&loop.MOUSE_WHEEL_LEFT != 0:
			return -per_click * cw, 0
		case ev.Buttons&loop.MOUSE_WHEEL_RIGHT != 0:
			return per_click * cw, 0
		}
	}
	return 0, 0
}

// Scroll with the wheel, smoothly, if the terminal supports it, in the
// direction it scrolls in most
func (self *app) on_wheel(ev *loop.MouseEvent) error {
	if self.smooth.supported {
		dx, dy := self.wheel_pixels(ev)
		horizontal := math.Abs(dx) > math.Abs(dy)
		if horizontal && self.view.Wrap() {
			return nil
		}
		if dy != 0 || horizontal && self.smooth.horizontal_supported {
			if err := self.apply_input_changes(); err != nil {
				return err
			}
			if horizontal {
				return self.scroll_smoothly(true, dx)
			}
			return self.scroll_smoothly(false, dy)
		}
	}
	columns, rows := self.wheel_scroll(ev, self.cell_width, self.cell_height)
	if columns == 0 && rows == 0 {
		return nil
	}
	if err := self.apply_input_changes(); err != nil {
		return err
	}
	if rows != 0 {
		if err := self.view.ScrollBy(rows); err != nil {
			return err
		}
	}
	if columns != 0 {
		if err := self.view.ScrollSideways(columns); err != nil {
			return err
		}
	}
	return self.draw()
}

// The text of the status line, padded to the width of the window
func (self *app) status_line(pos string) string {
	if self.prompt != nil {
		return self.padded_status(self.prompt_text())
	}
	status := self.name + "  " + pos
	if ss := self.search_status(); ss != "" {
		status += "  " + ss
	}
	if self.message != "" {
		status += "  " + self.message
	}
	if e := self.input_error.Load(); e != nil {
		status += "  " + (*e).Error()
	} else if !self.input_done.Load() {
		status += "  (loading)"
	}
	return self.padded_status(status)
}

// The text padded, or truncated, to the width of the window
func (self *app) padded_status(status string) string {
	status = wcswidth.TruncateToVisualLength(status, int(self.columns))
	if w := uint(wcswidth.Stringwidth(status)); w < self.columns {
		status += strings.Repeat(" ", int(self.columns-w))
	}
	return status
}

// Draw the rows of the view that changed, and the status line below them
func (self *app) draw() (err error) {
	if err = self.apply_input_changes(); err != nil {
		return err
	}
	if err = self.apply_start_line(); err != nil {
		return err
	}
	var frame Frame
	if self.start_line > -1 {
		// the rows are not shown until the input has the line to show
		// first, rather than the start of the input, but the status line is,
		// telling how far the input got
		frame.Status = fmt.Sprintf("going to line %d, %d lines read", self.start_line+1, self.view.NumLines())
	} else if frame, err = self.view.Render(); err != nil {
		return err
	}
	self.frame = frame
	self.term.start_update()
	defer self.term.end_update()
	if self.clear_pending {
		self.term.clear_screen()
		self.clear_pending = false
		// clearing the screen can delete the images on it, and after a
		// resize where the terminal has them is not known
		self.images.forget_positions()
	}
	sm := &self.smooth
	if sm.defined && sm.offset != 0 && self.rows_changed(frame.Rows) {
		// the rows partly shown at the edge of the region are not on the
		// screen, so they cannot be drawn, show the region unshifted instead
		self.define_region(sm.horizontal)
	}
	self.paint(frame.Rows)
	self.paint_hints()
	self.paint_status(frame)
	if sm.supported && !sm.defined {
		self.define_region(false)
	}
	self.paint_images(frame)
	return nil
}

// Draw the status line, below the rows
func (self *app) paint_status(frame Frame) {
	self.was_at_end = frame.AtEnd
	self.last_draw = time.Now()
	self.term.draw(0, len(self.painted), "\x1b[7m"+self.status_line(frame.Status)+"\x1b[m")
}
