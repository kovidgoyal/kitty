// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/utils/shlex"
)

var _ = fmt.Print

// A row of the input as a line of a selection, see RowInfo
type sel_line struct {
	line, row int
	// The last column of the row that has text, -1 if none
	max_x int
}

func (self sel_line) LessThan(other tui.LinePos) bool {
	o := other.(sel_line)
	return self.line < o.line || self.line == o.line && self.row < o.row
}

func (self sel_line) Equal(other tui.LinePos) bool {
	o, ok := other.(sel_line)
	return ok && o.line == self.line && o.row == self.row
}

func (self sel_line) MinX() int { return 0 }
func (self sel_line) MaxX() int { return max(0, self.max_x) }

// The columns of the row that are selected, -1 if none
func (self *app) selection_bounds(line, row, max_x int) (start, end int) {
	if self.block != nil {
		return self.block.bounds(line, row, max_x)
	}
	return self.selection.LineBounds(sel_line{line, row, max_x})
}

// Whether copy_on_select in kitty.conf is set to copy text that is selected to the clipboard
func is_copy_on_select_to_clipboard(val string) bool {
	switch strings.ToLower(strings.TrimSpace(val)) {
	// the boolean values are for backwards compatibility, as in kitty
	case "clipboard", "y", "yes", "true":
		return true
	}
	return false
}

// Whether text that is selected is also copied to the clipboard, as kitty
// does, see is_copy_on_select_to_clipboard(). The private buffers of kitty,
// that copy_on_select can be set to, cannot be copied to by a kitten.
var copy_on_select_to_clipboard = sync.OnceValue(func() (ans bool) {
	// a config that cannot be read has the defaults
	if err := config.ReadKittyConfig(func(key, val string) error {
		if key == "copy_on_select" {
			ans = is_copy_on_select_to_clipboard(val)
		}
		return nil
	}); err != nil {
		return false
	}
	return
})

// The row shown at y as a line of a selection, y is kept within the rows shown
func (self *app) sel_line_at(y int) (sel_line, RowInfo) {
	info := self.frame.Info
	if len(info) == 0 {
		return sel_line{self.view.line, 0, -1}, RowInfo{Line: self.view.line, MaxX: -1}
	}
	ri := info[max(0, min(y, len(info)-1))]
	return sel_line{ri.Line, ri.Row, ri.MaxX}, ri
}

// The event with its column that of the row of the input, see RowInfo.X
func (self *app) in_line(ev *loop.MouseEvent, ri RowInfo) *loop.MouseEvent {
	ans := *ev
	ans.Cell.X += ri.X
	ans.Pixel.X += ri.X * max(1, self.cell_width)
	return &ans
}

func (self *app) cell_size() (int, int) { return max(1, self.cell_width), max(1, self.cell_height) }

// Select the cells from a to b, inclusive, which must be in order
func (self *app) select_cells(a, b TextPos) {
	self.block = nil
	// a cell is selected if the selection starts in its first half and ends in its second half
	cw, ch := self.cell_size()
	var start, end loop.MouseEvent
	start.Cell.X, start.Pixel.X = a.X, a.X*cw
	end.Cell.X, end.Pixel.X = b.X, b.X*cw+cw-1
	self.selection.StartNewSelection(&start, sel_line{a.Line, a.Row, a.X}, 0, int(self.view.height)-1, cw, ch)
	self.selection.Update(&end, sel_line{b.Line, b.Row, b.X})
	self.selection.Finish()
}

// Start selecting at the mouse, or select the word or line there, or move
// the end of the selection there, see mouse_selection in kitty.conf
func (self *app) mouse_selection(how string, ev *loop.MouseEvent) error {
	self.hints = nil
	y := ev.Cell.Y
	if y < 0 || y >= len(self.frame.Info) {
		return nil
	}
	var first, last TextPos
	var ok bool
	self.block = nil
	switch how {
	case "normal":
		cw, ch := self.cell_size()
		line, ri := self.sel_line_at(y)
		self.selection.StartNewSelection(self.in_line(ev, ri), line, 0, int(self.view.height)-1, cw, ch)
		return self.draw()
	case "extend":
		if self.selection.IsEmpty() {
			return nil
		}
		line, ri := self.sel_line_at(y)
		// the end can be moved again by dragging
		self.selection.Resume()
		self.selection.Update(self.in_line(ev, ri), line)
		return self.draw()
	case "word":
		first, last, ok = self.view.WordAt(ev.Cell.X, y)
	case "line":
		first, last, ok = self.view.LineAt(y)
	default:
		return fmt.Errorf("Unknown kind of mouse_selection: %#v", how)
	}
	if ok {
		self.select_cells(first, last)
		return self.copy_on_select()
	}
	return nil
}

