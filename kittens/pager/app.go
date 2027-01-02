// License: GPLv3 Copyright: 2026, Kovid Goyal, <kovid at kovidgoyal.net>

package pager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kovidgoyal/kitty/tools/config"
	"github.com/kovidgoyal/kitty/tools/tui"
	"github.com/kovidgoyal/kitty/tools/tui/graphics"
	"github.com/kovidgoyal/kitty/tools/tui/loop"
	"github.com/kovidgoyal/kitty/tools/tui/scrolling"
	"github.com/kovidgoyal/kitty/tools/utils"
)

var _ = fmt.Print

// The number of rows of the window that are not the text, the status line
const status_rows = 1

// The first image id of the queries for support of zstd compression, a query
// does not affect any image with the same id
const zstd_query_id = 7891227

// The shortest time between two draws while the input is read, so that reading
// fast does not draw for every read
const min_draw_interval = time.Second / 60

// The pager, it handles the events of the terminal
type app struct {
	// The text shown
	*document
	lp       *loop.Loop
	conf     *Config
	shortcut config.ShortcutTracker
	// The keys of cursor mode, see cursor_keys.go
	cursor_shortcut config.ShortcutTracker
	// The width of the window
	columns uint
	// Following the input, as F does, see follow.go
	following bool
	// Whether the view follows the input without F, see --follow
	follow_opt bool
	// The input is that of a window that keeps growing, see --live-input
	live_input bool
	// Whether the numbers of the lines are shown, and the number of columns
	// at the left of the window they take up, see line_numbers.go
	line_numbers bool
	gutter       int
	// When the last draw was, and whether a draw was put off until later
	last_draw          time.Time
	draw_later_pending bool
	// The spinner next to the name of the document in the status line while
	// its input is still read, and whether a timer to animate it is
	// waiting, see streaming.go
	spinner         *tui.Spinner
	spinner_pending bool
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
	// Scrolls the text continuously, see auto_scroll.go
	auto_scroller *scrolling.AutoScroller
	// The part of a row continuous scrolling has not scrolled yet, when the
	// terminal does not support smooth scrolling
	auto_pending float64
	// The images placed in the terminal, and the number of virtual placements sent, see images.go
	images       images_state
	zstd         graphics.ZstdSupport
	virtual_sent int
	// The token to read the data of the images the terminal has with, if
	// it gave one, and the save that waits for it, if any, see save.go
	image_read_token []byte
	saving           *pending_save
	// Whether the terminal replied to the queries sent when the pager
	// started, after which it has the token, if the terminal gave one, as
	// the terminal sends it in reply to the escape code sent before them.
	// Until then programs are not run, as they could read the token from
	// the terminal, see shell.go.
	terminal_replied bool
	// Whether the terminal supports the graphics protocol, which is set
	// before graphics_known is closed, once, when graphics_replied is set, see picture.go
	graphics_supported, graphics_replied bool
	graphics_known                       chan struct{}
	// The timers of a save, the loop, except in tests
	timers config.Timers
	// What is being typed in the status line, if anything, and whether a
	// search is for a regular expression
	prompt  *prompt
	regex   bool
	history prompt_history
	// Whether searches are case sensitive, even if the text has no upper
	// case letters, see the toggle_case action
	case_sensitive bool
	// A message for the status line, until the next key is pressed
	message string
	// The current search, if any, which the goroutine reading the input tells of changes
	search atomic.Pointer[Search]
	// The filter of the text shown, if any, which the goroutine reading the
	// text it filters tells of changes, see filter.go
	filtering      atomic.Pointer[filter]
	search_forward bool
	// A jump to a match that waits for the search to find it, if any
	jump *pending_jump
	// The last frame drawn
	frame Frame
	// The rows of the last frame, kept on the screen while the search, or
	// the filter, of the text typed has nothing to show yet, see incremental.go
	held *held_rows
	// The scrollbar, see scrollbar.go
	scrollbar scrollbar_state
	// Read the options of kitty.conf for the scrollbar and hyperlinks, nil
	// if they are not read again when the window is focused, see kitty_conf.go
	read_kitty_options func() kitty_options
	// Whether text selected with the mouse is copied to the clipboard too, see kitty_options
	copy_on_select_to_clipboard bool
	// The hyperlink the mouse is over and the pointer shape shown, see hover.go
	hover   hover_state
	pointer pointer_state
	// The text selected
	selection tui.MouseSelection
	// The block of the selection, if it is a block, see select_block
	block *block_selection
	mouse config.MouseShortcutTracker
	// The command to open hyperlinks with, empty to ask the terminal to open them
	open_link_with string
	// The features disabled by secure mode, see secure.go
	disabled secure_feature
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
	// Cursor mode, if it is on, and whether the cursor of the terminal is shown for it
	visual       *visual_state
	cursor_shown bool
	// The cell of the cursor of the screen the input came from, where
	// selecting with the keyboard starts, the line counting from zero, -1 for none
	cursor_line, cursor_column int
	// When the input has wrap markers, the start line and the line of the
	// cursor are rows of the input, found by this as it is read, nil once
	// they are lines, see set_start_rows()
	start_rows *row_locator
	// Whether to start cursor mode once rows are shown, see --start-in
	start_cursor bool
	// The keys of the commands to run once the input was read, see start.go
	start_commands []string
	// The man pages opened from the references in the text, see man.go
	man man_pages
	// The files shown, and how they are read, see files.go
	files     file_list
	file_opts file_options
	// Whether the search goes on to the next file, see files.go
	search_spans bool
	// The mark that | pipes the text from, and what suspends the pager to
	// run commands, in tests, see shell.go
	pipe_mark             string
	run_suspended         func(func() error) error
	terminal_for_commands func() (io.ReadWriteCloser, error)
	// The number typed before a key, such as the 5 of 5j, 0 for none, see take_count()
	count int
	// What the next key that is pressed is read by, for keys such as m
	// that are followed by a letter, if any, see marks.go
	key_reader *key_reader
	// The pager that shows the help, while it is shown, see help.go
	help *app
	// Called instead of quitting, for the pager that shows the help
	on_quit func() error
	// The key that shows the help, or closes it, with what it does, shown at
	// the right of the status line, empty if none, see status_hint()
	hint string
	// The style of the segments of the status line, see status_style
	status_style status_style
	// The colors, for the colors of the terminal, shared with the pager
	// showing the help, see colors.go
	colors *pager_colors
	// Whether the colors of the terminal are light, which it tells of, see
	// on_color_scheme_change(), read by the goroutines highlighting text
	light atomic.Bool
	// Whether the colors of the terminal are known, as it replied to the
	// queries sent at the start, so that text is highlighted in them, see
	// highlight_input()
	colors_known atomic.Bool
}