// Change the end of the selection to the mouse
func (self *app) update_selection(ev *loop.MouseEvent) error {
	if !self.selection.IsActive() {
		return nil
	}
	if self.selection.OutOfVerticalBounds(ev) {
		self.selection.DragScroll(ev, self.lp, self.drag_scroll_tick)
		return nil
	}
	line, ri := self.sel_line_at(ev.Cell.Y)
	if self.selection.Update(self.in_line(ev, ri), line) {
		return self.draw()
	}
	return nil
}

// Scroll while the mouse that is selecting is above or below the rows shown
func (self *app) drag_scroll_tick(timer_id loop.IdType) error {
	return self.selection.DragScrollTick(timer_id, self.lp, self.drag_scroll_tick, func(amt int, ev *loop.MouseEvent) error {
		if err := self.apply_input_changes(); err != nil {
			return err
		}
		if err := self.view.ScrollBy(amt); err != nil {
			return err
		}
		if err := self.draw(); err != nil {
			return err
		}
		line, ri := self.sel_line_at(ev.Cell.Y)
		self.selection.Update(self.in_line(ev, ri), line)
		return self.draw()
	})
}

// The text that is selected
func (self *app) selection_text() string {
	sel := &self.selection
	if sel.IsEmpty() {
		return ""
	}
	a, b := sel.StartLine().(sel_line), sel.EndLine().(sel_line)
	return self.view.SelectedText(TextPos{a.line, a.row, 0}, TextPos{b.line, b.row, 0}, self.selection_bounds)
}

// Copy the text that was just selected with the mouse, as kitty does: to
// the primary selection, and also to the clipboard if copy_on_select in
// kitty.conf is set to, see copy_on_select_to_clipboard
func (self *app) copy_on_select() error {
	if text := self.selection_text(); text != "" {
		self.lp.CopyTextToPrimarySelection(text)
		if copy_on_select_to_clipboard() {
			self.lp.CopyTextToClipboard(text)
		}
	}
	return self.draw()
}

// Copy the selection to the clipboard
func (self *app) copy_selection() error {
	text := self.selection_text()
	if text == "" {
		self.message = "Nothing is selected"
	} else {
		self.lp.CopyTextToClipboard(text)
		self.message = fmt.Sprintf("Copied %d characters", len([]rune(text)))
	}
	return self.draw()
}

// Remove the selection
func (self *app) clear_selection() {
	self.selection.Clear()
	self.block = nil
}

// A block selection, see select_block, which is in the rows from first to
// last, of the columns from left to right, the columns as those of TextPos
type block_selection struct {
	first, last TextPos
	left, right int
}

// The first and last columns of the row that are selected, -1 if none, see View.SetSelection()
func (self *block_selection) bounds(line, row, max_x int) (start, end int) {
	pos, first, last := TextPos{line, row, 0}, TextPos{self.first.Line, self.first.Row, 0}, TextPos{self.last.Line, self.last.Row, 0}
	if pos.before(first) || last.before(pos) || self.left > max_x {
		return -1, -1
	}
	return self.left, min(self.right, max_x)
}

// The hyperlink in the cell shown at x, y, if any, otherwise one with an empty URL
func (self *app) link_at(x, y int) row_link {
	if y >= 0 && y < len(self.frame.Info) {
		for _, l := range self.frame.Info[y].links {
			if int(l.first) <= x && x <= int(l.last) {
				return l
			}
		}
	}
	return row_link{}
}