// The text shown, which is read by another goroutine, and the state of
// reading it and of showing it, which the pager can switch between, see document.go
type document struct {
	name string
	src  *Source
	view *View
	// Whether all of the input was read, and whether it changed since it
	// was last drawn
	input_done, input_changed atomic.Bool
	// The error reading the input, if there is one
	input_error atomic.Pointer[error]
	// The text of the input before it was highlighted, if it was, to
	// highlight it again when the colors of the terminal change, the error
	// doing so, or showing the input as a picture, if any, and what makes highlighting it again wait for that
	// done before, see highlight.go
	highlighted      atomic.Pointer[highlighted_input]
	background_error atomic.Pointer[error]
	highlight_lock   sync.Mutex
	// The path of the file the input is read from, empty for STDIN, how it
	// is read, and the offset in it where reading stopped, -1 if it did not,
	// or it is not a regular file, see follow.go
	input_path   string
	input_opts   input_options
	input_offset atomic.Int64
	// Stops reading the input
	cancel context.CancelFunc
	// The listing the text is, if it is one of an archive or folder, see archive.go
	listing atomic.Pointer[file_listing]
	// Whether the input is shown as a hex dump, set before it is read
	hex_dumped atomic.Bool
	// Whether the input is a picture that is still read or rendered, of which nothing is shown until that is done
	reading_picture atomic.Bool
	// Whether the file of the input, if it was read again for F, is still
	// read at its end, see follow.go
	follow_reading atomic.Bool
	// Whether the view was at the end of the input when it was last drawn
	was_at_end bool
	// The line to show first, counting from zero, until it is shown, -1 for none
	start_line int
	// The positions marked with letters, and where the view was before the
	// last jump, see marks.go
	marks         map[string]view_position
	last_position *view_position
	// What the text of the document is a filter of, if it is one, see filter.go
	filter *filter
}

// A document showing the source, whose view follows it, if follow is set
func new_document(src *Source, name string, follow bool) *document {
	ans := &document{src: src, view: NewView(src, follow), name: name, was_at_end: true, start_line: -1, cancel: func() {}}
	ans.input_offset.Store(-1)
	return ans
}

// A pager showing the input, which is read by another goroutine
func new_app(lp *loop.Loop, conf *Config, src *Source, name string, follow bool) *app {
	ans := &app{document: new_document(src, name, follow), lp: lp, conf: conf, term: loop_terminal{lp}, timers: lp, cursor_line: -1, follow_opt: follow, spinner: tui.NewSpinner("dots"), graphics_known: make(chan struct{})}
	ans.mouse = config.MouseShortcutTracker{Actions: conf.MouseShortcuts, Dispatch: ans.dispatch_mouse_action, Timers: lp}
	ans.hover.x, ans.hover.y = -1, -1
	ans.init_auto_scroll()
	// the colors of the terminal are taken to be dark until it tells
	ans.scrollbar.colors = &terminal_colors{}
	colors := ans.colors_for(false)
	ans.colors = &colors
	// the images of the scrollbar do not have the ids of those of the input shown
	ans.scrollbar.in_use = func(ids ...uint32) bool { return ans.src.ImageIdsUsed(ids...) }
	// the rows of the input are counted by a goroutine, which wakes up the
	// loop when it is done, so that they are drawn, see rows.go
	ans.view.rows_counted = func() { lp.WakeupMainThread() }
	ans.view.SetSelection(ans.selection_bounds, ans.colors.selection_style)
	ans.hint = status_hint(conf, "help", "help")
	// it is checked when the config is loaded, see load_config()
	ans.status_style, _ = status_style_for(conf)
	// it is checked when the config is loaded, see load_config()
	ans.view.jump_target, _ = parse_jump_target(conf.Jump_target)
	return ans
}

// The first key mapped to the action, with the text, for the right of the
// status line, so that the help can be found, empty if the action has no key
func status_hint(conf *Config, action, text string) string {
	for _, ac := range conf.KeyboardShortcuts {
		if ac.Mode == "" && ac.Name == action && ac.Args == "" {
			return typed_keys(ac.Normalized_keys) + " " + text
		}
	}
	return ""
}

// The name of a key, as it is shown to the user, such as F1 for f1
func key_label(key string) string {
	if len(key) > 1 && key[0] == 'f' && strings.Trim(key[1:], "0123456789") == "" {
		return strings.ToUpper(key)
	}
	return key
}

// Start reading the input of the document shown, see read_input()
func (self *app) start_reading(f *os.File, opts input_options) {
	d := self.document
	// that of a stream is detected below, as it waits for its data
	if unread_part(f) != nil {
		opts.detect_kind(f)
	}
	if h := opts.highlight; h != nil && h.syntax == "" && !h.is_named {
		// the language of a pipe or other stream, which has no name to
		// detect it from, is detected only if it is given
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			opts.highlight = nil
		}
	}
	d.input_opts = opts
	opts.stopped = func(offset int64) { d.input_offset.Store(offset) }
	go func() {
		wait_for_writer(f, opts.context())
		f := opts.unpack(f)
		if opts.unpack_err != nil {
			d.background_error.Store(&opts.unpack_err)
		}
		if opts.listing != nil {
			d.listing.Store(opts.listing)
			d.src.SetPrivateLinks()
		}
		if opts.decoders == nil {
			opts.decoders = new_input_decoders(opts)
		}
		if opts.kind == kind_picture {
			if self.read_picture_input(f, d, opts) {
				self.on_input_changed(d)
				self.input_finished(d, errors.Join(f.Close(), opts.producer_error()))
				return
			}
			opts.kind = opts.kind_without_picture()
			opts.decompress_svgz(f)
			opts.decoders = new_input_decoders(opts)
		}
		d.hex_dumped.Store(opts.kind == kind_hex)
		err := read_input(f, d.src, opts, func() { self.on_input_changed(d) })
		if err == nil {
			err = opts.producer_error()
		}
		self.input_finished(d, err)
		if err == nil && opts.highlight != nil && opts.kind == kind_text {
			// the text is shown as it is until it is highlighted
			self.highlight_input(d, *opts.highlight)
		}
	}()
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