// Open the hyperlink with the command of --open-link-with, which is the
// program and its arguments, or else ask the terminal to open it as if the
// user clicked on a hyperlink in it, in response to the key or mouse event
// with the serial. Returns a message to show the user, if any, as the
// terminal replies later, see on_open_url_response(). The terminal opens it
// when LESSSECURE disables running programs to open links with, see secure.go.
func (self *app) open_url(raw, text string, serial uint32) (string, error) {
	if self.open_link_with == "" || self.disabled&feature_osc8 != 0 {
		return "", self.request_open_url(raw, text, serial)
	}
	argv, err := shlex.Split(self.open_link_with)
	if err != nil {
		return "", err
	}
	if len(argv) == 0 {
		return "", fmt.Errorf("No command to open links with")
	}
	cmd := exec.Command(argv[0], append(argv[1:], raw)...)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// only to reap it, its exit status is of no use
	go func() { _ = cmd.Wait() }()
	return "Opened " + raw, nil
}

// Whether the terminal can open URLs for the pager, see docs/open-url-protocol.rst
type open_url_support int

const (
	open_url_support_unknown open_url_support = iota
	open_url_supported
	open_url_unsupported
)

const open_url_unsupported_message = "The terminal cannot open links, use --open-link-with to open them"

// The message for a terminal that cannot open links, which does not suggest
// --open-link-with when LESSSECURE disables it, see secure.go
func (self *app) open_url_unsupported() string {
	if self.disabled&feature_osc8 != 0 {
		return "The terminal cannot open links"
	}
	return open_url_unsupported_message
}

// Ask the terminal whether it can open URLs, followed by a query all terminals
// reply to, see on_capabilities()
func (self *app) query_open_url_support() error {
	self.open_url_query_id = "pager-query"
	if err := self.lp.QueryOpenURLSupport(self.open_url_query_id); err != nil {
		return err
	}
	self.lp.QueryCapabilities()
	return nil
}

// Called when the terminal replies to the query all terminals reply to, after
// the reply to the query for opening URLs, if it supports them
func (self *app) on_capabilities() error {
	if self.open_url_support != open_url_support_unknown {
		return nil
	}
	self.open_url_support = open_url_unsupported
	if len(self.pending_urls) > 0 {
		clear(self.pending_urls)
		self.message = self.open_url_unsupported()
		return self.draw()
	}
	return nil
}

// The schemes of the links that are opened, the input is not trusted, and
// links to other things, such as programs that handle custom schemes, could
// do unexpected things
var allowed_link_schemes = map[string]bool{"http": true, "https": true, "ftp": true, "mailto": true, "file": true}

func (self *app) request_open_url(raw, text string, serial uint32) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if !allowed_link_schemes[strings.ToLower(u.Scheme)] {
		return fmt.Errorf("Not opening a link with the scheme: %s", u.Scheme)
	}
	if self.open_url_support == open_url_unsupported {
		return fmt.Errorf("%s", self.open_url_unsupported())
	}
	if serial == 0 {
		return fmt.Errorf("The terminal did not identify the click or key press, which it needs to open links")
	}
	self.num_url_requests++
	id := fmt.Sprintf("pager-%d", self.num_url_requests)
	if err := self.lp.RequestOpenURL(loop.OpenURLRequest{Id: id, Serial: serial, URL: raw, Text: strings.TrimSpace(text)}); err != nil {
		return err
	}
	if self.pending_urls == nil {
		self.pending_urls = make(map[string]string)
	}
	self.pending_urls[id] = raw
	return nil
}

// Called when the terminal replies to a query or request to open a URL
func (self *app) on_open_url_response(r loop.OpenURLResponse) error {
	if r.IsQueryReply {
		if r.Id == self.open_url_query_id {
			self.open_url_support = open_url_supported
		}
		return nil
	}
	url, found := self.pending_urls[r.Id]
	if !found {
		return nil
	}
	delete(self.pending_urls, r.Id)
	switch r.Error {
	case "":
		return nil
	case "EDISABLED":
		self.message = "Opening links is turned off in the terminal"
	case "ENOTFOCUSED":
		self.message = "Not opening the link as the window is not focused"
	case "ENOINPUT":
		self.message = "Not opening the link as it was not in response to a recent click or key press"
	case "EINVAL":
		self.message = "Not a valid link: " + url
	default:
		self.message = fmt.Sprintf("The terminal did not open the link: %s", r.Error)
	}
	return self.draw()
}

// The hyperlink a mouse button was released over, if text was not selected
type released_link struct {
	ev   loop.MouseEvent
	link row_link
}

// The most releases whose hyperlinks are kept, the clicks of the releases
// before them are long dispatched, see clicked_link()
const max_released_links = 8

// Keep the hyperlink the mouse is released over, if any, as the click of the
// release is dispatched later, once it is known not to be a double click,
// when the view can have scrolled and the selection changed
func (self *app) remember_released_link(ev *loop.MouseEvent) {
	var link row_link
	// a click that selected text does not open a link
	if self.selection.IsEmpty() {
		link = self.link_at(ev.Cell.X, ev.Cell.Y)
	}
	if len(self.released_links) >= max_released_links {
		self.released_links = slices.Delete(self.released_links, 0, 1)
	}
	self.released_links = append(self.released_links, released_link{*ev, link})
}

// The hyperlink that was clicked, which was under the mouse when it was
// released, for a click, see remember_released_link(), and otherwise is under
// it now, if text is not selected
func (self *app) clicked_link(ev *loop.MouseEvent) row_link {
	// the clicks are dispatched in the order of their releases
	for i, r := range self.released_links {
		if r.ev == *ev {
			self.released_links = slices.Delete(self.released_links, 0, i+1)
			return r.link
		}
	}
	if !self.selection.IsEmpty() {
		return row_link{}
	}
	return self.link_at(ev.Cell.X, ev.Cell.Y)
}

// Do the action of a mouse_map
func (self *app) dispatch_mouse_action(ac *config.MouseAction, ev *loop.MouseEvent) error {
	if err := self.apply_input_changes(); err != nil {
		return err
	}
	switch ac.Name {
	case "mouse_selection":
		return self.mouse_selection(strings.TrimSpace(ac.Args), ev)
	case "mouse_handle_click":
		// called once, as it forgets the release of a click, see clicked_link()
		link := self.clicked_link(ev)
		for _, what := range strings.Fields(ac.Args) {
			if what != "link" {
				return fmt.Errorf("Unknown thing for mouse_handle_click: %#v", what)
			}
			if link.url != "" {
				if _, err := self.open_url(link.url, link.text, ev.Serial); err != nil {
					self.message = err.Error()
					return self.draw()
				}
				return nil
			}
		}
		return nil
	}
	return self.dispatch_action(ac.Name, ac.Args)
}

// Select text and open hyperlinks with the mouse, by the actions of
// mouse_map, and scroll with the wheel
func (self *app) on_mouse_event(ev *loop.MouseEvent) error {
	if self.help != nil {
		return self.help.on_mouse_event(ev)
	}
	if is_wheel(ev) {
		// where the mouse is is known from its moves, the rows scrolled under
		// it are drawn with the hyperlink it is over, see frame_shown()
		return self.on_wheel(ev)
	}
	handled, err := self.scrollbar_mouse(ev)
	switch {
	case err != nil:
		return err
	case handled || ev.Event_type == loop.MOUSE_LEAVE:
		// the mouse is over the scrollbar, not the hyperlink under it, if any
		if err := self.set_hover(-1, -1); err != nil || handled {
			return err
		}
	default:
		if err := self.set_hover(ev.Cell.X, ev.Cell.Y); err != nil {
			return err
		}
	}
	ev = self.in_view(ev)
	if ev.Event_type == loop.MOUSE_RELEASE {
		self.remember_released_link(ev)
	}
	handled, err = self.mouse.HandleEvent(ev)
	if err != nil || handled {
		return err
	}
	switch ev.Event_type {
	case loop.MOUSE_MOVE:
		if self.selection.IsActive() {
			return self.update_selection(ev)
		}
	case loop.MOUSE_RELEASE:
		if self.selection.IsActive() {
			if err := self.update_selection(ev); err != nil {
				return err
			}
			self.selection.Finish()
			return self.copy_on_select()
		}
	}
	return nil
}

// Whether the event is of the wheel
func is_wheel(ev *loop.MouseEvent) bool {
	return ev.Event_type == loop.MOUSE_WHEEL ||
		ev.Event_type == loop.MOUSE_PRESS && ev.Buttons&(loop.MOUSE_WHEEL_UP|loop.MOUSE_WHEEL_DOWN|loop.MOUSE_WHEEL_LEFT|loop.MOUSE_WHEEL_RIGHT) != 0
}