// The start line and the line of the cursor of set_start() are rows of the
// input, which has wrap markers, counting from one, see row_locator. Returns
// the locator of the rows, to give to read_input(), nil if there is no start
// line.
func (self *app) set_start_rows() *row_locator {
	if self.start_line < 0 {
		return nil
	}
	rows := []int{self.start_line}
	if self.cursor_line > -1 {
		rows = append(rows, self.cursor_line)
	}
	self.start_rows = new_row_locator(rows...)
	return self.start_rows
}

// Go to the line to show first, if the input has it, see set_start()
func (self *app) apply_start_line() error {
	if self.start_line < 0 {
		return nil
	}
	line, skip := self.start_line, 0
	if self.start_rows != nil {
		start, ok := self.start_rows.position(self.start_line)
		cursor, cok := start, true
		if self.cursor_line > -1 {
			cursor, cok = self.start_rows.position(self.cursor_line)
		}
		if !ok || !cok {
			return nil
		}
		line, skip = start.line, start.row
		if self.cursor_line > -1 {
			// the rows of the line before that of the cursor are as wide as
			// the window, which is that of the screen the input came from
			self.cursor_line, self.cursor_column = cursor.line, cursor.row*int(self.view.columns)+self.cursor_column
		}
		self.start_line, self.start_rows = line, nil
	}
	_, _, num_lines := self.src.State()
	if num_lines <= line+int(self.view.height) && !self.input_done.Load() && !(self.live_input && num_lines > line) {
		return nil
	}
	self.start_line = -1
	return self.view.ScrollToRow(line, skip)
}

// Called by the goroutine reading the input of the document when the input
// changed. The search, which can be of another document, is told too, which
// does no harm.
func (self *app) on_input_changed(d *document) {
	d.input_changed.Store(true)
	self.tell_of_input_change()
}

// Tell the search and the filter that the input of a document changed, they
// can be of another document, which does no harm
func (self *app) tell_of_input_change() {
	if s := self.search.Load(); s != nil {
		s.InputChanged()
	}
	if f := self.filtering.Load(); f != nil {
		f.InputChanged()
	}
	self.lp.WakeupMainThread()
}

// Called by the goroutine reading the input of the document when it is
// done, err is the error that stopped it, if any
func (self *app) input_finished(d *document, err error) {
	if err != nil {
		d.input_error.Store(&err)
	}
	d.input_done.Store(true)
	self.tell_of_input_change()
	// the colors of the terminal could have changed while it was followed,
	// see resume_reading()
	self.rehighlight(d)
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
	if self.view.Wrap() && uint(max(1, int(sz.WidthCells)-self.gutter)) != self.view.columns {
		// lines are wrapped at the new width, unlike when they are not wrapped
		self.rows_changed_selection()
	}
	self.set_size(sz)
	// the rows on the screen are not those of the new size
	self.held = nil
	// a man page is formatted again for the new width
	if err := self.reflow_man_page(); err != nil {
		return err
	}
	if err := self.view.SetSize(self.text_columns(), sz.HeightCells-min(sz.HeightCells, status_rows)); err != nil {
		return err
	}
	if self.help != nil {
		return self.help.resize(sz)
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

// Start in the mode, after searching for the pattern, if any, see --start-in
func (self *app) start_in(mode, pattern string) error {
	if pattern != "" {
		if err := self.start_search(pattern, true, 1); err != nil {
			return err
		}
	}
	switch mode {
	case "search":
		return self.start_prompt('/')
	case "cursor":
		// once rows are shown, at the match, if any, see draw()
		self.start_cursor = true
	}
	return self.draw()
}

// The terminal deleted the images of the screen of the pager, as it does when
// it is shown again after the pager was suspended, and where the mouse is is
// not known, so the scrollbars of the pager and of the help are drawn again
func (self *app) scrollbars_lost() {
	for _, a := range []*app{self, self.help} {
		if a != nil {
			a.scrollbar.reset()
			a.scrollbar_pointer(0, false)
			a.scrollbar.hovering, a.scrollbar.dragging = false, false
			a.forget_hover()
		}
	}
}

// Called when the pager resumes after it was suspended, the terminal then
// shows the screen it showed before the pager
func (self *app) on_resume() error {
	self.scrollbars_lost()
	self.images.lost()
	self.virtual_sent = 0
	return self.on_resize(loop.ScreenSize{}, loop.ScreenSize{})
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
	if handled, last := self.scrollbar.colors.on_reply(payload); handled {
		// the colors derived from them are updated once they all are known
		if !(last && self.update_colors()) && self.scrollbar.opts == nil {
			return nil
		}
		return self.draw()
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
	self.images.send_frames(self.term)
	// a man page formatted by man, see man.go
	if err := self.on_man_page(); err != nil {
		return err
	}
	if self.help != nil {
		// the input is shown again when the help is closed
		return self.help.on_wakeup()
	}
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
	if e := self.background_error.Swap(nil); e != nil {
		self.message = (*e).Error()
	}
	if self.view.layout_picture() {
		self.input_changed.Store(true)
	}
	// the generation is checked as well, as the input can be restyled
	// before it is told that it changed, see rehighlight()
	if generation, _, _ := self.src.State(); self.input_changed.Swap(false) || generation != self.view.generation {
		// the lines that are the same as those drawn, as when the tail of live
		// input was replaced, see Source.Truncate()
		unchanged_lines, unchanged := self.src.Unchanged(self.view.generation)
		if generation, _, _ := self.src.State(); generation != self.view.generation && !unchanged {
			// the images of the input replaced, see images.go
			self.images.reset(self.term)
			self.virtual_sent = 0
		}
		if unchanged && generation != self.view.generation {
			self.input_truncated(unchanged_lines)
		}
		if self.start_line > -1 {
			if err := self.view.SourceChanged(false); err != nil {
				return err
			}
			return self.apply_start_line()
		}
		if generation, _, _ := self.src.State(); generation != self.view.generation && !unchanged && !self.src.SameLines(self.view.generation) {
			// the lines of the selection, labels and marks are of the input replaced
			self.clear_selection()
			self.visual, self.hints = nil, nil
			clear(self.marks)
			self.last_position = nil
		}
		// F shows the end, whatever was drawn last, as the input can grow
		// after it is applied, before the rows are drawn, which are then
		// not at the end
		return self.view.SourceChanged(self.was_at_end || self.following)
	}
	return nil
}

// The lines of the input from the line on were replaced, see
// Source.Truncate(). The selection in them is no longer of their text.
func (self *app) input_truncated(line int) {
	in_lines := func(pos tui.LinePos) bool { p, ok := pos.(sel_line); return ok && p.line >= line }
	selected := !self.selection.IsEmpty() && (in_lines(self.selection.StartLine()) || in_lines(self.selection.EndLine()))
	if selected || (self.block != nil && (self.block.first.Line >= line || self.block.last.Line >= line)) {
		if self.visual != nil && self.visual.selecting != no_selection {
			self.stop_selecting()
		} else {
			self.clear_selection()
		}
	}
	// the virtual placements removed are sent again, see images.go
	self.virtual_sent = min(self.virtual_sent, self.src.NumVirtualPlacements())
}

// Do the action of a shortcut
func (self *app) dispatch_action(name, args string) (err error) {
	v := self.view
	if err = self.apply_input_changes(); err != nil {
		return err
	}
	self.stop_auto_scroll_for(name)
	// the count typed before the key, as in less, see app.count
	count, has_count := self.take_count()
	switch name {
	case "auto_scroll":
		return self.start_auto_scroll(args)
	case "quit":
		return self.quit()
	case "scroll_by":
		n, cerr := strconv.Atoi(strings.TrimSpace(args))
		if cerr != nil {
			return fmt.Errorf("The number of lines to scroll_by is not a number: %#v", args)
		}
		err = v.ScrollBy(n * max(1, count))
	case "scroll_to":
		// a count is the line to go to, or the number of lines to scroll by
		switch strings.TrimSpace(args) {
		case "start", "end":
			self.remember_position()
			switch {
			case has_count:
				err = v.JumpToLine(count - 1)
			case args == "start":
				err = v.ScrollToStart()
			default:
				err = v.ScrollToEnd()
			}
		case "percent":
			self.remember_position()
			err = v.ScrollToPercent(count)
		case "next-page":
			err = scroll_by_count(v, count, v.ScrollPages, 1)
		case "prev-page":
			err = scroll_by_count(v, count, v.ScrollPages, -1)
		case "next-half-page":
			err = scroll_by_count(v, count, v.ScrollHalfPages, 1)
		case "prev-half-page":
			err = scroll_by_count(v, count, v.ScrollHalfPages, -1)
		case "line-start":
			err = v.ScrollToLineStart()
		case "line-end":
			err = v.ScrollToLineEnd()
		case "next-section":
			err = self.scroll_to_section(true, count)
		case "prev-section":
			err = self.scroll_to_section(false, count)
		default:
			return fmt.Errorf("Unknown place to scroll_to: %#v", args)
		}
	case "scroll_sideways":
		half := max(1, int(self.text_columns())/2)
		if has_count {
			half = count
		}
		switch args = strings.TrimSpace(args); args {
		case "half-page-right":
			err = v.ScrollSideways(half)
		case "half-page-left":
			err = v.ScrollSideways(-half)
		default:
			n, cerr := strconv.Atoi(args)
			if cerr != nil {
				return fmt.Errorf("The number of columns to scroll_sideways is not a number: %#v", args)
			}
			err = v.ScrollSideways(n * max(1, count))
		}
	case "toggle_wrap":
		self.rows_changed_selection()
		err = v.SetWrap(!v.Wrap())
	case "toggle_line_numbers":
		err = self.set_line_numbers(!self.line_numbers)
	case "toggle_case":
		self.case_sensitive = !self.case_sensitive
		self.message = utils.IfElse(self.case_sensitive, "Searches are case sensitive", "Searches ignore case, unless the text has an upper case letter")
	case "copy_to_clipboard":
		return self.copy_selection()
	case "cursor_mode":
		return self.start_visual(no_selection)
	case "start_visual_selection":
		switch strings.TrimSpace(args) {
		case "":
			return self.start_visual(select_chars)
		case "line":
			return self.start_visual(select_lines)
		default:
			return fmt.Errorf("Unknown way to start_visual_selection: %#v", args)
		}
	case "hyperlink_hints":
		return self.start_hints()
	case "man_back":
		err = self.man_back(count)
	case "clear_selection_or_quit":
		// the selection, else the matches of the search, else quit
		switch {
		case !self.selection.IsEmpty():
			self.clear_selection()
		case self.search.Load() != nil:
			self.clear_search()
		default:
			return self.quit()
		}
	case "start_search":
		switch strings.TrimSpace(args) {
		case "forward":
			err = self.start_search_prompt('/', count)
		case "backward":
			err = self.start_search_prompt('?', count)
		default:
			return fmt.Errorf("Unknown direction to start_search in: %#v", args)
		}
		return err
	case "next_match":
		switch strings.TrimSpace(args) {
		case "next":
			err = self.next_match(false, count)
		case "previous":
			err = self.next_match(true, count)
		case "next-in-files":
			err = self.next_match_in_files(false, count)
		case "previous-in-files":
			err = self.next_match_in_files(true, count)
		default:
			return fmt.Errorf("Unknown match for next_match: %#v", args)
		}
	case "command_mode":
		return self.start_prompt(':')
	case "save":
		if self.is_disabled(feature_logfile) {
			break
		}
		return self.start_prompt('s')
	case "match_bracket":
		if b := strings.TrimSpace(args); len(b) == 1 && strings.Contains("{}()[]", b) {
			err = self.match_bracket(b[0], count)
		} else {
			return fmt.Errorf("Not a bracket to match: %#v", args)
		}
	case "filter":
		return self.start_prompt('&')
	case "shell_command":
		if self.is_disabled(feature_shell) {
			break
		}
		return self.start_prompt('!')
	case "pipe":
		if self.is_disabled(feature_pipe) {
			break
		}
		return self.read_key("pipe from mark: ", func(mark string) error {
			self.pipe_mark = mark
			return self.start_prompt('|')
		})
	case "help":
		return self.show_help()
	case "follow":
		err = self.start_following()
	case "show_position":
		self.message = self.position_text()
	case "redraw":
		self.redraw_all()
	case "toggle_search_highlight":
		// the search is kept, for n and N, which show its matches again
		if s := self.search.Load(); s != nil && self.view.search == nil {
			self.highlight_matches(s)
		} else {
			self.view.SetSearch(nil, nil, nil)
		}
	case "set_mark":
		return self.read_key("mark: ", self.set_mark)
	case "goto_mark":
		return self.read_key("goto mark: ", self.goto_mark)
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
	switch {
	case self.help != nil:
		return self.help.on_key_event(ev)
	case self.prompt != nil:
		return self.on_prompt_key_event(ev)
	case self.hints != nil:
		return self.on_hints_key_event(ev)
	case self.key_reader != nil:
		return self.on_read_key(ev)
	}
	if ev.Type == loop.RELEASE || is_modifier_key(ev) {
		return nil
	}
	// a message is shown until the next key is pressed
	had_message := self.message != ""
	self.message = ""
	if self.following {
		// any key stops following, ctrl+c and ctrl+x do only that, as in less
		self.stop_following()
		if ev.MatchesPressOrRepeat("ctrl+c") || ev.MatchesPressOrRepeat("ctrl+x") {
			ev.Handled = true
			return self.draw()
		}
	}
	if self.add_to_count(ev) {
		return self.draw()
	}
	if ev.MatchesPressOrRepeat("esc") && self.count > 0 {
		// esc cancels the count, as in vim
		self.count = 0
		ev.Handled = true
		return self.draw()
	}
	if handled, err := self.on_auto_scroll_key(ev); handled {
		return err
	}
	// keys that are not commands drop the count, except the first keys of
	// commands of more than one key, such as gg, and y in cursor mode
	defer func() {
		if !self.shortcut.InSequence() && (self.visual == nil || !self.visual.yanking && !self.cursor_shortcut.InSequence()) {
			self.count = 0
		}
	}()
	// the rest of a sequence of keys of the default mode is not of cursor mode
	if self.visual != nil && !self.shortcut.InSequence() {
		if err := self.on_visual_key_event(ev); err != nil || ev.Handled {
			return err
		}
	}
	if ac := self.shortcut.Match(ev, shortcuts_of_mode(self.conf, "")); ac != nil {
		ev.Handled = true
		// holding the key down must not change the speed
		if ac.Name == "auto_scroll" && ev.Type == loop.REPEAT {
			return nil
		}
		if err := self.dispatch_action(ac.Name, ac.Args); err != nil || self.visual == nil {
			return err
		}
		// the cursor stays in the same cell of the window
		return self.update_visual()
	}
	if had_message || self.count > 0 {
		return self.draw()
	}
	return nil
}

// Whether the key is a modifier, which is pressed before the key it modifies,
// when the terminal reports all keys
func is_modifier_key(ev *loop.KeyEvent) bool {
	switch strings.TrimPrefix(strings.TrimPrefix(ev.Key, "LEFT_"), "RIGHT_") {
	case "SHIFT", "CONTROL", "ALT", "SUPER", "HYPER", "META", "ISO_LEVEL3_SHIFT", "ISO_LEVEL5_SHIFT", "CAPS_LOCK", "NUM_LOCK":
		return true
	}
	return false
}

// Add the digit of the key to the count typed before a key, see app.count,
// returns false if the key is not a digit. A 0 is a key, not a count, if it
// is the first digit, as in vim, where it moves the cursor.
func (self *app) add_to_count(ev *loop.KeyEvent) bool {
	if ev.Mods.WithoutLocks() != 0 || len(ev.Key) != 1 || ev.Key[0] < '0' || ev.Key[0] > '9' || ev.Key == "0" && self.count == 0 {
		return false
	}
	ev.Handled = true
	// more digits than any count needs are ignored
	if self.count < 1e8 {
		self.count = 10*self.count + int(ev.Key[0]-'0')
	}
	return true
}

// The count typed before the key, see app.count, has is false if none was
func (self *app) take_count() (n int, has bool) {
	n, self.count = self.count, 0
	return n, n > 0
}

// Scroll by the number of lines, if not zero, otherwise by the pages, as
// less does for f, b, d and u
func scroll_by_count(v *View, lines int, scroll_pages func(int) error, pages int) error {
	if lines > 0 {
		return v.ScrollBy(lines * pages)
	}
	return scroll_pages(pages)
}

// Quit, or close the help, if this is the pager that shows it
func (self *app) quit() error {
	if self.on_quit != nil {
		return self.on_quit()
	}
	self.lp.Quit(0)
	return nil
}

// Draw all of the screen again
func (self *app) redraw_all() {
	clear(self.painted)
	self.clear_pending = true
}

// Where in the input the view is, for the status line, as = in less does
func (self *app) position_text() string {
	if p := self.src.Picture(); p != nil {
		return fmt.Sprintf("%s bytes %d", p, len(p.file))
	}
	info := self.frame.Info
	if len(info) == 0 {
		return fmt.Sprintf("%d lines", self.view.NumLines())
	}
	_, size, _ := self.src.State()
	return fmt.Sprintf("lines %d-%d/%d bytes %d", info[0].Line+1, info[len(info)-1].Line+1, self.view.NumLines(), size)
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
	if self.following {
		self.stop_following()
	}
	if self.smooth.supported {
		dx, dy := self.wheel_pixels(ev)
		horizontal := math.Abs(dx) > math.Abs(dy)
		if horizontal && self.view.Wrap() {
			return nil
		}
		// a region that scrolls horizontally would move the numbers of the lines too
		if dy != 0 || horizontal && self.smooth.horizontal_supported && self.gutter == 0 {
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

// Draw the rows of the view that changed, and the status line below them
func (self *app) draw() (err error) {
	if self.help != nil {
		return self.help.draw()
	}
	if err = self.apply_input_changes(); err != nil {
		return err
	}
	if err = self.apply_start_line(); err != nil {
		return err
	}
	if self.rows_held() {
		self.draw_status_only()
		return nil
	}
	var frame Frame
	if self.start_line > -1 {
		// the rows are not shown until the input has the line to show
		// first, rather than the start of the input, but the status line is,
		// telling how far the input got
		frame.Status = fmt.Sprintf("going to line %d, %d lines read", self.start_line+1, self.view.NumLines())
	} else {
		if g := self.gutter_needed(); g != self.gutter {
			// more lines than the numbers had room for
			if err = self.layout_gutter(); err != nil {
				return err
			}
			// a picture is laid out for the width
			if err = self.apply_input_changes(); err != nil {
				return err
			}
		}
		self.sync_hover()
		if frame, err = self.render(); err != nil {
			return err
		}
	}
	self.frame = frame
	self.frame_shown()
	self.term.start_update()
	defer self.term.end_update()
	if self.clear_pending {
		self.term.clear_screen()
		self.clear_pending = false
		// clearing the screen can delete the images on it, and after a
		// resize where the terminal has them is not known
		self.images.forget_positions()
		self.scrollbar.forget_positions()
	}
	sm := &self.smooth
	if sm.defined && sm.offset != 0 && self.rows_changed(frame.Rows) {
		// the rows partly shown at the edge of the region are not on the
		// screen, so they cannot be drawn, show the region unshifted instead
		self.define_region(sm.horizontal)
	}
	self.paint(frame.Rows)
	self.paint_hints()
	if err = self.paint_status(frame); err != nil {
		return err
	}
	if sm.supported && !sm.defined {
		self.define_region(false)
	}
	self.paint_images(frame)
	self.paint_scrollbar(&frame)
	// the cursor of cursor mode is that of the terminal
	if self.visual != nil && self.prompt == nil {
		self.term.show_cursor(self.gutter+self.visual.x, self.visual.y)
		self.cursor_shown = true
	} else if self.cursor_shown {
		self.term.hide_cursor()
		self.cursor_shown = false
	}
	if self.start_cursor && len(frame.Info) > 0 && self.start_line < 0 && self.jump == nil {
		self.start_cursor = false
		return self.start_visual(no_selection)
	}
	return self.run_start_commands()
}

// Draw the status line, below the rows
func (self *app) paint_status(frame Frame) error {
	self.was_at_end = frame.AtEnd
	self.last_draw = time.Now()
	self.term.draw(0, len(self.painted), self.status_line(frame.Status))
	return self.animate_spinner()
}
